package path

import (
	"math"
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy"
)

// probed is a healthy probe report in which the far station's converter kept
// farDB of headroom hearing us and ours kept nearDB hearing its answer. Zero
// leaves that side unsaid.
func probed(t *testing.T, farDB, nearDB float64) Report {
	t.Helper()
	peak := func(db float64) float64 {
		if db == 0 {
			return 0
		}
		return math.Pow(10, -db/20)
	}
	flat := func(int) float64 { return 0 }
	rep, ok := ProbeReport(synth("BPSK-1/2", 1, 22, flat, flat), testCatalogue, peak(farDB))
	if !ok {
		t.Fatal("a healthy sounding gave no probe report")
	}
	rep.ReturnPeak = peak(nearDB)
	return rep
}

// The fault of 2026-09-03 was a 9.5 dB difference between two numbers that
// each station printed every five seconds and neither could see alone: one
// converter peaked 6.5 dB under full scale, the other 16.0. A probe is the one
// exchange that has both figures in one place, so its report prints both and
// says so when they differ, in words rather than as two numbers to subtract.
func TestAProbeReportShowsBothDirectionsAndNamesADifference(t *testing.T) {
	out := Render(probed(t, 6.5, 16.0), "W1AW", 0)
	for _, want := range []string{
		"measured with 6.5 dB of converter headroom",
		"the answer arrived here with 16.0 dB of converter headroom",
		"LEVELS DIFFER",
		"9.5 dB",
		"W1AW's input",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report does not say %q:\n%s", want, out)
		}
	}
	// The hot side is under the crest guard, so there is something to do, and
	// the report says which two controls can do it. It cannot know which of
	// the two is wrong and must not pretend to.
	for _, want := range []string{"receive gain", "transmit audio", "cannot say which"} {
		if !strings.Contains(out, want) {
			t.Errorf("an overloaded far input is flagged without %q:\n%s", want, out)
		}
	}
	// No component is ever named (maintainer decision 4b).
	for _, word := range []string{"your radio", "the radio", "microphone", "dongle", "sound device"} {
		if strings.Contains(strings.ToLower(out), word) {
			t.Errorf("the direction report names a component (%q):\n%s", word, out)
		}
	}
}

// The same difference the other way round is this station's input, and the
// advice changes ends with it.
func TestTheHotDirectionIsTheOneNamed(t *testing.T) {
	out := Render(probed(t, 16.0, 6.5), "W1AW", 0)
	if !strings.Contains(out, "LEVELS DIFFER") || !strings.Contains(out, "9.5 dB") {
		t.Fatalf("a 9.5 dB difference is not flagged:\n%s", out)
	}
	if !strings.Contains(out, "this station's input") {
		t.Errorf("the hot input is here and the report does not say so:\n%s", out)
	}
	if strings.Contains(out, "W1AW's input ran") {
		t.Errorf("the report blames the far input for a level that is hot here:\n%s", out)
	}
	if !strings.Contains(out, "under the waveform's") {
		t.Errorf("this station's own short headroom is not called out:\n%s", out)
	}
}

// Levels set alike are not a finding, and neither is a difference between two
// inputs that both have room: the flag is for the shape of the fault, and a
// report that cries on every probe is one nobody reads.
func TestMatchedLevelsAreNotFlagged(t *testing.T) {
	for _, c := range []struct{ far, near float64 }{
		{16.0, 16.5},
		{20.0, 20.0 + LevelGapDB - 0.5},
		{20.0 + LevelGapDB - 0.5, 20.0},
	} {
		out := Render(probed(t, c.far, c.near), "W1AW", 0)
		if strings.Contains(out, "LEVELS DIFFER") {
			t.Errorf("%.1f against %.1f dB of headroom is flagged:\n%s", c.far, c.near, out)
		}
		if !strings.Contains(out, "the answer arrived here with") {
			t.Errorf("both directions are known and only one is printed:\n%s", out)
		}
	}
}

// A difference with room at both ends is said, and is not called a fault:
// nothing is overloaded, the two ends are only set differently.
func TestADifferenceWithRoomAtBothEndsIsNotCalledAFault(t *testing.T) {
	out := Render(probed(t, 18.0, 30.0), "W1AW", 0)
	if !strings.Contains(out, "LEVELS DIFFER") || !strings.Contains(out, "12.0 dB") {
		t.Fatalf("a 12 dB difference is not flagged:\n%s", out)
	}
	if !strings.Contains(out, "not a fault by itself") {
		t.Errorf("a difference with headroom to spare at both ends reads as a fault:\n%s", out)
	}
	if strings.Contains(out, "turn") {
		t.Errorf("the report tells the operator to turn something when nothing is overloaded:\n%s", out)
	}
}

// A level nobody reported must not read as a good one, or as a difference.
// An old responder's answer carries no headroom, and a caller whose own
// transceiver takes no measurements has none to set beside it.
func TestAnUnreportedDirectionIsNeverCompared(t *testing.T) {
	for _, c := range []struct{ far, near float64 }{{6.5, 0}, {0, 6.5}, {0, 0}} {
		out := Render(probed(t, c.far, c.near), "W1AW", 0)
		if strings.Contains(out, "LEVELS DIFFER") {
			t.Errorf("far %.1f, near %.1f: a difference is claimed from one figure:\n%s", c.far, c.near, out)
		}
		if c.near == 0 && strings.Contains(out, "the answer arrived here") {
			t.Errorf("a return level nobody measured is printed:\n%s", out)
		}
		if c.far == 0 && strings.Contains(out, "measured with") {
			t.Errorf("a far level nobody reported is printed:\n%s", out)
		}
	}
}

// With no station label the sentence still reads, and still names no one.
func TestTheDirectionReportReadsWithoutAStationLabel(t *testing.T) {
	out := Render(probed(t, 6.5, 16.0), "", 0)
	if !strings.Contains(out, "the far station's input") {
		t.Errorf("without a label the hot input is not named as the far station's:\n%s", out)
	}
}

// The passive report is about one receiver and has no second direction.
func TestAPassiveReportHasNoReturnDirection(t *testing.T) {
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding {
		flat := func(int) float64 { return 0 }
		return synth("QPSK-1/2", 2, 18, flat, flat)
	})
	a.NoteInputPeak(math.Pow(10, -6.5/20))
	out := Render(a.Report(testCatalogue), "", 0)
	if strings.Contains(out, "arrived here") || strings.Contains(out, "LEVELS DIFFER") {
		t.Errorf("a passive report claims a second direction:\n%s", out)
	}
}

// The level lines by themselves are the ones the report prints, and they need
// nothing of a report but the two peaks: a probe answer that arrived without
// its level curve has those and no shape, and `sterna run -probe` prints
// these lines for it.
func TestTheLevelLinesStandWithoutAShape(t *testing.T) {
	whole := probed(t, 6.5, 16.0)
	bare := Report{InputPeak: whole.InputPeak, ReturnPeak: whole.ReturnPeak}
	lines := LevelsText(bare, "W1AW")
	for _, want := range []string{
		"measured with 6.5 dB of converter headroom",
		"the answer arrived here with 16.0 dB of converter headroom",
		"LEVELS DIFFER by 9.5 dB",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("the level lines do not say %q:\n%s", want, lines)
		}
	}
	if !strings.Contains(Render(whole, "W1AW", 0), lines) {
		t.Errorf("the shaped report does not print the same lines:\n%s\n%s", Render(whole, "W1AW", 0), lines)
	}
	if got := LevelsText(Report{}, "W1AW"); got != "" {
		t.Errorf("a report with no level figures printed %q", got)
	}
}
