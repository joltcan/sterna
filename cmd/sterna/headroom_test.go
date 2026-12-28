package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/bench"
)

// run's startup warning is given for a waveform this machine failed to
// decode when it was measured, not only for one it decoded too slowly. It
// read the real-time factor alone, and a decode that fails is a fast one:
// the station that could not receive its own waveform was the one that
// started without a word. A waveform that passed, and one the record does
// not hold, are passed over.
func TestRunWarnsOfAWaveformThisMachineCouldNotDecode(t *testing.T) {
	record := bench.Summarise([]bench.Result{
		{Waveform: "deaf", RealTimeFactor: 154.9, Decoded: false},
		{Waveform: "slow", RealTimeFactor: 1.5, Decoded: true},
		{Waveform: "sound", RealTimeFactor: 40, Decoded: true},
	})
	for _, c := range []struct{ waveform, want string }{
		{"deaf", "failed to decode when this machine was measured"},
		{"slow", "measured below the decode headroom"},
		{"sound", ""},
		{"never measured", ""},
	} {
		var log bytes.Buffer
		warnOfHeadroom(slog.New(slog.NewTextHandler(&log, nil)), record, c.waveform)
		switch got := log.String(); {
		case c.want == "" && got != "":
			t.Errorf("%s: run warned of a waveform it had no cause to: %s", c.waveform, got)
		case c.want != "" && (!strings.Contains(got, "level=WARN") || !strings.Contains(got, c.want)):
			t.Errorf("%s: want a warning that says %q, got %q", c.waveform, c.want, got)
		}
	}
}
