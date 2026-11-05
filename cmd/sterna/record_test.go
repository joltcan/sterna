package main

import (
	"bytes"
	"context"
	"log/slog"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
)

// A -record file is written when the radio closes, so a command that dropped
// Close's error lost a recording that could not be written without saying
// so: the operator found out, if at all, when the evidence was not there.
func TestARecordingThatCannotBeWrittenIsReported(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "hiss.wav")
	rng := rand.New(rand.NewSource(1))
	hiss := make([]int16, audio.SampleRate/4)
	for i := range hiss {
		hiss[i] = int16(rng.NormFloat64() * 300)
	}
	if err := audio.WriteWAV(in, hiss); err != nil {
		t.Fatal(err)
	}

	rf := defaultRadioFlags(t)
	rf.backend, rf.capture, rf.receiveOnly = "wav", in, true
	rf.record = filepath.Join(dir, "no-such-directory", "rec.wav")
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	r, err := rf.open(logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range r.Frames() { // closed once the file has been read to its end
	}
	closeRadio(r, logger)
	if !strings.Contains(logged.String(), "closing the radio failed") ||
		!strings.Contains(logged.String(), "rec.wav") {
		t.Fatalf("an unwritable recording was not reported; the log reads:\n%s", logged.String())
	}
}
