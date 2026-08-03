// Package audio moves 16-bit mono samples to and from a sound card.
//
// The modem is half-duplex: it captures continuously and plays in bursts while
// PTT is asserted. That shapes the interface — Capture is a long-lived stream,
// Play is a call that returns once the samples have actually left the card.
// Play must not return early, because the caller drops PTT immediately
// afterwards and any buffered audio would be truncated mid-transmission.
//
// No backend uses cgo. Linux talks to /dev/snd directly and Windows calls
// winmm through syscall, so `go build` keeps working on a fresh Raspberry Pi
// with no libraries installed and cross-compiling stays one command. macOS has
// no native backend and shells out to sox, which is acceptable because macOS
// is a development platform here, not a station.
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
)

// SampleRate is fixed for now. 48 kHz is what every USB sound card supports
// natively, and matches the OFDM waveform planned for M2.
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

// DefaultBackend is the backend used when none is named: the one an
// operator's machine can run without installing anything.
func DefaultBackend() string {
	switch runtime.GOOS {
	case "windows":
		return "winmm"
	case "darwin":
		// No native backend here, and macOS ships no arecord either, so the
		// honest default is the one that needs `brew install sox`.
		return "sox"
	default:
		return "alsa"
	}
}

// Config selects and configures a backend.
type Config struct {
	// Backend is "alsa" (Linux, native), "alsa-exec" (Linux, via arecord and
	// aplay — the fallback for a card the native path cannot negotiate with),
	// "winmm" (Windows, native), "sox" (portable, dev machines), "wav"
	// (offline files, used by tests and the channel simulator) or "null".
	// Empty means DefaultBackend().
	Backend string
	// Capture and Playback name the device in whatever form the backend
	// understands: an ALSA device string such as "plughw:CARD=Device,DEV=0",
	// a sox device name, a winmm device index or name substring, or a file
	// path for the wav backend.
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
	case "sox":
		return openExec(cfg, soxCommands)
	case "wav":
		return openWAV(cfg)
	case "null":
		return openNull(cfg), nil
	default:
		return nil, fmt.Errorf("audio: unknown backend %q (want alsa, alsa-exec, winmm, sox, wav or null)", cfg.Backend)
	}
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
