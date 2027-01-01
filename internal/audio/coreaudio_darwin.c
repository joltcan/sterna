// CoreAudio, natively, because sox cannot address half of this hardware.
//
// macOS is a station platform for this project, not only a development
// machine, and the sox backend has two faults that cannot be fixed from the
// outside. It selects a device by name, and names are not unique: an AIOC
// registers two CoreAudio devices both called "AIOC Audio", one input-only and
// one output-only, and sox takes the first match — the output — so capture on
// an AIOC is impossible through it at any spelling. And it spawns a `play`
// process per transmission, measured at 140-240 ms on an M-series Mac, which
// lands inside key-up as dead air with 100 ms of jitter.
//
// Both go away here. A device is chosen by UID, which is unique, and the
// direction is known, so the right one of a duplicated name is picked without
// the operator having to rename anything. The capture queue and the output
// unit are each opened once.
//
// Capture is an AudioQueue rather than AUHAL deliberately. AUHAL callbacks run
// on a realtime thread where a cgo transition into Go is a hazard;
// AudioQueue's run on an internal worker thread and are allowed to block,
// which is what lets the ring below use an ordinary mutex. AudioQueue also
// converts sample rate and channel count to the client format, so a card that
// is not natively 48 kHz mono still works instead of failing to open. Playback
// could not stay on one; the playback section below says why.
//
// No Go pointer is ever stored on the C side: playback copies its samples into
// malloc'd memory for the duration of the call. That is one memcpy per
// transmission and it keeps the cgo pointer rules satisfied by construction
// rather than by argument.

#include "coreaudio_darwin.h"

#include <AudioToolbox/AudioToolbox.h>
#include <AudioUnit/AudioUnit.h>
#include <unistd.h>
#include <CoreAudio/CoreAudio.h>
#include <CoreFoundation/CoreFoundation.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

// kAudioObjectPropertyElementMain is spelled ...Master on SDKs before macOS 12
// and is an enum constant rather than a macro, so neither name can be tested
// for. Both have always been zero.
#define CA_ELEM 0

// The one sample rate both directions are opened at.
#define CA_RATE 48000

// How long past the end of its own audio a transmission may wait for the
// output unit to have taken it, in seconds: the two seconds the winmm backend
// allows a driver, for the same reason. An output unit asks for audio every
// few milliseconds, so a healthy one is nowhere near it.
#define CA_PLAY_GRACE 2.0

// Capture uses four queue buffers of one chunk each: enough that a late worker
// thread does not drop audio, few enough that a chunk still arrives promptly.
#define CA_CAPTURE_BUFFERS 4

// The ring holds this many chunks. At the 100 ms chunk the modem asks for that
// is about a second and a half of slack, which covers a garbage-collection
// pause without pretending a stalled reader is survivable.
#define CA_RING_CHUNKS 16

static void ca_asbd(AudioStreamBasicDescription *a) {
	memset(a, 0, sizeof(*a));
	a->mSampleRate = CA_RATE;
	a->mFormatID = kAudioFormatLinearPCM;
	a->mFormatFlags = kLinearPCMFormatFlagIsSignedInteger | kLinearPCMFormatFlagIsPacked;
	a->mFramesPerPacket = 1;
	a->mChannelsPerFrame = 1;
	a->mBitsPerChannel = 16;
	a->mBytesPerFrame = 2;
	a->mBytesPerPacket = 2;
}

// ---------------------------------------------------------------- enumeration

static int ca_cfstring(CFStringRef s, char *out, int len) {
	if (s == NULL || out == NULL || len <= 0) {
		return 0;
	}
	out[0] = '\0';
	return CFStringGetCString(s, out, len, kCFStringEncodingUTF8) ? 1 : 0;
}

static int ca_devices(AudioObjectID **out) {
	AudioObjectPropertyAddress a = {kAudioHardwarePropertyDevices,
	                                kAudioObjectPropertyScopeGlobal, CA_ELEM};
	UInt32 size = 0;
	if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &a, 0, NULL, &size) != noErr) {
		return 0;
	}
	int n = (int)(size / sizeof(AudioObjectID));
	if (n <= 0) {
		return 0;
	}
	AudioObjectID *ids = malloc(size);
	if (ids == NULL) {
		return 0;
	}
	if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &size, ids) != noErr) {
		free(ids);
		return 0;
	}
	*out = ids;
	return n;
}

// ca_channels reports how many channels a device carries in one direction.
// This is the only thing that distinguishes two devices sharing a name, and it
// is what makes "the input called AIOC Audio" an unambiguous request.
static int ca_channels(AudioObjectID dev, AudioObjectPropertyScope scope) {
	AudioObjectPropertyAddress a = {kAudioDevicePropertyStreamConfiguration, scope, CA_ELEM};
	UInt32 size = 0;
	if (AudioObjectGetPropertyDataSize(dev, &a, 0, NULL, &size) != noErr || size == 0) {
		return 0;
	}
	AudioBufferList *bl = malloc(size);
	if (bl == NULL) {
		return 0;
	}
	int total = 0;
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, bl) == noErr) {
		for (UInt32 i = 0; i < bl->mNumberBuffers; i++) {
			total += (int)bl->mBuffers[i].mNumberChannels;
		}
	}
	free(bl);
	return total;
}

// ca_find_by_uid resolves a device UID to its AudioObjectID, or
// kAudioObjectUnknown. UIDs rather than names throughout, for the same reason
// as everywhere else in this file: two AIOC devices share one name.
static AudioObjectID ca_find_by_uid(const char *uid) {
	AudioObjectID *ids = NULL;
	int n = ca_devices(&ids);
	AudioObjectID found = kAudioObjectUnknown;
	for (int i = 0; i < n && found == kAudioObjectUnknown; i++) {
		AudioObjectPropertyAddress a = {kAudioDevicePropertyDeviceUID,
		                                kAudioObjectPropertyScopeGlobal, CA_ELEM};
		CFStringRef s = NULL;
		UInt32 size = sizeof(s);
		if (AudioObjectGetPropertyData(ids[i], &a, 0, NULL, &size, &s) == noErr) {
			char buf[256];
			ca_cfstring(s, buf, sizeof(buf));
			CFRelease(s);
			if (strcmp(buf, uid) == 0) {
				found = ids[i];
			}
		}
	}
	free(ids);
	return found;
}

// ca_volume reads a device's volume in the given scope (input or output) as
// 0..1, or -1 when it has no such control — which many interfaces genuinely
// do not, and which is not an error: a device without a fader cannot be turned
// down by one.
//
// Master element first, then channel 1: USB audio class devices commonly
// expose the control only per-channel. Everything here addresses the device by
// UID, so it never touches, needs, or changes the machine's default device.
static float ca_volume(const char *uid, AudioObjectPropertyScope scope) {
	AudioObjectID dev = ca_find_by_uid(uid);
	if (dev == kAudioObjectUnknown) {
		return -1;
	}
	Float32 vol = 0;
	UInt32 size = sizeof(vol);
	AudioObjectPropertyAddress a = {kAudioDevicePropertyVolumeScalar, scope, CA_ELEM};
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &vol) == noErr) {
		return vol;
	}
	a.mElement = 1;
	size = sizeof(vol);
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &vol) == noErr) {
		return vol;
	}
	return -1;
}

static int ca_set_volume(const char *uid, AudioObjectPropertyScope scope, float vol) {
	AudioObjectID dev = ca_find_by_uid(uid);
	if (dev == kAudioObjectUnknown) {
		return 0;
	}
	AudioObjectPropertyAddress a = {kAudioDevicePropertyVolumeScalar, scope, CA_ELEM};
	if (AudioObjectSetPropertyData(dev, &a, 0, NULL, sizeof(vol), &vol) == noErr) {
		return 1;
	}
	a.mElement = 1;
	if (AudioObjectSetPropertyData(dev, &a, 0, NULL, sizeof(vol), &vol) == noErr) {
		return 1;
	}
	return 0;
}

float ca_output_volume(const char *uid) { return ca_volume(uid, kAudioDevicePropertyScopeOutput); }
float ca_input_volume(const char *uid) { return ca_volume(uid, kAudioDevicePropertyScopeInput); }
int ca_set_output_volume(const char *uid, float vol) { return ca_set_volume(uid, kAudioDevicePropertyScopeOutput, vol); }

int ca_device_count(void) {
	AudioObjectID *ids = NULL;
	int n = ca_devices(&ids);
	free(ids);
	return n;
}

int ca_device_info(int idx, char *name, int name_len, char *uid, int uid_len,
                   int *in_ch, int *out_ch, double *rate) {
	AudioObjectID *ids = NULL;
	int n = ca_devices(&ids);
	if (idx < 0 || idx >= n) {
		free(ids);
		return 0;
	}
	AudioObjectID dev = ids[idx];
	free(ids);

	AudioObjectPropertyAddress a = {kAudioObjectPropertyName,
	                                kAudioObjectPropertyScopeGlobal, CA_ELEM};
	CFStringRef s = NULL;
	UInt32 size = sizeof(s);
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &s) == noErr) {
		ca_cfstring(s, name, name_len);
		CFRelease(s);
	}

	a.mSelector = kAudioDevicePropertyDeviceUID;
	s = NULL;
	size = sizeof(s);
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &s) == noErr) {
		ca_cfstring(s, uid, uid_len);
		CFRelease(s);
	}

	// Reported rather than enforced. AudioQueue will convert, but a device that
	// is not natively 48 kHz means the modem's samples are being resampled, and
	// that is worth saying out loud in a log.
	a.mSelector = kAudioDevicePropertyNominalSampleRate;
	Float64 sr = 0;
	size = sizeof(sr);
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &sr) == noErr) {
		*rate = (double)sr;
	}

	*in_ch = ca_channels(dev, kAudioObjectPropertyScopeInput);
	*out_ch = ca_channels(dev, kAudioObjectPropertyScopeOutput);
	return 1;
}

int ca_default_uid(int want_input, char *uid, int uid_len) {
	AudioObjectPropertyAddress a = {want_input ? kAudioHardwarePropertyDefaultInputDevice
	                                           : kAudioHardwarePropertyDefaultOutputDevice,
	                                kAudioObjectPropertyScopeGlobal, CA_ELEM};
	AudioObjectID dev = 0;
	UInt32 size = sizeof(dev);
	if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &size, &dev) != noErr ||
	    dev == 0) {
		return 0;
	}
	a.mSelector = kAudioDevicePropertyDeviceUID;
	CFStringRef s = NULL;
	size = sizeof(s);
	if (AudioObjectGetPropertyData(dev, &a, 0, NULL, &size, &s) != noErr) {
		return 0;
	}
	int ok = ca_cfstring(s, uid, uid_len);
	CFRelease(s);
	return ok;
}

// ca_set_device points a queue at one specific device. Passing an empty UID
// leaves the queue on the system default, which is what an operator who gave
// no -in or -out asked for.
static OSStatus ca_set_device(AudioQueueRef q, const char *uid) {
	if (uid == NULL || uid[0] == '\0') {
		return noErr;
	}
	CFStringRef s = CFStringCreateWithCString(NULL, uid, kCFStringEncodingUTF8);
	if (s == NULL) {
		return kAudio_ParamError;
	}
	OSStatus st = AudioQueueSetProperty(q, kAudioQueueProperty_CurrentDevice, &s, sizeof(s));
	CFRelease(s);
	if (st != noErr) {
		return st;
	}

	// Read the binding back and compare. Setting the device can "succeed" and
	// still leave the queue on the system default — a stale UID from an
	// interface that was re-plugged does exactly that — and a modem that
	// falls back silently transmits nothing while playing its frames through
	// whatever the default is: somebody's headphones, a conference call. The
	// operator hears a chirp; the far station hears an unmodulated carrier;
	// every level meter reads normal. That failure was chased across two
	// machines for a day, as an RF problem, which it was not.
	CFStringRef got = NULL;
	UInt32 size = sizeof(got);
	st = AudioQueueGetProperty(q, kAudioQueueProperty_CurrentDevice, &got, &size);
	if (st != noErr) {
		return st;
	}
	char buf[256] = {0};
	int ok = 0;
	if (got != NULL) {
		ca_cfstring(got, buf, sizeof(buf));
		ok = strcmp(buf, uid) == 0;
		CFRelease(got);
	}
	return ok ? noErr : kAudioQueueErr_InvalidDevice;
}

// -------------------------------------------------------------------- capture

struct ca_capture {
	AudioQueueRef q;
	AudioQueueBufferRef bufs[CA_CAPTURE_BUFFERS];

	int16_t *ring;
	int cap;   // samples
	int head;  // write cursor
	int tail;  // read cursor
	int count; // samples held
	int closed;
	unsigned long long overruns;

	pthread_mutex_t mu;
	pthread_cond_t cv;
};

// The reader is a Go goroutine that may be descheduled; the writer is the
// audio thread and can never wait for it. So a full ring drops its oldest
// audio and counts the loss, because a hole that is reported is recoverable
// and one that is not is the bug this project has already paid for twice.
static void ca_ring_write(ca_capture *c, const int16_t *s, int n) {
	pthread_mutex_lock(&c->mu);
	if (n > c->cap) {
		s += n - c->cap;
		n = c->cap;
	}
	int free_space = c->cap - c->count;
	if (n > free_space) {
		int drop = n - free_space;
		c->tail = (c->tail + drop) % c->cap;
		c->count -= drop;
		c->overruns += (unsigned long long)drop;
	}
	for (int i = 0; i < n; i++) {
		c->ring[c->head] = s[i];
		c->head = (c->head + 1) % c->cap;
	}
	c->count += n;
	pthread_cond_broadcast(&c->cv);
	pthread_mutex_unlock(&c->mu);
}

static void ca_capture_cb(void *ud, AudioQueueRef q, AudioQueueBufferRef buf,
                          const AudioTimeStamp *ts, UInt32 npackets,
                          const AudioStreamPacketDescription *pd) {
	(void)ts;
	(void)npackets;
	(void)pd;
	ca_capture *c = (ca_capture *)ud;
	if (buf->mAudioDataByteSize > 0) {
		ca_ring_write(c, (const int16_t *)buf->mAudioData, (int)(buf->mAudioDataByteSize / 2));
	}
	AudioQueueEnqueueBuffer(q, buf, 0, NULL);
}

ca_capture *ca_capture_open(const char *uid, int chunk_samples, int *err) {
	*err = 0;
	if (chunk_samples <= 0) {
		chunk_samples = 4800;
	}
	ca_capture *c = calloc(1, sizeof(ca_capture));
	if (c == NULL) {
		*err = kAudio_MemFullError;
		return NULL;
	}
	c->cap = chunk_samples * CA_RING_CHUNKS;
	c->ring = malloc((size_t)c->cap * sizeof(int16_t));
	if (c->ring == NULL) {
		free(c);
		*err = kAudio_MemFullError;
		return NULL;
	}
	pthread_mutex_init(&c->mu, NULL);
	pthread_cond_init(&c->cv, NULL);

	AudioStreamBasicDescription asbd;
	ca_asbd(&asbd);
	// A NULL run loop asks AudioQueue for its own worker thread, which is what
	// keeps ca_capture_cb off any run loop this process happens to have.
	OSStatus st = AudioQueueNewInput(&asbd, ca_capture_cb, c, NULL, NULL, 0, &c->q);
	if (st != noErr) {
		goto fail;
	}
	st = ca_set_device(c->q, uid);
	if (st != noErr) {
		goto fail;
	}
	for (int i = 0; i < CA_CAPTURE_BUFFERS; i++) {
		st = AudioQueueAllocateBuffer(c->q, (UInt32)(chunk_samples * 2), &c->bufs[i]);
		if (st != noErr) {
			goto fail;
		}
		st = AudioQueueEnqueueBuffer(c->q, c->bufs[i], 0, NULL);
		if (st != noErr) {
			goto fail;
		}
	}
	st = AudioQueueStart(c->q, NULL);
	if (st != noErr) {
		goto fail;
	}
	return c;

fail:
	*err = (int)st;
	if (c->q != NULL) {
		AudioQueueDispose(c->q, true);
	}
	pthread_mutex_destroy(&c->mu);
	pthread_cond_destroy(&c->cv);
	free(c->ring);
	free(c);
	return NULL;
}

// Blocks until n samples are available. Returns the count written, or 0 once
// the device is closed and drained — which the caller turns into a closed
// channel, so a dead capture cannot masquerade as a quiet channel.
int ca_capture_read(ca_capture *c, int16_t *out, int n) {
	pthread_mutex_lock(&c->mu);
	while (c->count < n && !c->closed) {
		pthread_cond_wait(&c->cv, &c->mu);
	}
	if (c->count < n) {
		n = c->count;
	}
	for (int i = 0; i < n; i++) {
		out[i] = c->ring[c->tail];
		c->tail = (c->tail + 1) % c->cap;
	}
	c->count -= n;
	pthread_mutex_unlock(&c->mu);
	return n;
}

// The ring, and every queue buffer. A queue buffer normally holds only the
// audio arriving now, and the callback moves it to the ring at once; they are
// counted in full because the caller needs a ceiling, and a worker thread
// that ran late can have all of them filled and waiting.
int ca_capture_depth_chunks(void) {
	return CA_RING_CHUNKS + CA_CAPTURE_BUFFERS;
}

unsigned long long ca_capture_overruns(ca_capture *c) {
	pthread_mutex_lock(&c->mu);
	unsigned long long n = c->overruns;
	pthread_mutex_unlock(&c->mu);
	return n;
}

void ca_capture_close(ca_capture *c) {
	if (c == NULL) {
		return;
	}
	// Dispose before waking the reader: the callback must not be running by the
	// time the ring it writes into is freed.
	if (c->q != NULL) {
		AudioQueueStop(c->q, true);
		AudioQueueDispose(c->q, true);
		c->q = NULL;
	}
	pthread_mutex_lock(&c->mu);
	c->closed = 1;
	pthread_cond_broadcast(&c->cv);
	pthread_mutex_unlock(&c->mu);
}

// ------------------------------------------------------------------- playback

// The player runs on an AUHAL output unit, not an AudioQueue, and the reason
// is severe enough to spell out. AudioQueue accepts
// kAudioQueueProperty_CurrentDevice, reports it back on request, and on this
// macOS then renders on the system default device anyway. The property reads
// as bound while the audio comes out of the operator's headphones — or their
// laptop speakers, or a conference call — and the radio transmits an
// unmodulated carrier. Every level meter reads normal, the far station
// decodes nothing, and it looks exactly like an RF fault; it was chased as
// one across two machines for a day. AUHAL's
// kAudioOutputUnitProperty_CurrentDevice binds for real, and is verified by
// being the mechanism rather than a request attached to one.
//
// Capture stays on AudioQueue, whose input binding does work.
struct ca_player {
	AudioComponentInstance unit;
	int started; // the unit is rendering (possibly silence between frames)

	int16_t *src; // malloc'd copy, never a Go pointer
	int n;
	int pos;
	int done;
	pthread_mutex_t mu;
	pthread_cond_t cv;
};

// ca_render feeds the output unit. Past the end of the transmission it
// renders silence and flags done — the unit keeps running between
// transmissions, which also means the device never restarts and the first
// frame of the next transmission cannot lose its front to a spin-up.
static OSStatus ca_render(void *ud, AudioUnitRenderActionFlags *flags,
                          const AudioTimeStamp *ts, UInt32 bus, UInt32 nFrames,
                          AudioBufferList *data) {
	ca_player *p = (ca_player *)ud;
	int16_t *out = (int16_t *)data->mBuffers[0].mData;
	UInt32 want = nFrames;

	pthread_mutex_lock(&p->mu);
	int remain = p->n - p->pos;
	int take = remain < (int)want ? remain : (int)want;
	if (take > 0) {
		memcpy(out, p->src + p->pos, (size_t)take * 2);
		p->pos += take;
	}
	if (take < (int)want) {
		memset(out + take, 0, ((size_t)want - (size_t)take) * 2);
	}
	if (p->src != NULL && p->pos >= p->n && !p->done) {
		p->done = 1;
		pthread_cond_broadcast(&p->cv);
	}
	pthread_mutex_unlock(&p->mu);
	return noErr;
}

ca_player *ca_player_open(const char *uid, int *err) {
	*err = 0;
	ca_player *p = calloc(1, sizeof(ca_player));
	if (p == NULL) {
		*err = kAudio_MemFullError;
		return NULL;
	}
	pthread_mutex_init(&p->mu, NULL);
	pthread_cond_init(&p->cv, NULL);

	AudioComponentDescription desc = {
	    .componentType = kAudioUnitType_Output,
	    .componentSubType = kAudioUnitSubType_HALOutput,
	    .componentManufacturer = kAudioUnitManufacturer_Apple,
	};
	OSStatus st = noErr;
	AudioComponent comp = AudioComponentFindNext(NULL, &desc);
	if (comp == NULL) {
		st = kAudio_UnimplementedError;
		goto fail;
	}
	st = AudioComponentInstanceNew(comp, &p->unit);
	if (st != noErr) {
		goto fail;
	}

	// Bind the device before anything else is configured. Unlike the queue
	// property this is load-bearing: a wrong or stale ID errors here instead
	// of silently rendering somewhere else.
	if (uid != NULL && uid[0] != '\0') {
		AudioObjectID dev = ca_find_by_uid(uid);
		if (dev == kAudioObjectUnknown) {
			st = kAudioQueueErr_InvalidDevice;
			goto fail;
		}
		st = AudioUnitSetProperty(p->unit, kAudioOutputUnitProperty_CurrentDevice,
		                          kAudioUnitScope_Global, 0, &dev, sizeof(dev));
		if (st != noErr) {
			goto fail;
		}
	}

	AudioStreamBasicDescription asbd;
	ca_asbd(&asbd);
	st = AudioUnitSetProperty(p->unit, kAudioUnitProperty_StreamFormat,
	                          kAudioUnitScope_Input, 0, &asbd, sizeof(asbd));
	if (st != noErr) {
		goto fail;
	}

	AURenderCallbackStruct cb = {.inputProc = ca_render, .inputProcRefCon = p};
	st = AudioUnitSetProperty(p->unit, kAudioUnitProperty_SetRenderCallback,
	                          kAudioUnitScope_Input, 0, &cb, sizeof(cb));
	if (st != noErr) {
		goto fail;
	}
	st = AudioUnitInitialize(p->unit);
	if (st != noErr) {
		goto fail;
	}
	return p;

fail:
	*err = (int)st;
	if (p->unit != NULL) {
		AudioComponentInstanceDispose(p->unit);
	}
	pthread_mutex_destroy(&p->mu);
	pthread_cond_destroy(&p->cv);
	free(p);
	return NULL;
}

// ca_player_wait waits for the render callback to flag the transmission
// consumed, for at most limit seconds. It returns 0 when it was, and nonzero
// when the time ran out first.
//
// The relative wait, and a monotonic clock to count what is left after a
// wakeup that was not the flag: pthread_cond_timedwait takes a wall-clock
// time, and a clock set back during a transmission would stretch the wait by
// as much.
static int ca_player_wait(ca_player *p, double limit) {
	struct timespec began, now;
	clock_gettime(CLOCK_MONOTONIC, &began);
	int stalled = 0;
	pthread_mutex_lock(&p->mu);
	while (!p->done) {
		clock_gettime(CLOCK_MONOTONIC, &now);
		double left = limit - ((double)(now.tv_sec - began.tv_sec) +
		                       (double)(now.tv_nsec - began.tv_nsec) / 1e9);
		if (left <= 0) {
			stalled = 1;
			break;
		}
		struct timespec rel;
		rel.tv_sec = (time_t)left;
		rel.tv_nsec = (long)((left - (double)rel.tv_sec) * 1e9);
		pthread_cond_timedwait_relative_np(&p->cv, &p->mu, &rel);
	}
	pthread_mutex_unlock(&p->mu);
	return stalled;
}

// ca_player_wait_unrendered is the wait as a transmission makes it, on a
// player no output unit will ever render: what a unit that has stopped
// calling back looks like from here. It is for the test of the deadline,
// which has to run with no sound device opened.
int ca_player_wait_unrendered(double limit) {
	ca_player p;
	memset(&p, 0, sizeof(p));
	pthread_mutex_init(&p.mu, NULL);
	pthread_cond_init(&p.cv, NULL);
	int stalled = ca_player_wait(&p, limit);
	pthread_mutex_destroy(&p.mu);
	pthread_cond_destroy(&p.cv);
	return stalled;
}

int ca_player_play(ca_player *p, const int16_t *samples, int n) {
	if (n <= 0) {
		return 0;
	}
	// Copied out of Go's heap for the duration of the transmission. The
	// render callback reads it from the audio thread, and a Go pointer held
	// in C memory across a call is exactly what the cgo rules forbid.
	int16_t *copy = malloc((size_t)n * sizeof(int16_t));
	if (copy == NULL) {
		return kAudio_MemFullError;
	}
	memcpy(copy, samples, (size_t)n * sizeof(int16_t));

	pthread_mutex_lock(&p->mu);
	p->src = copy;
	p->n = n;
	p->pos = 0;
	p->done = 0;
	pthread_mutex_unlock(&p->mu);

	OSStatus st = noErr;
	if (!p->started) {
		st = AudioOutputUnitStart(p->unit);
		if (st != noErr) {
			goto done;
		}
		p->started = 1;

	}

	// Wait until the render callback has consumed the last sample, then a
	// little longer for the device's own latency: done means the unit has
	// read our buffer, not that the cone has stopped moving. PTT drops when
	// this returns, so the tail matters.
	//
	// The wait has a deadline: the audio's own length and CA_PLAY_GRACE
	// more. It had none, and this is the call the transmitter is keyed
	// across: if the unit stopped asking for audio the call never came back,
	// the radio stayed keyed until the PTT guard's timer let go of it, and
	// the goroutine that transmits stayed here for good. Whether macOS stops
	// the callback when the output device is unplugged has not been tried;
	// the deadline does not depend on the answer.
	if (ca_player_wait(p, (double)n / CA_RATE + CA_PLAY_GRACE) != 0) {
		st = CA_PLAY_STALLED;
		// The unit is not doing what a started unit does. Stop it, so the
		// next transmission starts it again and has a chance; if the stop
		// fails there is nothing more to try, and the next start says so.
		AudioOutputUnitStop(p->unit);
		p->started = 0;
		goto done;
	}
	usleep(30000);

done:
	pthread_mutex_lock(&p->mu);
	p->src = NULL;
	p->n = 0;
	p->pos = 0;
	pthread_mutex_unlock(&p->mu);
	free(copy);
	return (int)st;
}

void ca_player_close(ca_player *p) {
	if (p == NULL) {
		return;
	}
	if (p->unit != NULL) {
		if (p->started) {
			AudioOutputUnitStop(p->unit);
		}
		AudioUnitUninitialize(p->unit);
		AudioComponentInstanceDispose(p->unit);
		p->unit = NULL;
	}
	pthread_mutex_destroy(&p->mu);
	pthread_cond_destroy(&p->cv);
	free(p);
}
