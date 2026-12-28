package audio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wavWithChunkSize is a mono 16-bit file at SampleRate holding four samples,
// whose chunk named id declares size octets whatever it really holds. With
// id "data" that is the data chunk itself; any other id is a chunk put ahead
// of it.
func wavWithChunkSize(t *testing.T, id string, size uint32) string {
	t.Helper()
	le := binary.LittleEndian
	raw := []byte("RIFF\x00\x00\x00\x00WAVEfmt ")
	raw = le.AppendUint32(raw, 16)
	raw = le.AppendUint16(raw, 1) // PCM
	raw = le.AppendUint16(raw, 1) // mono
	raw = le.AppendUint32(raw, SampleRate)
	raw = le.AppendUint32(raw, SampleRate*2)
	raw = le.AppendUint16(raw, 2)
	raw = le.AppendUint16(raw, 16)
	samples := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	if id == "data" {
		raw = append(raw, "data"...)
		raw = le.AppendUint32(raw, size)
		raw = append(raw, samples...)
	} else {
		raw = append(raw, id...)
		raw = le.AppendUint32(raw, size)
		raw = append(raw, "data"...)
		raw = le.AppendUint32(raw, uint32(len(samples))) //nolint:gosec // eight
		raw = append(raw, samples...)
	}
	path := filepath.Join(t.TempDir(), "sized.wav")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A chunk that declares more than the file holds is read as far as the file
// goes, whatever the figure: a recorder that was killed leaves its sizes
// unwritten, and some write 0xFFFFFFFF for a stream whose length they did
// not know. The figure is 32 unsigned bits, and it was converted to int
// before it was compared: on a 32-bit build (the armv7 Raspberry Pi) half
// its range came out negative and passed the "more than the file holds"
// test, so the data chunk was sliced to a negative length, which panics,
// and a chunk ahead of the data moved the read position backwards: for
// 0xFFFFFFF8, which is -8, back onto the same chunk for ever. One short of
// 2^31 is positive there and overflowed in the addition instead.
//
// This passes on a 64-bit build with or without the fix: an int holds the
// whole range there. It is here to hold both to one answer.
func TestAChunkSizePastTheEndOfTheFileIsReadToTheEnd(t *testing.T) {
	for _, size := range []uint32{17, 0x7FFFFFFF, 0x80000000, 0xFFFFFFF8, 0xFFFFFFFF} {
		got, err := ReadWAV(wavWithChunkSize(t, "data", size))
		if err != nil || !slices.Equal(got, []int16{1, 2, 3, 4}) {
			t.Errorf("a data chunk declaring %#x octets and holding 8 read as %v, %v; want its four samples",
				size, got, err)
		}
		// Ahead of the data, such a chunk claims the rest of the file (the
		// 16 octets of the data chunk), and the data inside it is not found.
		got, err = ReadWAV(wavWithChunkSize(t, "LIST", size))
		if err == nil || !strings.Contains(err.Error(), "no data chunk") {
			t.Errorf("a chunk ahead of the data declaring %#x octets read as %v, %v; want no data chunk found",
				size, got, err)
		}
	}
}

// The decision on its own, at its edges. Like the test above it cannot tell
// a 64-bit build of the old arithmetic from the new: what it holds is that
// a chunk never extends past what is left and is never cut short of it.
func TestChunkExtentNeverExceedsWhatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		declared uint32
		left     int
		want     int
	}{
		{0, 0, 0},
		{0, 8, 0},
		{8, 8, 8},
		{7, 8, 7},
		{9, 8, 8},
		{0x7FFFFFFF, 8, 8},
		{0x80000000, 8, 8},
		{0xFFFFFFF8, 8, 8},
		{0xFFFFFFFF, 0, 0},
	} {
		if got := chunkExtent(tc.declared, tc.left); got != tc.want {
			t.Errorf("a chunk declaring %#x octets with %d left extends %d, want %d",
				tc.declared, tc.left, got, tc.want)
		}
	}
}
