// Package audio moves 16-bit mono samples to and from a sound card.
//
// The modem is half-duplex: it captures continuously and plays in bursts while
// PTT is asserted. That shapes the interface — Capture is a long-lived stream,
// Play is a call that returns once the samples have actually left the card.
// Play must not return early, because the caller drops PTT immediately
// afterwards and any buffered audio would be truncated mid-transmission.
//
// M0 deliberately shells out to the system's audio tools instead of binding a
// C audio library. That keeps the build dependency-free (`go build` on a fresh
// Raspberry Pi, no cgo, trivial cross-compilation) and is easy to reason about
// while the protocol is the interesting part. A native backend replaces this
// later without touching callers; see docs/TESTING.md for the trade-off.
package audio

import (
	"context"
	"fmt"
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

// Config selects and configures a backend.
type Config struct {
	// Backend is "alsa" (Linux), "sox" (portable, dev machines), "wav"
	// (offline files, used by tests and the channel simulator) or "null".
	Backend string
	// Capture and Playback name the device in whatever form the backend
	// understands: an ALSA device string such as "plughw:CARD=Device,DEV=0",
	// a sox device name, or a file path for the wav backend.
	Capture  string
	Playback string
	// ChunkSamples is the capture granularity. 4800 samples is 100 ms, which
	// keeps carrier-sense responsive without waking the CPU constantly.
	ChunkSamples int
}

// Open builds a Device from cfg.
func Open(cfg Config) (Device, error) {
	if cfg.ChunkSamples <= 0 {
		cfg.ChunkSamples = SampleRate / 10
	}
	switch strings.ToLower(cfg.Backend) {
	case "", "alsa":
		return openExec(cfg, alsaCommands)
	case "sox":
		return openExec(cfg, soxCommands)
	case "wav":
		return openWAV(cfg)
	case "null":
		return openNull(cfg), nil
	default:
		return nil, fmt.Errorf("audio: unknown backend %q (want alsa, sox, wav or null)", cfg.Backend)
	}
}

// bytesToSamples reinterprets little-endian S16 bytes as samples.
func bytesToSamples(b []byte) []int16 {
	n := len(b) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(uint16(b[2*i]) | uint16(b[2*i+1])<<8)
	}
	return out
}

// samplesToBytes serialises samples as little-endian S16.
func samplesToBytes(s []int16) []byte {
	out := make([]byte, 2*len(s))
	for i, v := range s {
		u := uint16(v)
		out[2*i] = byte(u)
		out[2*i+1] = byte(u >> 8)
	}
	return out
}
