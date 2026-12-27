package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
)

// An answer with no per-carrier shape still prints both converter levels.
//
// runProbe printed the two level lines only inside the shaped report, so a
// responder that had to shed its level curve to fit its frame (an anyradio
// station at a BPSK-1/2 ceiling, from thirteen characters of callsign) cost
// the operator the one comparison a probe exists to make, although both
// figures had been measured. The figures here are the fault of 2026-09-03
// that the comparison was written for: 6.5 dB of headroom at one converter
// and 16.0 at the other.
func TestAProbeAnswerWithoutAShapeStillPrintsBothLevels(t *testing.T) {
	peak := func(db float64) float64 { return math.Pow(10, -db/20) }
	out := arq.ProbeOutcome{
		M:          probe.Measurement{CarLo: 22, CarHi: 57, SNRdB: 21.5, InputPeak: peak(6.5)},
		Attempts:   1,
		Elapsed:    3 * time.Second,
		ReturnPeak: peak(16.0),
	}
	var b bytes.Buffer
	printProbeAnswer(&b, "w1aw", out)
	text := b.String()
	for _, want := range []string{
		"W1AW answered after 3s",
		"measured with 6.5 dB of converter headroom",
		"the answer arrived here with 16.0 dB of converter headroom",
		"LEVELS DIFFER by 9.5 dB",
		"W1AW's input",
		"no per-carrier shape in that answer",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the answer does not say %q:\n%s", want, text)
		}
	}
	// Word for word the lines the shaped report prints, not a second wording.
	levels := path.LevelsText(path.Report{InputPeak: peak(6.5), ReturnPeak: peak(16.0)}, "W1AW")
	if levels == "" || !strings.Contains(text, levels) {
		t.Errorf("the level lines are not the shaped report's own:\n%s\nwant them to contain:\n%s", text, levels)
	}
	// Still no chart and no verdict: nothing was classified.
	for _, not := range []string{"path report", "GROUP DELAY", "ROLL-OFF"} {
		if strings.Contains(text, not) {
			t.Errorf("a shapeless answer printed %q:\n%s", not, text)
		}
	}

	// Levels nobody reported are not printed as anything.
	b.Reset()
	printProbeAnswer(&b, "w1aw", arq.ProbeOutcome{M: probe.Measurement{CarLo: 22, CarHi: 57, SNRdB: 21.5}})
	if strings.Contains(b.String(), "headroom") || strings.Contains(b.String(), "LEVELS") {
		t.Errorf("an answer with no level figures printed some:\n%s", b.String())
	}
}
