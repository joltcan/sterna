package audio

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

// A recording that reaches what a WAV file can describe must stop, say so
// once, and still write the part it has as a well-formed file — while every
// chunk keeps reaching the modem, which a recording is never allowed to cost.
// The real limit is 12 h of audio; the test shrinks it to ten samples.
func TestRecorderStopsAtTheLimitAndKeepsTheModemFed(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.wav")
	sent := make([]int16, 25)
	for i := range sent {
		sent[i] = int16(i + 1)
	}
	if err := WriteWAV(in, sent); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	dev, err := Open(Config{Backend: "wav", Capture: in, ChunkSamples: 6,
		Logger: slog.New(slog.NewTextHandler(&logged, nil))})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "rec.wav")
	rec := NewRecorder(dev, out)
	rec.(*recorder).limit = 10

	chunks, err := rec.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []int16
	for c := range chunks {
		got = append(got, c...)
	}
	if len(got) != len(sent) {
		t.Fatalf("the modem received %d samples through the recorder, want all %d", len(got), len(sent))
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	kept, err := ReadWAV(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 10 {
		t.Fatalf("recording holds %d samples, want the first 10", len(kept))
	}
	for i := range kept {
		if kept[i] != sent[i] {
			t.Fatalf("recorded sample %d = %d, want %d", i, kept[i], sent[i])
		}
	}
	if n := strings.Count(logged.String(), "recording stopped"); n != 1 {
		t.Errorf("warned %d times that the recording stopped, want once:\n%s", n, logged.String())
	}
}

// Under the limit nothing is lost and nothing is said.
func TestRecorderKeepsEverythingUnderTheLimit(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.wav")
	sent := []int16{1, 2, 3, 4, 5, 6, 7}
	if err := WriteWAV(in, sent); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	dev, err := Open(Config{Backend: "wav", Capture: in, ChunkSamples: 3,
		Logger: slog.New(slog.NewTextHandler(&logged, nil))})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "rec.wav")
	rec := NewRecorder(dev, out)
	chunks, err := rec.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range chunks {
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	kept, err := ReadWAV(out)
	if err != nil || len(kept) != len(sent) {
		t.Fatalf("recording: %v, %d samples, want all %d", err, len(kept), len(sent))
	}
	if logged.Len() != 0 {
		t.Errorf("a recording under the limit logged:\n%s", logged.String())
	}
}
