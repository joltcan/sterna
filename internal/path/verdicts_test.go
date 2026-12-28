package path

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
)

// Nothing this package reports may be derived from unvalidated noise, and
// Add is the only place that holds it: the radio hands every sounding its
// receiver produces to the accumulator unfiltered. The acceptance tests drop
// StageAcquired soundings themselves before calling Add, so with the gate
// taken out this package's tests passed, and eight detections of noise
// shaped like a fault would have put GROUP DELAY and a profile suggestion in
// front of the operator and the host.
func TestUnvalidatedSoundingsNeverEnterTheReport(t *testing.T) {
	// The on-air fault's shape, on a sounding nothing has validated: a
	// level curve and a detection, no CRC behind any of it.
	noise := func() phy.Sounding {
		s := synth("QPSK-1/2", 2, 18, badBottom(16), func(i int) float64 {
			if i < 14 {
				return 9
			}
			return 0
		})
		s.Stage = phy.StageAcquired
		return s
	}
	// What the same shape is called once a header has passed its CRC, so
	// the cases below are refused for their stage and nothing else.
	validated := noise()
	validated.Stage = phy.StageHeader
	a := NewAccumulator()
	fill(a, minWindow, func() phy.Sounding { return validated })
	if rep := a.Report(testCatalogue); rep.Verdict != VerdictGroupDelay {
		t.Fatalf("the shape, validated, is called %s; the test needs one that draws a verdict", rep.Verdict.Token())
	}

	a = NewAccumulator()
	fill(a, 4*minWindow, noise)
	if a.Frames() != 0 {
		t.Fatalf("%d unvalidated soundings were counted as measurements", a.Frames())
	}
	rep := a.Report(testCatalogue)
	if rep.Verdict != VerdictNone || rep.Suggest != nil || rep.NoFit || len(rep.Carriers) != 0 || rep.Window != 0 {
		t.Fatalf("a window of unvalidated soundings produced verdict %s, suggestion %v, %d carriers, window %d",
			rep.Verdict.Token(), rep.Suggest, len(rep.Carriers), rep.Window)
	}
	if out := Render(rep, "", 0); !strings.Contains(out, "no validated soundings yet") || strings.Contains(out, "verdict") {
		t.Errorf("the operator is shown, for noise alone:\n%s", out)
	}
	// The probe regime gives a verdict from one sounding, so there a single
	// one is the whole window.
	if rep, ok := ProbeReport(noise(), testCatalogue, 0); ok {
		t.Fatalf("a probe report was made from one unvalidated sounding: %s", rep.Verdict.Token())
	}

	// And among validated ones they change nothing: a clean window stays
	// clean, whatever arrives between its frames.
	a = NewAccumulator()
	for i := 0; i < minWindow; i++ {
		a.Add(synth("QPSK-1/2", 2, 18, flat(0), flat(0)))
		a.Add(noise())
		a.Add(noise())
	}
	rep = a.Report(testCatalogue)
	if a.Frames() != minWindow || rep.Window != minWindow {
		t.Fatalf("%d frames counted and %d in the window; %d validated soundings were added", a.Frames(), rep.Window, minWindow)
	}
	if rep.Verdict != VerdictNone || rep.Suggest != nil {
		t.Fatalf("unvalidated soundings between clean frames moved the report to %s, suggestion %v",
			rep.Verdict.Token(), rep.Suggest)
	}
}

// A sounding whose arrays do not match the carrier range it states cannot be
// indexed by carrier, and is not: it is dropped whole, without a panic in the
// receive path, and without disturbing what is already in the window. A
// mismatch is not a profile change, which is the one thing that restarts it.
func TestASoundingWhoseArraysDoNotMatchItsCarriersIsDropped(t *testing.T) {
	good := func() phy.Sounding { return synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)) }
	n := len(good().MERdB)
	for _, c := range []struct {
		name string
		bend func(s *phy.Sounding)
	}{
		{"MER short by one", func(s *phy.Sounding) { s.MERdB = s.MERdB[:n-1] }},
		{"MER long by one", func(s *phy.Sounding) { s.MERdB = append(s.MERdB, 0) }},
		{"no MER at all", func(s *phy.Sounding) { s.MERdB = nil }},
		{"level short by one", func(s *phy.Sounding) { s.LevelDB = s.LevelDB[:n-1] }},
		{"level long by one", func(s *phy.Sounding) { s.LevelDB = append(s.LevelDB, 0) }},
		{"pilots short by one", func(s *phy.Sounding) { s.Pilot = s.Pilot[:n-1] }},
		{"pilots long by one", func(s *phy.Sounding) { s.Pilot = append(s.Pilot, false) }},
		{"a range one carrier wider than its arrays", func(s *phy.Sounding) { s.CarHi++ }},
		{"a range that ends before it starts", func(s *phy.Sounding) { s.CarLo, s.CarHi = s.CarHi, s.CarLo }},
		{"an empty range and empty arrays", func(s *phy.Sounding) {
			s.CarHi = s.CarLo - 1
			s.MERdB, s.LevelDB, s.Pilot = nil, nil, nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := good()
			c.bend(&bad)

			// Alone: nothing to report.
			a := NewAccumulator()
			fill(a, minWindow, func() phy.Sounding { return bad })
			if a.Frames() != 0 {
				t.Fatalf("%d malformed soundings were counted as measurements", a.Frames())
			}
			if rep := a.Report(testCatalogue); len(rep.Carriers) != 0 || rep.Verdict != VerdictNone {
				t.Fatalf("malformed soundings alone produced %d carriers and verdict %s", len(rep.Carriers), rep.Verdict.Token())
			}
			if _, ok := ProbeReport(bad, testCatalogue, 0); ok {
				t.Fatal("a probe report was made from a malformed sounding")
			}

			// After a full window: the window is as it was.
			a = NewAccumulator()
			fill(a, minWindow, good)
			want := a.Report(testCatalogue)
			a.Add(bad)
			got := a.Report(testCatalogue)
			if a.Frames() != minWindow || got.Window != want.Window || got.Verdict != want.Verdict ||
				got.CarLo != want.CarLo || got.CarHi != want.CarHi || len(got.Carriers) != len(want.Carriers) {
				t.Fatalf("a malformed sounding changed the window: %d frames, window %d, verdict %s over %d..%d; "+
					"it was %d frames, window %d, verdict %s over %d..%d", a.Frames(), got.Window, got.Verdict.Token(),
					got.CarLo, got.CarHi, minWindow, want.Window, want.Verdict.Token(), want.CarLo, want.CarHi)
			}
		})
	}
}

// weak is a band-flat sounding sitting far below its mode's clean floor, on
// a path whose own SNR says why.
func weak(mode string, bits int, mer, snr float64) func() phy.Sounding {
	return func() phy.Sounding {
		s := synth(mode, bits, mer, flat(0), flat(0))
		s.SNRdB = snr
		return s
	}
}

// WEAK is the verdict for the commonest thing wrong with a path: nothing is
// wrong with it, the signal is just small. Every carrier is equally far below
// what the mode does on a clean wire, and the reference-pair SNR is low, so
// there is no band to avoid and no profile to change to. No test here
// produced it. Reported as "none" it reads "every carrier cleared the
// threshold" to an operator whose link is failing.
//
// Two limits separate it from "none", and both are written here as the
// figures they are and not as the constants that hold them, so that a changed
// constant fails a row: an SNR of 12 dB or less (weakMaxSNRdB), and a median
// 6 dB or more below the mode's clean floor (depressedBelowFloorDB; QPSK-1/2
// clips at 26 dB, so 20 dB is the edge). An operator told WEAK at 15 dB is
// sent to raise power on a path that has it to spare; one told "none" 7 dB
// below the floor is told nothing is wrong.
func TestAFlatWeakSignalIsCalledWeak(t *testing.T) {
	for _, c := range []struct {
		name     string
		mode     string
		bits     int
		mer, snr float64
		snrValid bool
		want     Verdict
	}{
		{"BPSK far below its floor on a 6 dB path", "BPSK-1/2", 1, 8, 6, true, VerdictWeak},
		{"QPSK far below its floor on a 9 dB path", "QPSK-1/2", 2, 10, 9, true, VerdictWeak},
		{"QAM16 far below its floor on a 10 dB path", "QAM16-1/2", 4, 11, 10, true, VerdictWeak},
		{"at the SNR limit", "QPSK-1/2", 2, 12, 12, true, VerdictWeak},
		// The same depression where the path has signal to spare is not
		// weakness, and at QPSK it is not reported as distortion either.
		{"just over the SNR limit", "QPSK-1/2", 2, 12, 12.5, true, VerdictNone},
		{"a strong path", "QPSK-1/2", 2, 14, 18, true, VerdictNone},
		// A frame near its mode's floor is not depressed, however low the
		// SNR figure beside it. The edge is 6 dB below the floor, and it is
		// inside: at it WEAK, half a decibel short of it nothing.
		{"at the depression limit", "QPSK-1/2", 2, 20, 9, true, VerdictWeak},
		{"just short of the depression limit", "QPSK-1/2", 2, 20.5, 9, true, VerdictNone},
		{"near the clean floor", "QPSK-1/2", 2, 21, 9, true, VerdictNone},
		// No SNR, no absolute question answered: the verdict rests on it.
		{"no valid SNR", "QPSK-1/2", 2, 10, 9, false, VerdictNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := NewAccumulator()
			fill(a, minWindow, func() phy.Sounding {
				s := weak(c.mode, c.bits, c.mer, c.snr)()
				s.SNRValid = c.snrValid
				return s
			})
			rep := a.Report(testCatalogue)
			if rep.Window != minWindow {
				t.Fatalf("%d of %d soundings passed the gates; the case is about the verdict", rep.Window, minWindow)
			}
			if rep.Verdict != c.want {
				t.Fatalf("verdict %s; want %s", rep.Verdict.Token(), c.want.Token())
			}
			// Flat across the band either way: no band is named, and no
			// profile avoids a fault that is everywhere.
			if rep.BandLoHz != 0 || rep.BandHiHz != 0 || rep.Suggest != nil || rep.NoFit {
				t.Fatalf("a band-flat signal named %.0f-%.0f Hz, suggestion %v, no-fit %v",
					rep.BandLoHz, rep.BandHiHz, rep.Suggest, rep.NoFit)
			}
		})
	}
}

// The token is what a host program switches on (docs/TNC.md, PATH VERDICT:
// "one of GROUPDELAY, ROLLOFF, DISTORTION, WEAK"), and the text is what an operator
// acts on. Three of the five tokens and three of the five texts were printed
// by no test, so two could have been swapped: an operator told ROLL-OFF for
// an overdriven transmitter turns the wrong knob at the wrong station.
func TestEveryVerdictHasItsTokenAndItsText(t *testing.T) {
	for _, c := range []struct {
		v     Verdict
		token string
		// says must all appear in the verdict's text, never in another's.
		says []string
		// band: the text names the band the report carries.
		band bool
	}{
		{VerdictNone, "NONE", []string{"verdict: none", "every carrier cleared the threshold"}, false},
		{VerdictRollOff, "ROLLOFF", []string{"verdict: ROLL-OFF between 375 and 984 Hz", "level and quality fall together",
			"Turning gain up will not"}, true},
		{VerdictGroupDelay, "GROUPDELAY", []string{"verdict: GROUP DELAY between 375 and 984 Hz", "past the cyclic prefix",
			"Turning gain down will not help; neither will turning it up"}, true},
		{VerdictDistortion, "DISTORTION", []string{"verdict: DISTORTION, flat across the band", "overdriving",
			"reduce transmit drive at the far end"}, false},
		{VerdictWeak, "WEAK", []string{"verdict: WEAK signal, flat across the band", "Nothing is wrong with the audio path",
			"a profile change will not"}, false},
	} {
		if got := c.v.Token(); got != c.token {
			t.Errorf("verdict %d has the token %q; hosts are told %q", c.v, got, c.token)
		}
		rep := Report{
			ProfName: "dataport", Frames: minWindow, Window: minWindow, ConfHigh: true,
			Carriers: []Carrier{{Hz: 375}, {Hz: 984}},
			Verdict:  c.v, BandLoHz: 375, BandHiHz: 984,
		}
		out := Render(rep, "", time.Second)
		for _, want := range c.says {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the report does not say %q:\n%s", c.token, want, out)
			}
		}
		if n := strings.Count(out, "verdict"); n != 1 {
			t.Errorf("%s: the report states %d verdicts:\n%s", c.token, n, out)
		}
		if c.band != strings.Contains(out, " Hz.") {
			t.Errorf("%s: a band named in the verdict is %v, want %v:\n%s", c.token, !c.band, c.band, out)
		}

		// With confidence downgraded the reason is printed, and the two
		// verdicts that end on an instruction about the gain take it back:
		// on 2026-09-03 that sentence was printed by an overloaded receiver
		// for which the gain was the whole fix.
		rep.ConfHigh, rep.ConfNote = false, "the block map disagrees"
		low := Render(rep, "", time.Second)
		if c.v == VerdictNone {
			if strings.Contains(low, "LOW CONFIDENCE") {
				t.Errorf("no verdict, and low confidence in it:\n%s", low)
			}
			continue
		}
		if !strings.Contains(low, "LOW CONFIDENCE: the block map disagrees") {
			t.Errorf("%s: the downgrade and its reason are not printed:\n%s", c.token, low)
		}
		if c.band && (strings.Contains(low, "Turning gain") || !strings.Contains(low, "see below before")) {
			t.Errorf("%s at low confidence still tells the operator what the gain will not do:\n%s", c.token, low)
		}
	}
	// A verdict this build does not know is not given another's name.
	if got := Verdict(99).Token(); got != "NONE" {
		t.Errorf("an unknown verdict has the token %q", got)
	}
}

// One frame is one realisation: until the window has filled, the shape is
// shown and the judgement is not, in so many words, so that a report with no
// verdict line is never read as "nothing wrong". A probe is the exception,
// one frame by design (ProbeReport), and is not told it came up short.
func TestRenderWithholdsTheVerdictBelowTheWindow(t *testing.T) {
	faulty := func() phy.Sounding { return synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)) }
	a := NewAccumulator()
	fill(a, minWindow-1, faulty)
	out := Render(a.Report(testCatalogue), "", time.Second)
	if !strings.Contains(out, "verdict withheld: 7 soundings combined, 8 needed") {
		t.Errorf("a short window is not reported as one:\n%s", out)
	}
	if strings.Contains(out, "verdict: ") || strings.Contains(out, "suggest") {
		t.Errorf("a short window drew a verdict or a suggestion:\n%s", out)
	}
	if !strings.Contains(out, "heard    clean") || !strings.Contains(out, "unusable") {
		t.Errorf("the shape of a short window is not shown:\n%s", out)
	}

	a.Add(faulty())
	if out := Render(a.Report(testCatalogue), "", time.Second); strings.Contains(out, "withheld") ||
		!strings.Contains(out, "verdict: GROUP DELAY") {
		t.Errorf("a full window is still withheld, or has no verdict:\n%s", out)
	}

	rep, ok := ProbeReport(faulty(), testCatalogue, 0)
	if !ok {
		t.Fatal("no probe report from a validated sounding")
	}
	if out := Render(rep, "", time.Second); strings.Contains(out, "withheld") || !strings.Contains(out, "verdict: GROUP DELAY") {
		t.Errorf("a probe's one sounding is reported as a short window:\n%s", out)
	}
}

// And where carriers failed but no profile in the catalogue avoids them, the
// report says so and names the usable run; it does not stay silent, which
// reads as "no change needed", and it does not make a profile up.
func TestNoFitIsSaidInWords(t *testing.T) {
	// The middle of the band gone: neither narrower profile avoids it.
	a := NewAccumulator()
	fill(a, minWindow, func() phy.Sounding {
		return synth("QPSK-1/2", 2, 18, func(i int) float64 {
			if i >= 20 && i < 40 {
				return -16
			}
			return 0
		}, flat(0))
	})
	rep := a.Report(testCatalogue)
	if !rep.NoFit || rep.Suggest != nil {
		t.Fatalf("no-fit %v, suggestion %v; no catalogue profile avoids a hole in mid-band", rep.NoFit, rep.Suggest)
	}
	out := Render(rep, "", time.Second)
	if !strings.Contains(out, "suggest: nothing") || !strings.Contains(out, "will not invent one") {
		t.Errorf("a path no profile fits is not reported as one:\n%s", out)
	}
	if strings.Contains(out, "-profile") {
		t.Errorf("a profile was named for a path none fits:\n%s", out)
	}
}
