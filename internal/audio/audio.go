// Package audio moves 16-bit mono samples to and from a sound card.
//
// The modem is half-duplex: it captures continuously and plays in bursts while
// PTT is asserted. That shapes the interface — Capture is a long-lived stream,
// Play is a call that returns once the samples have actually left the card.
// Play must not return early, because the caller drops PTT immediately
// afterwards and any buffered audio would be truncated mid-transmission.
//
// Linux talks to /dev/snd directly and Windows calls winmm through syscall, so
// `go build` keeps working on a fresh Raspberry Pi with no libraries installed
// and cross-compiling stays one command for both.
//
// macOS is the exception, and it is a deliberate one. It was treated as a
// development platform and given the sox backend, but stations run on it, and
// sox cannot drive the hardware they run on: it selects a device by name, and
// an AIOC registers two CoreAudio devices sharing the name "AIOC Audio" — one
// input-only, one output-only — so the first match is always the output and
// capture is unreachable at any spelling. It also spawns a player process per
// transmission, 140-240 ms of it inside key-up. So darwin has a native
// CoreAudio backend, and it is the one place in this tree that uses cgo.
//
// That has a cost worth stating: cgo cannot be cross-compiled to darwin
// without the macOS SDK, so `make dist` builds the darwin targets natively on
// a Mac and everything else with CGO_ENABLED=0. A darwin binary built with cgo
// disabled still works — it falls back to sox, and says so.
//
// Shelling out was how Linux worked first, and it cost a week: audio piped
// through arecord loses samples silently, because the only signal a pipe can
// carry is a line on stderr that the reading end has no way to act on. That
// backend survives as "alsa-exec" for cards the native path cannot negotiate
// with, and the lesson is the reason Device has no way to fail quietly.
package audio

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"time"
)

// SampleRate is fixed. 48 kHz is what every USB sound card supports natively,
// and it is the rate the OFDM waveform is built for.
const SampleRate = 48000

// Device is a half-duplex mono audio interface.
type Device interface {
	// Capture starts streaming captured audio until ctx is cancelled. Each
	// chunk is a slice of mono samples at SampleRate.
	Capture(ctx context.Context) (<-chan []int16, error)
	// Play writes samples to the card and returns only once they have been
	// played out.
	Play(samples []int16) error
	// Close releases the device.
	Close() error
	// String describes the device for logs.
	String() string
}

// CaptureBacklogger is implemented by a Device that knows how much captured
// audio its own pipeline can be holding: everything between the sound card
// and whoever reads the channel Capture returned.
//
// It is optional because not every backend can know. arecord and sox buffer
// inside another process and behind a pipe, and a file has no clock. Those do
// not implement it, and a wrapper over one that does not reports known as
// false.
//
// The depth is a ceiling and must stay one. The consumer uses it to decide
// how long after keying up its own receiver may still be hearing audio from
// before the keyup; told too little, it would judge a transmission on audio
// captured before it began. So every stage that can hold a chunk is counted
// at its full size, including ones that are normally empty.
//
// known can be false on a backend that implements this, until the stream has
// been opened: ALSA's ring is the size the driver granted, which Capture is
// the first to learn. Ask after Capture, not at construction.
type CaptureBacklogger interface {
	CaptureBacklog() (depth time.Duration, known bool)
}

// CaptureBacklog reports the most captured audio dev's pipeline can hold, or
// false when dev cannot say. See CaptureBacklogger.
func CaptureBacklog(dev Device) (depth time.Duration, known bool) {
	if b, ok := dev.(CaptureBacklogger); ok {
		return b.CaptureBacklog()
	}
	return 0, false
}

// Unclocked is implemented by a Device whose capture is not tied to the clock:
// a recording, delivered as fast as it is read and then over.
//
// A consumer that judges how old its last chunk is needs to know. Against a
// sound card, audio that stops arriving is a fault and the last thing heard
// goes out of date; a file's minute of audio arrives in milliseconds, means
// the same whenever it is read, and its ending is the end of the input, not
// a card that has gone deaf.
type Unclocked interface {
	Unclocked() bool
}

// IsUnclocked reports whether dev says its capture is not tied to the clock.
// A device that does not say is a sound card.
func IsUnclocked(dev Device) bool {
	u, ok := dev.(Unclocked)
	return ok && u.Unclocked()
}

// HearsNothing is implemented by a Device that delivers no audio by design,
// which is the null one. Its silence is not a device that has stopped, so a
// station run on it is not to be given up as deaf. It is deaf all the same:
// this says nothing about whether the channel is clear.
type HearsNothing interface {
	HearsNothing() bool
}

// IsDeafByDesign reports whether dev says it never delivers audio.
func IsDeafByDesign(dev Device) bool {
	h, ok := dev.(HearsNothing)
	return ok && h.HearsNothing()
}

// captureQueue is how many chunks the channel behind every backend's capture
// holds. One constant, so the channel each backend makes and the depth it
// reports cannot come apart.
const captureQueue = 8

// queuedChunks is what the tail every backend shares can hold, in chunks: the
// channel, and the one chunk its reader has taken from the device and is
// waiting to send.
const queuedChunks = captureQueue + 1

// samplesAsDuration is how long n samples last at SampleRate.
func samplesAsDuration(n int) time.Duration {
	return time.Duration(n) * time.Second / SampleRate
}

// DefaultBackend is the backend used when none is named: the one an
// operator's machine can run without installing anything.
func DefaultBackend() string {
	switch runtime.GOOS {
	case "windows":
		return "winmm"
	case "darwin":
		if coreAudioAvailable {
			return "coreaudio"
		}
		// A CGO_ENABLED=0 build of this binary has no native path, and macOS
		// ships no arecord either, so the honest fallback is the one that needs
		// `brew install sox`.
		return "sox"
	default:
		return "alsa"
	}
}

// Config selects and configures a backend.
type Config struct {
	// Backend is "alsa" (Linux, native), "alsa-exec" (Linux, via arecord and
	// aplay — the fallback for a card the native path cannot negotiate with),
	// "winmm" (Windows, native), "coreaudio" (macOS, native, needs cgo),
	// "sox" (portable, and the macOS fallback without cgo), "wav" (offline
	// files, used by tests and the channel simulator) or "null".
	// Empty means DefaultBackend().
	Backend string
	// Capture and Playback name the device in whatever form the backend
	// understands: an ALSA device string such as "plughw:CARD=Device,DEV=0",
	// a sox device name, a winmm device index or name substring, a CoreAudio
	// device name or UID, or a file path for the wav backend.
	Capture  string
	Playback string
	// ChunkSamples is the capture granularity. 4800 samples is 100 ms, which
	// keeps carrier-sense responsive without waking the CPU constantly.
	ChunkSamples int
	// Logger receives the backend's own diagnostics. The one that matters is
	// the overrun: a card that dropped samples has silently punched a hole in
	// the received audio, and without a line in the log that is
	// indistinguishable from a station that never transmitted.
	Logger *slog.Logger
}

// Open builds a Device from cfg.
func Open(cfg Config) (Device, error) {
	if cfg.ChunkSamples <= 0 {
		cfg.ChunkSamples = SampleRate / 10
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	backend := strings.ToLower(cfg.Backend)
	if backend == "" {
		backend = DefaultBackend()
	}
	switch backend {
	case "alsa":
		return openALSA(cfg)
	case "alsa-exec":
		return openExec(cfg, alsaCommands)
	case "winmm":
		return openWinMM(cfg)
	case "coreaudio":
		return openCoreAudio(cfg)
	case "sox":
		checkSoxDeviceNames(cfg)
		return openExec(cfg, soxCommands)
	case "wav":
		return openWAV(cfg)
	case "null":
		return openNull(cfg), nil
	default:
		return nil, fmt.Errorf("audio: unknown backend %q (want alsa, alsa-exec, winmm, coreaudio, sox, wav or null)", cfg.Backend)
	}
}

// radioInterfaceHints are substrings of the names sound cards use when they
// are radio interfaces rather than something a person listens to.
//
// This exists because the system default device is almost never the radio. A
// station started with no -in or -out lands on whatever macOS or ALSA last
// pointed at — on the machine this was written on, a wireless headset — and
// then transmits into it, or listens to it, with nothing in the log to say so.
//
// A hint is not a decision. Matching one only makes a device eligible to be
// chosen when it is the *only* candidate, and the choice is always logged; two
// matches are an error rather than a guess. Getting this wrong silently is the
// failure this codebase is least willing to ship, so the heuristic is allowed
// to be helpful and not allowed to be quiet.
//
// Verified against an AIOC, which CoreAudio names "AIOC Audio" and ALSA
// enumerates as the card AllInOneCable, after its USB product string
// "All-In-One-Cable". The rest are the names these interfaces are documented
// to enumerate with. A wrong entry is bounded the same way as a right one: it
// still has to be the only match, and the choice it makes is logged.
var radioInterfaceHints = []string{
	"aioc",
	"allinonecable",
	"all-in-one-cable",
	"digirig",
	"usb pnp sound",
	"usb audio codec",
	"cm108",
}

// looksLikeRadioInterface reports whether a device name suggests a radio
// interface. Case-insensitive: CoreAudio, ALSA and winmm each capitalise these
// differently.
func looksLikeRadioInterface(name string) bool {
	n := strings.ToLower(name)
	for _, hint := range radioInterfaceHints {
		if strings.Contains(n, hint) {
			return true
		}
	}
	return false
}

// bytesToSamples reinterprets little-endian S16 bytes as samples.
func bytesToSamples(b []byte) []int16 {
	n := len(b) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(uint16(b[2*i]) | uint16(b[2*i+1])<<8) //nolint:gosec // PCM sample reinterpretation
	}
	return out
}

// samplesToBytes serialises samples as little-endian S16.
func samplesToBytes(s []int16) []byte {
	out := make([]byte, 2*len(s))
	for i, v := range s {
		u := uint16(v) //nolint:gosec // PCM sample reinterpretation
		out[2*i] = byte(u)
		out[2*i+1] = byte(u >> 8)
	}
	return out
}
