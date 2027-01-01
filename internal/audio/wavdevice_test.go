package audio

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The wav backend is how a recording is put through the same receive path
// the radio uses, and how a transmission is kept for looking at: the offline
// half of "record with -record and decode offline". Its Capture and Play
// were not run by any test in the packages that use it (refuter of the audit
// of 2026-12-27, "missed" item 5).
func TestTheWAVBackendReplaysAFileInChunksAndEnds(t *testing.T) {
	in := filepath.Join(t.TempDir(), "in.wav")
	want := make([]int16, 250)
	for i := range want {
		want[i] = int16(i*100 - 12000)
	}
	if err := WriteWAV(in, want); err != nil {
		t.Fatal(err)
	}
	dev, err := Open(Config{Backend: "wav", Capture: in, ChunkSamples: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	stream, err := dev.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []int16
	var sizes []int
	for {
		var c []int16
		var ok bool
		select {
		case c, ok = <-stream:
		case <-time.After(20 * time.Second):
			t.Fatal("the replay neither delivered nor ended")
		}
		if !ok {
			break
		}
		sizes = append(sizes, len(c))
		got = append(got, c...)
	}
	// The stream closing is the end of the file, which `sterna run -audio
	// wav` exits 0 on.
	if !slices.Equal(sizes, []int{100, 100, 50}) {
		t.Errorf("chunks of %v samples; want 100, 100 and the 50 that were left", sizes)
	}
	if !slices.Equal(got, want) {
		t.Error("the samples replayed are not the samples in the file")
	}
}

// A replay nobody is reading stops when it is told to, and its stream
// closes: a receiver that has been stopped is not left holding a goroutine
// that waits to hand over the next chunk for ever.
func TestAWAVReplayStopsWhenToldTo(t *testing.T) {
	in := filepath.Join(t.TempDir(), "in.wav")
	// More chunks than the stream's buffer holds, so the replay is waiting
	// on its reader when it is stopped.
	if err := WriteWAV(in, make([]int16, 100*50)); err != nil {
		t.Fatal(err)
	}
	dev, err := Open(Config{Backend: "wav", Capture: in, ChunkSamples: 100})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := dev.Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	taken := 0
	for open := true; open; {
		select {
		case _, open = <-stream:
			taken++
		case <-time.After(20 * time.Second):
			t.Fatal("the replay did not end after it was stopped")
		}
	}
	if taken > 50 {
		t.Errorf("a stopped replay still delivered all %d chunks", taken-1)
	}
}

// What is played is written as a WAV file this package reads back sample for
// sample, a later Play replaces it, and a backend given no playback file
// plays to nowhere without complaint: a receive-only replay has nothing to
// write.
func TestTheWAVBackendWritesWhatIsPlayed(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out.wav")
	dev, err := Open(Config{Backend: "wav", Playback: out})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	for _, want := range [][]int16{{1, -2, 32767, -32768, 0}, {7, 8, 9}} {
		if err := dev.Play(want); err != nil {
			t.Fatal(err)
		}
		got, err := ReadWAV(out)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("played %v, and the file reads back as %v, %v", want, got, err)
		}
	}

	in := filepath.Join(dir, "in.wav")
	if err := WriteWAV(in, []int16{1}); err != nil {
		t.Fatal(err)
	}
	rx, err := Open(Config{Backend: "wav", Capture: in})
	if err != nil {
		t.Fatal(err)
	}
	if err := rx.Play([]int16{1, 2, 3}); err != nil {
		t.Errorf("playing with no playback file: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("playing with no playback file wrote something: %v", entries)
	}

	// A transmission that could not be written is an error and not a
	// transmission: an offline run that reads the file afterwards would
	// otherwise find an older one, or none, with nothing to say why.
	lost, err := Open(Config{Backend: "wav", Playback: filepath.Join(dir, "no-such-directory", "out.wav")})
	if err != nil {
		t.Fatal(err)
	}
	if err := lost.Play([]int16{1, 2, 3}); err == nil {
		t.Error("playing to a file that cannot be written reported success")
	}

	if _, err := Open(Config{Backend: "wav"}); err == nil {
		t.Error("a wav backend with neither file was opened")
	}
	missing, err := Open(Config{Backend: "wav", Capture: filepath.Join(dir, "no-such.wav")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := missing.Capture(context.Background()); err == nil {
		t.Error("a capture file that does not exist started a capture")
	}
}

// wavChunk is one chunk of a crafted file; wavFile writes a RIFF/WAVE file
// of them, each with the size it claims and the body it really has.
type wavChunk struct {
	id   string
	size uint32 // what the header claims
	body []byte
}

func fmtChunk(tag, channels uint16, rate uint32, bits uint16) wavChunk {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint16(b[0:], tag)
	binary.LittleEndian.PutUint16(b[2:], channels)
	binary.LittleEndian.PutUint32(b[4:], rate)
	binary.LittleEndian.PutUint32(b[8:], rate*uint32(channels)*uint32(bits)/8)
	binary.LittleEndian.PutUint16(b[12:], channels*bits/8)
	binary.LittleEndian.PutUint16(b[14:], bits)
	return wavChunk{"fmt ", 16, b}
}

func wavFile(t *testing.T, chunks ...wavChunk) string {
	t.Helper()
	body := []byte("WAVE")
	for _, c := range chunks {
		body = append(body, c.id...)
		body = binary.LittleEndian.AppendUint32(body, c.size)
		body = append(body, c.body...)
	}
	raw := append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...)
	raw = append(raw, body...)
	path := filepath.Join(t.TempDir(), "crafted.wav")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// ReadWAV is strict because a recording is evidence: a file it misreads
// gives a wrong verdict about a link, with nothing to say the file was the
// problem. Only the sample rate was tested (audit 2026-12-27,
// radio-audio-18). A stereo file read as mono is every other sample from the
// other channel, at half speed; an 8-bit one is bytes paired into samples.
//
// Files written by other programs carry chunks this one does not write, and
// those are stepped over, padding byte included.
func TestReadWAVRefusesWhatItCannotReadAndStepsOverWhatItNeedNot(t *testing.T) {
	samples := []int16{100, -200, 300, -400}
	pcm := samplesToBytes(samples)
	data := wavChunk{"data", uint32(len(pcm)), pcm}
	mono := fmtChunk(1, 1, SampleRate, 16)
	// Padding so that even a refused file is past the 44 bytes of the
	// smallest header, and is refused for the reason under test.
	pad := wavChunk{"junk", 32, make([]byte, 32)}
	shortFmt := binary.LittleEndian.AppendUint32([]byte{1, 0, 1, 0}, SampleRate)

	for _, tc := range []struct {
		name   string
		chunks []wavChunk
		refuse string // part of the error; "" means the samples are read
		want   []int16
	}{
		{name: "what WriteWAV writes", chunks: []wavChunk{mono, data}, want: samples},
		{name: "stereo", chunks: []wavChunk{pad, fmtChunk(1, 2, SampleRate, 16), data}, refuse: "mono 16-bit (got 2 channels, 16 bits)"},
		{name: "8-bit", chunks: []wavChunk{pad, fmtChunk(1, 1, SampleRate, 8), data}, refuse: "mono 16-bit (got 1 channels, 8 bits)"},
		{name: "24-bit", chunks: []wavChunk{pad, fmtChunk(1, 1, SampleRate, 24), data}, refuse: "mono 16-bit"},
		{name: "no data chunk", chunks: []wavChunk{pad, mono}, refuse: "no data chunk"},
		// The format is not known when the data is reached, so the data
		// cannot be trusted to be in it.
		{name: "data before fmt", chunks: []wavChunk{pad, data, mono}, refuse: "mono 16-bit (got 0 channels, 0 bits)"},
		{name: "a LIST chunk first", chunks: []wavChunk{{"LIST", 10, []byte("INFOabcdef")}, mono, data}, want: samples},
		// An odd-sized chunk is followed by one byte of padding that its
		// size does not count.
		{name: "an odd-sized chunk first", chunks: []wavChunk{{"LIST", 9, []byte("INFOabcde\x00")}, pad, mono, data}, want: samples},
		{name: "a chunk after the data", chunks: []wavChunk{mono, data, pad}, want: samples},
		// A data size that says more than the file holds, as a recording
		// cut short has: what is there is read.
		{name: "data cut short of its size", chunks: []wavChunk{pad, mono, {"data", 4000, pcm}}, want: samples},
		{name: "a data size of 0xFFFFFFFF", chunks: []wavChunk{pad, mono, {"data", 0xFFFFFFFF, pcm}}, want: samples},
		// A fmt chunk of eight bytes says one channel at the right rate and
		// stops before the sample size. Read as if it were whole, the size
		// field would be taken from what follows it, and here that is the
		// upper half of the next chunk's length, which this row makes 16:
		// the file reads as good mono 16-bit unless the chunk's own size is
		// respected. (Zeros after a short chunk are refused either way.)
		{name: "a fmt chunk too short to hold a format",
			chunks: []wavChunk{pad, {"fmt ", 8, shortFmt}, {"data", 0x00100000 | uint32(len(pcm)), pcm}},
			refuse: "mono 16-bit (got 0 channels, 0 bits)"},
	} {
		got, err := ReadWAV(wavFile(t, tc.chunks...))
		if tc.refuse != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refuse) {
				t.Errorf("%s: read %d samples, err %v; want it refused with %q", tc.name, len(got), err, tc.refuse)
			}
			continue
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: read %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}

	// And what is not a WAV file at all. The one that is not RIFF is a good
	// file in every other byte, so it is the first four that refuse it: with
	// zeros after them it was refused for not saying WAVE, and the RIFF
	// comparison could be deleted.
	rifx, err := os.ReadFile(wavFile(t, pad, mono, data))
	if err != nil {
		t.Fatal(err)
	}
	copy(rifx, "RIFX")
	dir := t.TempDir()
	for name, raw := range map[string][]byte{
		"empty":         nil,
		"short":         []byte("RIFF\x04\x00\x00\x00WAVE"),
		"not RIFF":      rifx,
		"RIFF, not WAV": append([]byte("RIFF\x38\x00\x00\x00AVI "), make([]byte, 60)...),
	} {
		path := filepath.Join(dir, "not.wav")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadWAV(path); err == nil || !strings.Contains(err.Error(), "not a RIFF/WAVE file") {
			t.Errorf("%s: read %d samples, err %v; want it refused as not a WAV file", name, len(got), err)
		}
	}
	if _, err := ReadWAV(filepath.Join(dir, "no-such.wav")); err == nil {
		t.Error("a file that does not exist was read")
	}
}
