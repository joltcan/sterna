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
// the operator having to rename anything. The queues are opened once.
//
// AudioQueue rather than AUHAL deliberately. AUHAL callbacks run on a realtime
// thread where a cgo transition into Go is a hazard; AudioQueue's run on an
// internal worker thread and are allowed to block, which is what lets the ring
// below use an ordinary mutex. AudioQueue also converts sample rate and
// channel count to the client format, so a card that is not natively 48 kHz
// mono still works instead of failing to open.
//
// No Go pointer is ever stored on the C side: playback copies its samples into
// malloc'd memory for the duration of the call. That is one memcpy per
// transmission and it keeps the cgo pointer rules satisfied by construction
// rather than by argument.

#include "coreaudio_darwin.h"

#include <AudioToolbox/AudioToolbox.h>
#include <CoreAudio/CoreAudio.h>
#include <CoreFoundation/CoreFoundation.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>

// kAudioObjectPropertyElementMain is spelled ...Master on SDKs before macOS 12
// and is an enum constant rather than a macro, so neither name can be tested
// for. Both have always been zero.
#define CA_ELEM 0

// Capture uses four queue buffers of one chunk each: enough that a late worker
// thread does not drop audio, few enough that a chunk still arrives promptly.
#define CA_CAPTURE_BUFFERS 4

// The ring holds this many chunks. At the 100 ms chunk the modem asks for that
// is about a second and a half of slack, which covers a garbage-collection
// pause without pretending a stalled reader is survivable.
#define CA_RING_CHUNKS 16

// Playback recycles three buffers of an eighth of a second. Small enough that
// the tail of a transmission is not padded with silence, large enough that the
// refill callback is not called thousands of times per transmission.
#define CA_PLAY_BUFFERS 3
#define CA_PLAY_FRAMES (48000 / 8)

static void ca_asbd(AudioStreamBasicDescription *a) {
	memset(a, 0, sizeof(*a));
	a->mSampleRate = 48000;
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
	return st;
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

struct ca_player {
	AudioQueueRef q;
	AudioQueueBufferRef bufs[CA_PLAY_BUFFERS];

	int16_t *src; // malloc'd copy, never a Go pointer
	int n;
	int pos;
	int stopping;
	int done;
	pthread_mutex_t mu;
	pthread_cond_t cv;
};

// Refills one buffer from the pending transmission. When the source runs out
// it asks for an asynchronous stop, which plays out what is already queued
// rather than truncating it — Play must not return before the audio has left
// the card, because PTT drops the moment it does.
static void ca_play_cb(void *ud, AudioQueueRef q, AudioQueueBufferRef buf) {
	ca_player *p = (ca_player *)ud;
	pthread_mutex_lock(&p->mu);
	int remain = p->n - p->pos;
	int cap = (int)(buf->mAudioDataBytesCapacity / 2);
	int take = remain < cap ? remain : cap;
	if (take > 0) {
		memcpy(buf->mAudioData, p->src + p->pos, (size_t)take * 2);
		buf->mAudioDataByteSize = (UInt32)(take * 2);
		p->pos += take;
		pthread_mutex_unlock(&p->mu);
		AudioQueueEnqueueBuffer(q, buf, 0, NULL);
		return;
	}
	int stop = !p->stopping;
	p->stopping = 1;
	pthread_mutex_unlock(&p->mu);
	if (stop) {
		AudioQueueStop(q, false);
	}
}

// IsRunning goes false only after the hardware has finished with the last
// buffer, which is the honest "it has been played" signal. Counting completed
// buffers is not: a buffer the queue has consumed is still in front of the
// converter and the card.
static void ca_play_running_cb(void *ud, AudioQueueRef q, AudioQueuePropertyID id) {
	ca_player *p = (ca_player *)ud;
	UInt32 running = 0;
	UInt32 size = sizeof(running);
	if (AudioQueueGetProperty(q, id, &running, &size) != noErr) {
		running = 0;
	}
	if (running) {
		return;
	}
	pthread_mutex_lock(&p->mu);
	p->done = 1;
	pthread_cond_broadcast(&p->cv);
	pthread_mutex_unlock(&p->mu);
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

	AudioStreamBasicDescription asbd;
	ca_asbd(&asbd);
	OSStatus st = AudioQueueNewOutput(&asbd, ca_play_cb, p, NULL, NULL, 0, &p->q);
	if (st != noErr) {
		goto fail;
	}
	st = ca_set_device(p->q, uid);
	if (st != noErr) {
		goto fail;
	}
	st = AudioQueueAddPropertyListener(p->q, kAudioQueueProperty_IsRunning, ca_play_running_cb, p);
	if (st != noErr) {
		goto fail;
	}
	for (int i = 0; i < CA_PLAY_BUFFERS; i++) {
		st = AudioQueueAllocateBuffer(p->q, (UInt32)(CA_PLAY_FRAMES * 2), &p->bufs[i]);
		if (st != noErr) {
			goto fail;
		}
	}
	return p;

fail:
	*err = (int)st;
	if (p->q != NULL) {
		AudioQueueDispose(p->q, true);
	}
	pthread_mutex_destroy(&p->mu);
	pthread_cond_destroy(&p->cv);
	free(p);
	return NULL;
}

int ca_player_play(ca_player *p, const int16_t *samples, int n) {
	if (n <= 0) {
		return 0;
	}
	// Copied out of Go's heap for the duration of the transmission. The audio
	// thread reads this from a callback, and a Go pointer held in C memory
	// across a call is exactly what the cgo rules forbid.
	int16_t *copy = malloc((size_t)n * sizeof(int16_t));
	if (copy == NULL) {
		return kAudio_MemFullError;
	}
	memcpy(copy, samples, (size_t)n * sizeof(int16_t));

	pthread_mutex_lock(&p->mu);
	p->src = copy;
	p->n = n;
	p->pos = 0;
	p->stopping = 0;
	p->done = 0;
	pthread_mutex_unlock(&p->mu);

	// One status for the whole function. Declaring it inside the priming loop
	// let `goto done` skip past the outer declaration, so an enqueue that
	// failed returned whatever was on the stack — a transmission reported as
	// successful having never been queued. The compiler caught it; the radio
	// would not have.
	OSStatus st = noErr;

	// Prime by hand rather than waiting to be asked: a queue started with no
	// data in it can reach the end of its first buffer before the callback has
	// filled anything, and the transmission opens with a click of silence.
	int primed = 0;
	for (int i = 0; i < CA_PLAY_BUFFERS; i++) {
		pthread_mutex_lock(&p->mu);
		int remain = p->n - p->pos;
		int room = (int)(p->bufs[i]->mAudioDataBytesCapacity / 2);
		int take = remain < room ? remain : room;
		if (take > 0) {
			memcpy(p->bufs[i]->mAudioData, p->src + p->pos, (size_t)take * 2);
			p->bufs[i]->mAudioDataByteSize = (UInt32)(take * 2);
			p->pos += take;
		}
		pthread_mutex_unlock(&p->mu);
		if (take <= 0) {
			break;
		}
		st = AudioQueueEnqueueBuffer(p->q, p->bufs[i], 0, NULL);
		if (st != noErr) {
			goto done;
		}
		primed++;
	}
	// Nothing to play is not a failure; it is a caller that asked for silence.
	if (primed == 0) {
		goto done;
	}

	st = AudioQueueStart(p->q, NULL);
	if (st != noErr) {
		goto done;
	}
	pthread_mutex_lock(&p->mu);
	while (!p->done) {
		pthread_cond_wait(&p->cv, &p->mu);
	}
	pthread_mutex_unlock(&p->mu);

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
	if (p->q != NULL) {
		AudioQueueRemovePropertyListener(p->q, kAudioQueueProperty_IsRunning, ca_play_running_cb, p);
		AudioQueueStop(p->q, true);
		AudioQueueDispose(p->q, true);
		p->q = NULL;
	}
	pthread_mutex_destroy(&p->mu);
	pthread_cond_destroy(&p->cv);
	free(p);
}
