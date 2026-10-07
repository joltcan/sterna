package audio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A recording at another rate must be refused, not read: it decodes as audio
// 9% fast at 44.1 kHz, and nothing downstream can tell. The same file at
// SampleRate reads back sample for sample.
func TestReadWAVRefusesAnotherRate(t *testing.T) {
	dir := t.TempDir()
	want := []int16{0, 1000, -1000, 32767, -32768}
	ok := filepath.Join(dir, "48k.wav")
	if err := WriteWAV(ok, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadWAV(ok)
	if err != nil || len(got) != len(want) {
		t.Fatalf("a %d Hz file: %v, %d samples; want it read whole", SampleRate, err, len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample %d read as %d, written as %d", i, got[i], want[i])
		}
	}

	// The same file with the fmt chunk's rate and byte rate rewritten to
	// 44.1 kHz, as another program would have written it.
	raw, err := os.ReadFile(ok)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(raw[24:28], 44100)
	binary.LittleEndian.PutUint32(raw[28:32], 44100*2)
	other := filepath.Join(dir, "44k1.wav")
	if err := os.WriteFile(other, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWAV(other); err == nil || !strings.Contains(err.Error(), "44100 Hz") {
		t.Errorf("a 44.1 kHz file: err %v; want it refused, naming its rate", err)
	}
}
