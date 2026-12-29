//go:build darwin && cgo

package audio

/*
#cgo CFLAGS: -Wall -Wno-deprecated-declarations
#cgo LDFLAGS: -framework AudioToolbox -framework CoreAudio -framework CoreFoundation
#include <stdlib.h>
#include "coreaudio_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// coreAudioAvailable is what DefaultBackend consults. It is a constant per
// build rather than a runtime check: the backend either compiled in or it did
// not.
const coreAudioAvailable = true

// caDevice is one CoreAudio device as the HAL describes it.
//
// Name is not an identifier. An AIOC registers two devices both called "AIOC
// Audio", one carrying only input channels and one only output, which is why
// UID exists and why every lookup here is filtered by direction first.
type caDevice struct {
	Name string
	UID  string
	In   int
	Out  int
	Rate float64
}

func (d caDevice) channels(wantInput bool) int {
	if wantInput {
		return d.In
	}
	return d.Out
}

// caDevices enumerates the HAL in its own order, which is the order a
// name-matching lookup would resolve in. Devices with no channels in either
// direction are dropped: they are not something a modem can be pointed at.
func caDevices() []caDevice {
	n := int(C.ca_device_count())
	if n <= 0 {
		return nil
	}
	const nameLen, uidLen = 256, 512
	name := (*C.char)(C.malloc(nameLen))
	uid := (*C.char)(C.malloc(uidLen))
	defer C.free(unsafe.Pointer(name))
	defer C.free(unsafe.Pointer(uid))

	out := make([]caDevice, 0, n)
	for i := 0; i < n; i++ {
		var in, outCh C.int
		var rate C.double
		if C.ca_device_info(C.int(i), name, nameLen, uid, uidLen, &in, &outCh, &rate) == 0 {
			continue
		}
		d := caDevice{
			Name: C.GoString(name),
			UID:  C.GoString(uid),
			In:   int(in),
			Out:  int(outCh),
			Rate: float64(rate),
		}
		if d.In == 0 && d.Out == 0 {
			continue
		}
		out = append(out, d)
	}
	return out
}

func caDefaultUID(wantInput bool) string {
	const uidLen = 512
	uid := (*C.char)(C.malloc(uidLen))
	defer C.free(unsafe.Pointer(uid))
	want := C.int(0)
	if wantInput {
		want = 1
	}
	if C.ca_default_uid(want, uid, uidLen) == 0 {
		return ""
	}
	return C.GoString(uid)
}

// resolveDevice turns what the operator typed into exactly one device.
//
// The direction is half the query, and it is the half sox does not have: a
// name shared by an input-only and an output-only device is ambiguous as a
// string and completely unambiguous as "the input called that". So the
// candidate set is filtered by direction before any matching happens, and the
// duplicate-name case that makes an AIOC unusable through sox never arises.
//
// A UID is accepted too, because it is the only spelling guaranteed to be
// unique, and it is what this backend prints when it has to ask the operator
// to choose.
func resolveDevice(spec string, wantInput bool) (caDevice, string, error) {
	return caPick(caDevices(), caDefaultUID(wantInput), spec, wantInput)
}

// caPick is resolveDevice's logic with the machine taken out of it, so the
// duplicate-name case that cost a bring-up session can be tested without an
// AIOC plugged in.
//
// The second return is a note for the log, non-empty only when the choice was
// made rather than stated. Nothing here picks a device quietly.
func caPick(all []caDevice, defaultUID, spec string, wantInput bool) (caDevice, string, error) {
	dir := "playback"
	if wantInput {
		dir = "capture"
	}
	var usable []caDevice
	for _, d := range all {
		if d.channels(wantInput) > 0 {
			usable = append(usable, d)
		}
	}
	if len(usable) == 0 {
		return caDevice{}, "", fmt.Errorf("audio: coreaudio: no %s device on this machine", dir)
	}

	spec = strings.TrimSpace(spec)
	if spec == "" {
		// A radio interface, when there is exactly one, beats the system
		// default — which on a desktop Mac is a headset or the built-in
		// speakers, and transmitting into those is a station that does nothing
		// while appearing to work.
		var radios []caDevice
		for _, d := range usable {
			if looksLikeRadioInterface(d.Name) {
				radios = append(radios, d)
			}
		}
		switch len(radios) {
		case 1:
			return radios[0], fmt.Sprintf(
				"no -%s given; chose the only attached device that looks like a radio interface", flagFor(wantInput)), nil
		case 0:
			// Nothing recognisable. Fall through to the system default, which
			// is at least what the operator's machine is already set to.
		default:
			var names []string
			for _, d := range radios {
				names = append(names, fmt.Sprintf("%q", d.Name))
			}
			return caDevice{}, "", fmt.Errorf(
				"audio: coreaudio: %d attached devices look like radio interfaces (%s); "+
					"name the one to use with -%s rather than leaving it to chance",
				len(radios), strings.Join(names, ", "), flagFor(wantInput))
		}

		for _, d := range usable {
			if d.UID == defaultUID {
				return d, fmt.Sprintf(
					"no -%s given and no radio interface recognised; using this machine's default %s device",
					flagFor(wantInput), dir), nil
			}
		}
		return caDevice{}, "", fmt.Errorf("audio: coreaudio: no default %s device is configured; "+
			"name one with -%s (%s)", dir, flagFor(wantInput), caNameList(usable))
	}

	for _, d := range usable {
		if d.UID == spec {
			return d, "", nil
		}
	}

	var byName []caDevice
	for _, d := range usable {
		if strings.EqualFold(d.Name, spec) {
			byName = append(byName, d)
		}
	}
	switch len(byName) {
	case 1:
		return byName[0], "", nil
	case 0:
		// Say whether the name exists in the other direction. Pointing -in at a
		// playback-only device is an easy mistake and an unhelpful error.
		for _, d := range all {
			if strings.EqualFold(d.Name, spec) {
				return caDevice{}, "", fmt.Errorf(
					"audio: coreaudio: %q has no %s channels (it is %s-only); available: %s",
					spec, dir, otherDir(wantInput), caNameList(usable))
			}
		}
		return caDevice{}, "", fmt.Errorf("audio: coreaudio: no %s device named %q; available: %s",
			dir, spec, caNameList(usable))
	default:
		var uids []string
		for _, d := range byName {
			uids = append(uids, fmt.Sprintf("%q", d.UID))
		}
		return caDevice{}, "", fmt.Errorf(
			"audio: coreaudio: %d %s devices are named %q; pass one of these UIDs to -%s instead: %s",
			len(byName), dir, spec, flagFor(wantInput), strings.Join(uids, " "))
	}
}

func flagFor(wantInput bool) string {
	if wantInput {
		return "in"
	}
	return "out"
}

func otherDir(wantInput bool) string {
	if wantInput {
		return "playback"
	}
	return "capture"
}

// caNameList renders the choices an operator has, de-duplicated, so an error
// message doubles as the listing they would otherwise have to go and run.
func caNameList(devs []caDevice) string {
	seen := map[string]bool{}
	var names []string
	for _, d := range devs {
		if !seen[d.Name] {
			seen[d.Name] = true
			names = append(names, fmt.Sprintf("%q", d.Name))
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// ListDevices reports the capture and playback devices CoreAudio knows about.
//
// A name appearing in both lists is not one device that does both: on this
// platform it is frequently two, and only one of them will answer a request
// for a given direction. That is invisible in a flat listing, so the listing
// is built from the same direction-filtered view the resolver uses.
// DeviceVolumes reports a device's input and output volume as 0..1, addressed
// by name and never by default: reading the AIOC's levels here does not make it
// the machine's default device or touch whichever device is. A value of -1
// means that direction has no software volume control, which many interfaces
// genuinely do not — that is not an error, it is a fixed-gain device.
func DeviceVolumes(name string) (in, out float64, ok bool) {
	in, out = -1, -1
	// One name, possibly two devices. An AIOC presents its capture and its
	// playback as separate CoreAudio devices that share the name "AIOC Audio",
	// so the input volume lives on the one with input channels and the output
	// volume on the one with output channels. Matching by name alone and
	// asking a single device for both directions reads the wrong scope on the
	// wrong device — which reported the input as having no control at all,
	// while Audio MIDI Setup plainly had a slider for it.
	for _, d := range caDevices() {
		if d.Name != name {
			continue
		}
		uid := C.CString(d.UID)
		if d.In > 0 {
			in = float64(C.ca_input_volume(uid))
		}
		if d.Out > 0 {
			out = float64(C.ca_output_volume(uid))
		}
		C.free(unsafe.Pointer(uid))
		ok = true
	}
	return in, out, ok
}

// soxDeviceLists is what the sox name check needs, from one enumeration:
// each direction's devices, and in all each device's name once per device
// whatever its direction, so that two devices sharing a name show as two.
// The two directions alone cannot show that: an AIOC's two devices are filed
// under one direction each.
func soxDeviceLists() (capture, playback, all []string, ok bool) {
	for _, d := range caDevices() {
		if d.In > 0 {
			capture = append(capture, d.Name)
		}
		if d.Out > 0 {
			playback = append(playback, d.Name)
		}
		all = append(all, d.Name)
	}
	return capture, playback, all, true
}

func ListDevices() (capture, playback []string, ok bool) {
	for _, d := range caDevices() {
		if d.In > 0 {
			capture = append(capture, d.Name)
		}
		if d.Out > 0 {
			playback = append(playback, d.Name)
		}
	}
	return capture, playback, true
}

type coreAudioDevice struct {
	cfg Config
	in  caDevice
	out caDevice

	mu       sync.Mutex
	capture  *C.ca_capture
	player   caPlayer
	closed   bool
	overruns uint64
	// playing is set while a transmission is inside the player, and orphan
	// is the player Close left for that transmission to free. See Close.
	playing bool
	orphan  caPlayer

	// Held for a whole transmission, so it cannot be the lock that guards the
	// fields above — Close has to stay callable while audio is playing.
	playMu sync.Mutex
}

// caPlayer is the part of an open playback unit a transmission needs. A
// cPlayer is the only one outside the tests, as with alsa's periodWriter:
// the interface is there so that what Play and Close do to each other can
// be run without a sound card.
type caPlayer interface {
	// play returns once the samples have left the card.
	play(samples []int16) error
	// free stops the unit and releases its memory. Nothing may be inside
	// play when it is called, or call play after it.
	free()
}

// cPlayer is the real one, in coreaudio_darwin.c.
type cPlayer struct{ p *C.ca_player }

func (c cPlayer) play(samples []int16) error {
	st := C.ca_player_play(c.p, (*C.int16_t)(unsafe.Pointer(&samples[0])), C.int(len(samples)))
	if st == C.CA_PLAY_STALLED {
		// The same words as the winmm backend's, which has had this
		// deadline from the start: the caller unkeys on any error, and the
		// operator reads the same fault the same way on either system.
		return fmt.Errorf("audio: playback stalled: the output unit did not take %d samples in time", len(samples))
	}
	return caError("playback", st)
}

// playbackWaitTimesOut runs the wait a transmission makes for its audio to be
// taken, against an output unit that never takes any, and reports whether it
// gave up within the limit it was given. It opens no device: it is how the
// deadline is tested on a machine with no radio interface.
func playbackWaitTimesOut(limit time.Duration) bool {
	return C.ca_player_wait_unrendered(C.double(limit.Seconds())) != 0
}

func (c cPlayer) free() { C.ca_player_close(c.p) }

func openCoreAudio(cfg Config) (Device, error) {
	in, inNote, err := resolveDevice(cfg.Capture, true)
	if err != nil {
		return nil, err
	}
	out, outNote, err := resolveDevice(cfg.Playback, false)
	if err != nil {
		return nil, err
	}
	// A device this process chose says so at INFO. An operator reading a log
	// should never have to work out which cable the modem picked.
	if inNote != "" {
		cfg.Logger.Info("audio: capture device selected automatically",
			"device", in.Name, "uid", in.UID, "why", inNote)
	}
	if outNote != "" {
		cfg.Logger.Info("audio: playback device selected automatically",
			"device", out.Name, "uid", out.UID, "why", outNote)
	}

	cfg.Logger.Info("audio: playback will bind", "name", out.Name, "uid", out.UID,
		"out_channels", out.Out)
	// Opened here rather than at the first transmission. A playback device that
	// cannot be opened is a station that cannot transmit, and finding that out
	// mid-session — after carrier sense, after key-up — turns a configuration
	// error into what looks like a dead link.
	uid := C.CString(out.UID)
	defer C.free(unsafe.Pointer(uid))
	var cerr C.int
	player := C.ca_player_open(uid, &cerr)
	if player == nil {
		return nil, caError("opening playback device "+out.Name, cerr)
	}

	// The playback device's own volume control, checked at open. This is the
	// transmit-side blind spot that cost two separate days: macOS keeps a
	// per-device output volume, Sound settings only shows the *default*
	// device's, and a modem playing into a muted interface keys the radio and
	// transmits silence. Nothing downstream can see it — the samples left the
	// process at full amplitude — so the symptom is a carrier with no
	// modulation and a far station that decodes nothing, which reads as an RF
	// fault. Both machines here have now presented exactly that, one from a
	// muted default output, one from this.
	//
	// Raised rather than merely reported, because there is no correct reason
	// for a radio interface to sit at 3%: it is not a monitor anybody
	// listens to, and the transmit level into the radio is set by the
	// interface's own attenuation and the radio's gain, not by this fader.
	// A device with no volume control at all reads -1 and is left alone.
	if vol := float32(C.ca_output_volume(uid)); vol >= 0 && vol < 0.99 {
		if C.ca_set_output_volume(uid, 1.0) == 1 {
			cfg.Logger.Warn("audio: playback device volume was turned down; raised to full",
				"device", out.Name, "was", fmt.Sprintf("%.0f%%", vol*100))
		} else {
			cfg.Logger.Warn("audio: playback device volume is turned down and could not "+
				"be raised — the radio will be keyed with little or no audio",
				"device", out.Name, "at", fmt.Sprintf("%.0f%%", vol*100))
		}
	}

	d := &coreAudioDevice{cfg: cfg, in: in, out: out, player: cPlayer{player}}
	for _, dev := range []caDevice{in, out} {
		// AudioQueue will resample rather than refuse, so this is a warning and
		// not a failure — but a modem whose samples are being rate-converted
		// has a reason for whatever it sees on the air, and that reason should
		// not have to be guessed at.
		if dev.Rate != 0 && dev.Rate != SampleRate {
			cfg.Logger.Warn("audio: device is not natively 48 kHz; CoreAudio will resample",
				"device", dev.Name, "device_rate", dev.Rate, "modem_rate", SampleRate)
		}
	}
	return d, nil
}

func (d *coreAudioDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, fmt.Errorf("audio: device closed")
	}
	if d.capture != nil {
		d.mu.Unlock()
		return nil, fmt.Errorf("audio: already capturing")
	}
	uid := C.CString(d.in.UID)
	defer C.free(unsafe.Pointer(uid))
	var cerr C.int
	c := C.ca_capture_open(uid, C.int(d.cfg.ChunkSamples), &cerr)
	if c == nil {
		d.mu.Unlock()
		return nil, caError("opening capture device "+d.in.Name, cerr)
	}
	d.capture = c
	d.mu.Unlock()

	// ca_capture_read blocks in C, so cancellation cannot be a select: the only
	// thing that wakes it is the device closing underneath it.
	go func() {
		<-ctx.Done()
		d.stopCapture()
	}()

	out := make(chan []int16, captureQueue)
	go func() {
		defer close(out)
		n := d.cfg.ChunkSamples
		buf := (*C.int16_t)(C.malloc(C.size_t(n * 2)))
		defer C.free(unsafe.Pointer(buf))
		for {
			got := int(C.ca_capture_read(c, buf, C.int(n)))
			if got <= 0 {
				return
			}
			chunk := make([]int16, got)
			copy(chunk, unsafe.Slice((*int16)(unsafe.Pointer(buf)), got))
			// A card that dropped samples has punched a hole in the received
			// audio. Unreported, that is indistinguishable from a station that
			// never transmitted — the lesson this package was built around.
			if o := uint64(C.ca_capture_overruns(c)); o > d.overruns {
				d.cfg.Logger.Warn("audio: the sound card dropped samples — expect a corrupted or missing frame",
					"stream", "capture", "samples", o-d.overruns)
				d.overruns = o
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// CaptureBacklog implements CaptureBacklogger. Known from the start: the ring
// and the queue buffers are sized from the chunk, in coreaudio_darwin.c, and
// that file is asked for the count so the two cannot disagree.
//
// This is the deepest path of any backend, and unlike ALSA's the bound is one
// the audio really reaches: a full ring drops its oldest chunk and keeps
// running, so the oldest audio it hands over is always a full ring old.
func (d *coreAudioDevice) CaptureBacklog() (time.Duration, bool) {
	chunk := d.cfg.ChunkSamples
	if chunk <= 0 {
		chunk = 4800 // what ca_capture_open assumes for a chunk it is not given
	}
	return samplesAsDuration((int(C.ca_capture_depth_chunks()) + queuedChunks) * chunk), true
}

func (d *coreAudioDevice) stopCapture() {
	d.mu.Lock()
	c := d.capture
	d.capture = nil
	d.mu.Unlock()
	if c != nil {
		C.ca_capture_close(c)
	}
}

func (d *coreAudioDevice) Play(samples []int16) error {
	if len(samples) == 0 {
		return nil
	}
	// A closed device says so at once. Asked only after the wait below, a
	// Play that came after Close would stand behind the transmission still
	// playing to be told, and into a device that has gone that one may
	// never come out.
	d.mu.Lock()
	closed := d.closed || d.player == nil
	d.mu.Unlock()
	if closed {
		return fmt.Errorf("audio: device closed")
	}
	// One transmission at a time. The queue is shared and half-duplex is not a
	// suggestion here — two overlapping calls would interleave their samples.
	d.playMu.Lock()
	defer d.playMu.Unlock()

	// Asked again, and the player looked up only now, with the turn in
	// hand. The player used to be read before the wait for the turn, and a
	// Close in that wait freed it: the transmission then went into memory
	// that was no longer the player's.
	d.mu.Lock()
	if d.closed || d.player == nil {
		d.mu.Unlock()
		return fmt.Errorf("audio: device closed")
	}
	p := d.player
	d.playing = true
	d.mu.Unlock()

	err := p.play(samples)

	d.mu.Lock()
	d.playing = false
	orphan := d.orphan
	d.orphan = nil
	d.mu.Unlock()
	if orphan != nil {
		// Close came while this transmission was in the player and left
		// it to be freed here.
		orphan.free()
	}
	return err
}

// Close stops capture, refuses every later Play, and frees the player —
// unless a transmission is inside it, in which case that transmission frees
// it on its way out.
//
// It used to free the player at once, under a Play that held the pointer:
// ca_player_close destroys the mutex and condition the transmission is
// waiting on and frees the struct the render callback is reading (found by
// reading, test audit 2026-12-28). Waiting for the transmission instead
// would be simpler and wrong: Close has to stay callable while audio is
// playing, and a transmission into a device that has gone may never return.
// So the transmission in hand plays out. The transmitter is not held up by
// it: internal/radio closes the keyer, which unkeys, before it closes this.
func (d *coreAudioDevice) Close() error {
	d.stopCapture()
	d.mu.Lock()
	p := d.player
	d.player = nil
	d.closed = true
	if d.playing && p != nil {
		// Only the Close that took the player hands it over: a second
		// Close in the same transmission has none, and must not put
		// nothing in the first one's place.
		d.orphan, p = p, nil
	}
	d.mu.Unlock()
	if p != nil {
		p.free()
	}
	return nil
}

func (d *coreAudioDevice) logger() *slog.Logger { return d.cfg.Logger }

func (d *coreAudioDevice) String() string {
	return fmt.Sprintf("coreaudio in=%s out=%s @%d Hz", d.in.Name, d.out.Name, SampleRate)
}

// caError turns an OSStatus into something an operator can act on. CoreAudio
// reports most failures as four printable characters packed into an integer,
// which is unreadable as a number and obvious as text.
func caError(op string, st C.int) error {
	code := int32(st)
	if code == 0 {
		return nil
	}
	if s := fourCC(uint32(code)); s != "" {
		return fmt.Errorf("audio: coreaudio: %s failed: %s (OSStatus %d)", op, s, code)
	}
	return fmt.Errorf("audio: coreaudio: %s failed: OSStatus %d", op, code)
}

func fourCC(v uint32) string {
	b := [4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return ""
		}
	}
	return "'" + string(b[:]) + "'"
}
