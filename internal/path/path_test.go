package path

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
)

// testCatalogue mirrors the real profile table as plain data — this package
// takes the catalogue as an argument precisely so tests can do this. The
// numbers are pinned against the real profiles by the acceptance tests, which
// build their catalogue from ofdm.Profiles() directly.
var testCatalogue = []Profile{
	{Name: "anyradio", CarLo: 22, CarHi: 57, Carriers: 36, DataCells: 30},
	{Name: "dataport", CarLo: 8, CarHi: 57, Carriers: 50, DataCells: 42},
	{Name: "dataport-wide", CarLo: 8, CarHi: 106, Carriers: 99, DataCells: 84},
}

// synth builds one narrow-profile sounding: MERdB[i] = base + rel(i),
// LevelDB[i] = lvl(i), pilots on the narrow profile's own pattern.
func synth(mode string, bits int, base float64, rel, lvl func(i int) float64) phy.Sounding {
	const lo, hi = 8, 57
	n := hi - lo + 1
	s := phy.Sounding{
		Stage: phy.StageHeader, At: time.Now(),
		ProfName: "dataport", CarLo: lo, CarHi: hi,
		ModeName: mode, ModeBits: bits,
		SNRdB: 20, SNRValid: true,
		Pilot:   make([]bool, n),
		MERdB:   make([]float64, n),
		LevelDB: make([]float64, n),
	}
	for i := 0; i < n; i++ {
		s.Pilot[i] = i%7 == 0 || i == n-1
		s.MERdB[i] = base + rel(i)
		s.LevelDB[i] = lvl(i)
	}
	return s
}

func flat(float64) func(int) float64 { return func(int) float64 { return 0 } }

// badBottom collapses the carriers below bin 22 — the region the anyradio
// profile exists to avoid — by depth dB.
func badBottom(depth float64) func(int) float64 {
	return func(i int) float64 {
		if i < 14 { // bins 8..21
			return -depth
		}
		return 0
	}
}

func fill(a *Accumulator, n int, s func() phy.Sounding) {
	for i := 0; i < n; i++ {
		a.Add(s())
	}
}

// The 2026-08-08 property, and the single most load-bearing branch in the
// classifier: GROUP DELAY must be reachable when the level looks excellent.
// On the air the bottom carriers arrived 10 dB HOTTER than mid-band with MER
// of -1.9 and -3.9 dB; a discriminator written as "both curves fall together"
// never fires on that path, and a level meter actively points the wrong way.
func TestGroupDelayIsReachableWhenLevelLooksExcellent(t *testing.T) {
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding {
		return synth("QPSK-1/2", 2, 18, badBottom(16), func(i int) float64 {
			if i < 14 {
				return 9 // loud AND unusable at once
			}
			return 0
		})
	})
	rep := a.Report(testCatalogue)

	if rep.Verdict == VerdictRollOff {
		t.Fatal("hot-and-unusable classified as ROLL-OFF: the discriminator is reading level where it must read the break")
	}
	if rep.Verdict != VerdictGroupDelay {
		t.Fatalf("verdict = %s, want GROUPDELAY", rep.Verdict.Token())
	}
	if rep.BandLoHz < 300 || rep.BandLoHz > 500 {
		t.Errorf("verdict names %0.f Hz as the low edge; the fault starts at 375", rep.BandLoHz)
	}
	if rep.Suggest == nil {
		t.Fatal("no suggestion: the whole anyradio range cleared the threshold and must be recommended")
	}
	if rep.Suggest.Prof.Name != "anyradio" {
		t.Fatalf("suggested %q, want anyradio", rep.Suggest.Prof.Name)
	}
	if rep.Suggest.CellsKept != 30 || rep.Suggest.CellsNow != 42 {
		t.Errorf("cell figures %d/%d, want 30/42", rep.Suggest.CellsKept, rep.Suggest.CellsNow)
	}
	// The offsetting gain travels with the loss: 10*log10(50/36) = 1.4 dB.
	if g := rep.Suggest.PerCarrierGainDB; math.Abs(g-1.43) > 0.1 {
		t.Errorf("per-carrier gain %.2f dB, want ~1.43", g)
	}
}

func TestRollOffWhenLevelFallsWithQuality(t *testing.T) {
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding {
		return synth("QPSK-1/2", 2, 18, badBottom(16), func(i int) float64 {
			if i < 14 {
				return -8
			}
			return 0
		})
	})
	if rep := a.Report(testCatalogue); rep.Verdict != VerdictRollOff {
		t.Fatalf("verdict = %s, want ROLLOFF when level falls where quality breaks", rep.Verdict.Token())
	}
}

// The pilots are a decision-free control. A data shape the pilots do not
// corroborate — here a sloped pilot shape against a flat data shape — means
// the data cells' decisions were largely wrong, and the sounding must be
// excluded from the combined shape rather than believed.
func TestPilotGateRejectsShapedVersusFlatDisagreement(t *testing.T) {
	a := NewAccumulator()
	s := synth("QPSK-1/2", 2, 18, flat(0), flat(0))
	n := len(s.MERdB)
	for i := 0; i < n; i++ {
		if s.Pilot[i] {
			// A pilot shape sweeping -8..+8 across the band that the flat
			// data shape does not follow.
			s.MERdB[i] += -8 + 16*float64(i)/float64(n-1)
		}
	}
	a.Add(s)
	rep := a.Report(testCatalogue)
	if rep.Excluded != 1 || rep.Window != 0 {
		t.Fatalf("window=%d excluded=%d; a shaped-vs-flat pilot disagreement must exclude the sounding",
			rep.Window, rep.Excluded)
	}

	// And an agreeing sounding must not be excluded, or the gate is a filter
	// on everything.
	b := NewAccumulator()
	b.Add(synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)))
	if rep := b.Report(testCatalogue); rep.Window != 1 {
		t.Fatalf("an agreeing sounding was excluded (window=%d excluded=%d)", rep.Window, rep.Excluded)
	}
}

// The compression guard: a frame at its own mode's clip floor is saturated
// and its shape understated. Excluded from judgement, still counted.
func TestCompressionGuardExcludesSaturatedFrames(t *testing.T) {
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding {
		return synth("BPSK-1/2", 1, 25.5, flat(0), flat(0)) // floor is 26.0
	})
	rep := a.Report(testCatalogue)
	if rep.Window != 0 || rep.Excluded != 8 {
		t.Fatalf("window=%d excluded=%d; frames at the clip floor must not be judged", rep.Window, rep.Excluded)
	}
	if rep.Verdict != VerdictNone || rep.Suggest != nil {
		t.Fatal("a verdict or suggestion was derived from saturated frames")
	}
	if rep.Frames != 8 {
		t.Errorf("frames=%d, want 8: excluded soundings are still counted and shown", rep.Frames)
	}
}

// The ring is the privacy bound: what a station passively learns is RAM-only
// and capped, because frames arrive off the air at whatever rate somebody
// else chooses.
func TestAccumulatorRingIsBounded(t *testing.T) {
	a := NewAccumulator()
	fill(a, 100, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, flat(0), flat(0)) })
	if len(a.ring) > window {
		t.Fatalf("ring holds %d entries, cap is %d", len(a.ring), window)
	}
	if a.Frames() != 100 {
		t.Errorf("frames=%d, want 100", a.Frames())
	}
}

// Monotonicity is the honesty property: the analyser holds a measurement of
// every carrier of every profile nested inside the one in use, and of nothing
// else, so it may only ever recommend narrowing. Never widening — there is no
// evidence about carriers nobody transmitted on.
func TestRecommendationNeverWidens(t *testing.T) {
	// Healthy narrow reception: nothing to suggest, and in particular not
	// the wide profile, however clean the band looks.
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, flat(0), flat(0)) })
	rep := a.Report(testCatalogue)
	if rep.Suggest != nil {
		t.Fatalf("a healthy band produced a suggestion (%s)", rep.Suggest.Prof.Name)
	}
	if rep.Verdict != VerdictNone {
		t.Fatalf("a healthy band produced a verdict (%s); no verdict must be reachable", rep.Verdict.Token())
	}

	// A faulty bottom with no nested profile in the catalogue that avoids it:
	// the answer is "no profile fits" plus the usable run's edges, never an
	// invented carrier range and never a wider profile.
	b := NewAccumulator()
	fill(b, 8, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)) })
	noMic := []Profile{testCatalogue[1], testCatalogue[2]} // dataport, dataport-wide only
	rep = b.Report(noMic)
	if rep.Suggest != nil {
		t.Fatalf("suggested %q from a catalogue with no profile that fits", rep.Suggest.Prof.Name)
	}
	if !rep.NoFit {
		t.Fatal("no fitting profile and the report does not say so")
	}
	if rep.UsableLoHz < 1000 || rep.UsableLoHz > 1100 {
		t.Errorf("usable run starts at %.0f Hz, want ~1031 (bin 22)", rep.UsableLoHz)
	}
}

// Per-frame median-referencing before cross-frame combination is what makes a
// window spanning a mode change valid: every known MER bias — decision
// snapping, the clip threshold, the code rate — is flat in frequency within
// one frame, and the within-frame difference cancels it exactly. Tested
// rather than asserted.
func TestWindowSpanningAModeChangeIsInvariant(t *testing.T) {
	mkA := func() phy.Sounding { return synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)) }
	mkB := func() phy.Sounding { return synth("QAM16-1/2", 4, 26, badBottom(16), flat(0)) }

	reportOf := func(fs ...func() phy.Sounding) Report {
		a := NewAccumulator()
		for _, f := range fs {
			fill(a, 8, f)
		}
		return a.Report(testCatalogue)
	}
	all := reportOf(mkA, mkB)
	onlyA := reportOf(mkA)
	onlyB := reportOf(mkB)

	for _, rep := range []Report{all, onlyA, onlyB} {
		if rep.Verdict != onlyA.Verdict {
			t.Fatalf("verdicts diverge across the mode change: %s vs %s",
				rep.Verdict.Token(), onlyA.Verdict.Token())
		}
		if (rep.Suggest == nil) != (onlyA.Suggest == nil) {
			t.Fatal("suggestion presence diverges across the mode change")
		}
		if rep.Suggest != nil && rep.Suggest.Prof.Name != onlyA.Suggest.Prof.Name {
			t.Fatalf("recommendation diverges across the mode change: %s vs %s",
				rep.Suggest.Prof.Name, onlyA.Suggest.Prof.Name)
		}
	}
}

// A verdict is withheld until the window fills: one frame is one realisation,
// and a single burst hit must not move a recommendation that costs 29% of
// throughput.
func TestVerdictWaitsForTheWindow(t *testing.T) {
	a := NewAccumulator()
	fill(a, minWindow-1, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)) })
	if rep := a.Report(testCatalogue); rep.Verdict != VerdictNone || rep.Suggest != nil {
		t.Fatal("a verdict or suggestion appeared before the window filled")
	}
	a.Add(synth("QPSK-1/2", 2, 18, badBottom(16), flat(0)))
	if rep := a.Report(testCatalogue); rep.Verdict != VerdictGroupDelay {
		t.Fatalf("verdict = %s once the window filled, want GROUPDELAY", rep.Verdict.Token())
	}
}

// The block map is a locator, never a metric: when it contradicts the verdict
// — failures at the opposite end of the band — confidence is downgraded and
// the report says so.
func TestCorroborationDowngradesAContradictedVerdict(t *testing.T) {
	mk := func(failTop bool) func() phy.Sounding {
		return func() phy.Sounding {
			s := synth("QPSK-1/2", 2, 18, badBottom(16), flat(0))
			s.Blocks = phy.BlockStatus{Total: 31, OK: make([]bool, 31)}
			for i := range s.Blocks.OK {
				s.Blocks.OK[i] = true
			}
			if failTop {
				s.Blocks.OK[29], s.Blocks.OK[30] = false, false
			} else {
				s.Blocks.OK[0], s.Blocks.OK[1] = false, false
			}
			return s
		}
	}
	agree := NewAccumulator()
	fill(agree, 8, mk(false))
	if rep := agree.Report(testCatalogue); !rep.ConfHigh {
		t.Fatalf("bottom-of-band verdict with bottom-block failures downgraded: %s", rep.ConfNote)
	}
	contradict := NewAccumulator()
	fill(contradict, 8, mk(true))
	rep := contradict.Report(testCatalogue)
	if rep.ConfHigh {
		t.Fatal("bottom-of-band verdict with top-block failures kept high confidence")
	}
	if rep.ConfNote == "" {
		t.Error("downgraded confidence carries no explanation")
	}
}

// The wideband conversion is a property of the profile, pinned here against
// the figures phy/ofdm's estimator tests derive from first principles:
// narrow 10.10 dB, mic 11.53, wide 7.14. Count carriers, not the top bin
// index — the index gives 6.84 at wide and is wrong by the 0.30 dB between.
func TestWidebandGapMatchesTheProfiles(t *testing.T) {
	for _, c := range []struct {
		nCar int
		want float64
	}{{50, 10.10}, {36, 11.53}, {99, 7.14}} {
		if got := WidebandGapDB(c.nCar); math.Abs(got-c.want) > 0.01 {
			t.Errorf("WidebandGapDB(%d) = %.2f, want %.2f", c.nCar, got, c.want)
		}
	}
}

// The renderer's three load-bearing properties are requirements, not styling.
func TestRenderKeepsTheLoadBearingProperties(t *testing.T) {
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding {
		return synth("QPSK-1/2", 2, 18, badBottom(16), func(i int) float64 {
			if i < 14 {
				return 9
			}
			return 0
		})
	})
	out := Render(a.Report(testCatalogue), "", 3*time.Second)

	// 1. heard and clean adjacent — no level column without the quality
	// figure beside it, anywhere, ever.
	if !strings.Contains(out, "heard    clean") {
		t.Error("the heard and clean columns are not adjacent")
	}
	// The signature line the 2026-08-08 fault needed: loud and unusable in
	// the same words on the same row.
	if !strings.Contains(out, "LOUD AND UNUSABLE") {
		t.Error("a hot, dead carrier is not flagged LOUD AND UNUSABLE")
	}
	// 2. The verdict names the fault class and says what will not help.
	if !strings.Contains(out, "GROUP DELAY") || !strings.Contains(out, "will not help") {
		t.Error("the verdict does not name the fault class and what will not help")
	}
	// The suggestion names the flag and the both-ends rule.
	if !strings.Contains(out, "-profile anyradio") || !strings.Contains(out, "Both ends") {
		t.Error("the suggestion does not name the flag and the both-ends rule")
	}
	// 3. Per-carrier columns are labelled relative; absolute lives on the SNR
	// line alone.
	if !strings.Contains(out, "relative") {
		t.Error("the per-carrier columns are not labelled relative")
	}
	// Verdicts name the band and the profile, never a component (maintainer
	// decision 4b): no verdict text may attribute the fault to a box. Phrases
	// rather than bare words, because "anyradio" is a profile name.
	for _, word := range []string{"your radio", "the radio", "microphone", "dongle", "sound device"} {
		if strings.Contains(strings.ToLower(out), word) {
			t.Errorf("the report names a component (%q); verdicts name bands and profiles only", word)
		}
	}
}

// D_step ships provisional (maintainer decision item 7): the calibration run
// exists and is deliberately skipped until it can be done honestly.
func TestDStepCalibration(t *testing.T) {
	t.Skip("TODO(maintainer decision 2026-08-13, item 7): D_step = 6 dB is provisional. " +
		"Calibrate in simulation WITH THE REAL smoothChannel IN THE LOOP — sweep " +
		"channel.Config corners and tilts across the profile grid, find the threshold " +
		"that separates every faulty carrier from every healthy one — then cross-check " +
		"against recorded real-path audio before freezing the constant. Calibrating " +
		"against an analytic channel response calibrates a different instrument (§7.4).")
}

// One marginal cell in the middle of the band is not a fault, and the field
// said so on Stage A's first day on real radios: a handheld link decoding 38
// of 40 frames up to QAM64-3/4 was declared GROUP DELAY sixty-one times in
// seven minutes because a single interior carrier sat 6 dB below its own
// mid-band. The cell is real and stays in the table as marginal; what it must
// not do is put a fault class on a working path — the more so because no
// catalogue profile can narrow an interior notch away, so the verdict came
// with "suggest: nothing" attached and told the operator to distrust a path
// that was carrying their traffic.
func TestAnInteriorNotchIsShownButNotCalledAFault(t *testing.T) {
	notch := func(at int) func(int) float64 {
		return func(i int) float64 {
			if i == at {
				return -9
			}
			return 0
		}
	}
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, notch(25), flat(0)) })
	rep := a.Report(testCatalogue)
	if rep.Verdict != VerdictNone {
		t.Fatalf("one interior carrier 9 dB down produced verdict %s over %.0f-%.0f Hz; "+
			"a fault is a band, and an interior cell is not one",
			rep.Verdict.Token(), rep.BandLoHz, rep.BandHiHz)
	}
	// The cell is not hidden: the per-carrier shape still carries it.
	var worst float64
	for _, c := range rep.Carriers {
		if c.MERdB < worst {
			worst = c.MERdB
		}
	}
	if worst > -6 {
		t.Fatalf("the notch vanished from the report (worst carrier %.1f dB); "+
			"withholding the verdict must not withhold the shape", worst)
	}

	// A run of two at an edge is still a fault: the rule excludes single
	// cells, not narrow faults.
	b := NewAccumulator()
	edge := func(i int) float64 {
		if i < 2 {
			return -9
		}
		return 0
	}
	fill(b, 8, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, edge, flat(0)) })
	if got := b.Report(testCatalogue).Verdict; got == VerdictNone {
		t.Fatal("two failed carriers at the band edge produced no verdict; the run rule must not silence real edge faults")
	}
}

// Two faults, one at each end, must not be reported as one fault covering
// everything in between. Taking the band as first-bad to last-bad said
// "GROUP DELAY between 375 and 2672 Hz" for a path whose entire middle was
// healthy — a description that is not merely imprecise but points the
// operator away from both real edges.
func TestTwoEdgeFaultsAreNotOneBandAcrossTheMiddle(t *testing.T) {
	bothEnds := func(n int) func(int) float64 {
		return func(i int) float64 {
			if i < 2 || i >= n-3 {
				return -12
			}
			return 0
		}
	}
	a := NewAccumulator()
	fill(a, 8, func() phy.Sounding { return synth("QPSK-1/2", 2, 18, bothEnds(50), flat(0)) })
	rep := a.Report(testCatalogue)
	if rep.Verdict == VerdictNone {
		t.Fatal("failures at both edges produced no verdict at all")
	}
	span := rep.BandHiHz - rep.BandLoHz
	if span > 500 {
		t.Fatalf("the reported band spans %.0f Hz (%.0f-%.0f) with a healthy middle: "+
			"the longest run is the fault, not the distance between two of them",
			span, rep.BandLoHz, rep.BandHiHz)
	}
}

// The verdict that was confidently wrong, and the night that produced it.
//
// 2026-09-03, two stations hearing the same transmissions over real RF. The
// healthy one ran 16.0 dB of converter headroom and reported nothing wrong.
// The faulty one ran 6.5 dB and reported GROUP DELAY between 1031 and
// 1078 Hz — carriers arriving at full level and carrying no data, which is
// the signature exactly — with the closing line "turning gain down will not
// help; neither will turning it up."
//
// Turning gain down was the entire fix: 16 B/s to 195 B/s, the top rung held
// with zero retransmissions, and the verdict went to NONE. An overloaded
// converter intermodulates, the products land at the band edges, and in MER
// shape alone that is indistinguishable from group delay.
//
// The shape must still be reported — it is what was measured — but a receiver
// with less headroom than the waveform's own crest factor has not earned the
// right to tell an operator their radio is at fault.
func TestAnOverloadedReceiverDoesNotGetToBlameThePath(t *testing.T) {
	shaped := func() phy.Sounding {
		return synth("QPSK-1/2", 2, 18, badBottom(16), func(i int) float64 {
			if i < 14 {
				return 9 // loud and unusable at once: the group-delay signature
			}
			return 0
		})
	}

	// 6.5 dB of headroom, the faulty station's own figure.
	hot := NewAccumulator()
	fill(hot, 8, shaped)
	hot.NoteInputPeak(math.Pow(10, -6.5/20))
	rep := hot.Report(testCatalogue)

	if rep.Verdict != VerdictGroupDelay {
		t.Fatalf("verdict = %s, want GROUPDELAY: the measured shape is still the measured shape", rep.Verdict.Token())
	}
	if rep.ConfHigh {
		t.Error("a receiver with 6.5 dB of headroom reported GROUP DELAY at high confidence; " +
			"an overloaded input fakes this shape and must be excluded before the verdict is trusted")
	}
	if !strings.Contains(rep.ConfNote, "headroom") {
		t.Errorf("confidence note does not mention headroom, so the operator is not told what to check: %q", rep.ConfNote)
	}
	// The instruction not to touch the gain is the part that did the damage.
	if txt := verdictText(rep); strings.Contains(txt, "Turning gain down will not help") {
		t.Errorf("the report still tells the operator that gain is not the problem:\n%s", txt)
	}

	// 16.0 dB, the healthy station's figure: same shape, and now the verdict
	// is earned. This half is what stops the guard from simply muting a real
	// finding.
	clean := NewAccumulator()
	fill(clean, 8, shaped)
	clean.NoteInputPeak(math.Pow(10, -16.0/20))
	rep2 := clean.Report(testCatalogue)
	if rep2.Verdict != VerdictGroupDelay {
		t.Fatalf("verdict = %s, want GROUPDELAY", rep2.Verdict.Token())
	}
	if !rep2.ConfHigh {
		t.Errorf("16 dB of headroom is more than the waveform's %.0f dB crest factor, "+
			"so overload IS excluded and the verdict must stand: %q", CrestGuardDB, rep2.ConfNote)
	}
	if txt := verdictText(rep2); !strings.Contains(txt, "Turning gain down will not help") {
		t.Errorf("a verdict that has ruled out overload should still say so:\n%s", txt)
	}

	// A station that never reported its level must not be treated as a good
	// one: silence is not evidence of headroom.
	quiet := NewAccumulator()
	fill(quiet, 8, shaped)
	rep3 := quiet.Report(testCatalogue)
	if !rep3.ConfHigh {
		t.Error("an unreported level downgraded the verdict; the guard must be silent when it knows nothing")
	}
	if rep3.HeadroomDB() != 0 {
		t.Errorf("HeadroomDB() = %.1f with no level reported, want 0", rep3.HeadroomDB())
	}
}
