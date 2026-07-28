// Package phy defines the boundary between the link layer and whatever
// waveform is actually on the air.
//
// Everything above this interface — the ARQ session, the TNC dialect, PTT
// timing — is waveform-agnostic. That is the whole point: M0 ships a slow,
// simple, dependency-free FSK modem so the entire chain can be exercised over a
// cable today, and the FM-optimised OFDM waveform planned for M2 slots in
// behind the same interface without the layers above noticing.
package phy

import "time"

// Modem is a complete modulator/demodulator for one waveform.
type Modem interface {
	// Name identifies the waveform in logs and on the wire.
	Name() string
	// SampleRate is the audio sample rate the modem expects, in Hz.
	SampleRate() int
	// MaxPayload is the largest payload a single frame can carry, in bytes.
	MaxPayload() int
	// Modulate turns one payload into audio samples, including whatever
	// preamble and ramping the waveform needs.
	Modulate(payload []byte) ([]int16, error)
	// FrameDuration reports how long a frame carrying n payload bytes will
	// occupy the channel. The link layer needs this to budget turnaround and
	// to enforce transmit-time limits.
	FrameDuration(n int) time.Duration
	// NewReceiver creates an independent demodulator instance.
	NewReceiver() Receiver
}

// Receiver demodulates a continuous sample stream.
type Receiver interface {
	// Process consumes a chunk of samples and returns every frame that
	// completed within it. Frames are returned already integrity-checked, so
	// a returned payload is one the transmitter actually sent.
	Process(samples []int16) [][]byte
	// Level reports a recent signal level estimate in the range 0..1. The link
	// layer uses it for carrier sense; it is an energy measure only and says
	// nothing about whether the energy is our waveform.
	Level() float64
	// Reset discards partial state, e.g. after a transmission of our own.
	Reset()
}

// CRC16 computes CRC-16/CCITT-FALSE, used by the M0 waveform to verify frames.
// Chosen for being universally available in other ham software, so captures can
// be cross-checked with existing tools.
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
