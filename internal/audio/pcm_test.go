package audio

import (
	"bytes"
	"slices"
	"testing"
)

// Samples cross to a helper's pipe, to winmm and to a mono ALSA stream as
// S16LE, and every one of those is told so by name ("-f S16_LE", "-e
// signed-integer" on a little-endian machine, the WAVEFORMATEX, the ALSA
// format). Swapped, each sample is another number and the transmission is
// noise at full level. The only test that noticed was the ALSA round trip,
// which builds on Linux alone, so on the Mac where `make check` and the
// pre-push hook run the order could be swapped with everything passing
// (audit 2026-12-27, radio-audio-06). This one builds everywhere.
func TestSamplesCrossAsLittleEndian(t *testing.T) {
	samples := []int16{1, -2, 0x1234, -32768, 32767, 0}
	wire := []byte{0x01, 0x00, 0xfe, 0xff, 0x34, 0x12, 0x00, 0x80, 0xff, 0x7f, 0x00, 0x00}
	if got := samplesToBytes(samples); !bytes.Equal(got, wire) {
		t.Errorf("samples %v were written as % x, want % x", samples, got, wire)
	}
	if got := bytesToSamples(wire); !slices.Equal(got, samples) {
		t.Errorf("bytes % x were read as %v, want %v", wire, got, samples)
	}
	// Half a sample at the end of a read is not a sample.
	if got := bytesToSamples(append(slices.Clone(wire), 0x55)); !slices.Equal(got, samples) {
		t.Errorf("a trailing odd byte changed what was read: %v", got)
	}
}
