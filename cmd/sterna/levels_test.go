package main

import (
	"math"
	"math/rand"
	"strings"
	"testing"
)

// These tests synthesise waveforms rather than assert on remembered numbers,
// because the property under test is about the shape of a signal and a
// hard-coded dB figure would only restate the implementation.

// measure reduces a waveform the way the meter's tick branch does.
func measure(x []float64) (peak, rms float64) {
	var sumSq float64
	for _, v := range x {
		a := math.Abs(v)
		if a > peak {
			peak = a
		}
		sumSq += v * v
	}
	return peak, math.Sqrt(sumSq / float64(len(x)))
}

func sine(n int, amp, freq float64) []float64 {
	x := make([]float64, n)
	for i := range x {
		x[i] = amp * math.Sin(2*math.Pi*freq*float64(i)/48000)
	}
	return x
}

func noise(n int, sigma float64, seed int64) []float64 {
	r := rand.New(rand.NewSource(seed))
	x := make([]float64, n)
	for i := range x {
		x[i] = r.NormFloat64() * sigma
	}
	return x
}

// The crest factor of a sine is 3.01 dB and of a constant 0 dB, both by
// definition; noise over a second of samples lands well above either. If
// these three do not separate cleanly the verdict below cannot work.
func TestCrestFactorSeparatesToneFromNoise(t *testing.T) {
	const n = 48000
	cases := []struct {
		what   string
		x      []float64
		lo, hi float64
	}{
		{"sine", sine(n, 1000, 700), 2.9, 3.1},
		{"noise", noise(n, 1000, 1), 8.0, 16.0},
	}
	for _, c := range cases {
		peak, rms := measure(c.x)
		crest := 20 * math.Log10(peak/rms)
		if crest < c.lo || crest > c.hi {
			t.Errorf("%s crest factor %.2f dB, want %.1f-%.1f", c.what, crest, c.lo, c.hi)
		}
	}

	dc := make([]float64, n)
	for i := range dc {
		dc[i] = 500
	}
	peak, rms := measure(dc)
	if crest := 20 * math.Log10(peak/rms); math.Abs(crest) > 0.01 {
		t.Errorf("a constant has crest factor %.3f dB, want 0", crest)
	}
}

// The regression this file exists for. During bring-up the meter reported a
// -50 dBFS tone as a correctly set noise floor, which is the most expensive
// kind of wrong: the number was exactly what the operator was aiming for, so
// there was nothing to notice. A level that is not noise must never be
// reported as a floor, however good the level looks.
func TestVerdictRefusesToCallAToneAFloor(t *testing.T) {
	// -50 dBFS RMS, the target figure, but a pure tone.
	amp := 32768 * math.Pow(10, -50.0/20) * math.Sqrt2
	peak, rms := measure(sine(48000, amp, 700))

	got := verdict(peak, peak, rms, rms)
	if !strings.Contains(got, "tone") {
		t.Errorf("verdict for a -50 dBFS tone = %q, want it to say this is a tone", got)
	}
	if strings.Contains(got, "idle") {
		t.Errorf("verdict for a -50 dBFS tone = %q, must not report it as a settled floor", got)
	}
}

// The regression that cost an evening. Every on-air recording that decoded
// here -- including QAM16-3/4 -- peaked at -13 to -15 dBFS, and the radio that
// produced them idled at -22.5 dBFS RMS. An earlier version of this function
// judged the noise floor rather than the peak and told the operator to take
// that same working radio down another 28 dB, a level its volume control could
// not even reach. A setting that is known to decode must never be reported as
// a fault.
func TestVerdictDoesNotFaultALevelThatDecodesOnAir(t *testing.T) {
	// The measured idle hiss of the radio whose recordings decoded.
	sigma := 32768 * math.Pow(10, -22.5/20)
	peak, rms := measure(noise(48000, sigma, 7))

	got := verdict(peak, peak, rms, rms)
	for _, bad := range []string{"very hot", "turn the radio's volume down"} {
		if strings.Contains(got, bad) {
			t.Errorf("verdict for the radio that decoded on air = %q, must not say %q", got, bad)
		}
	}
	if strings.Contains(got, "CLIPPING") {
		t.Errorf("verdict = %q, but this level peaks near -11 dBFS and does not clip", got)
	}
}

// The middle of the window is unambiguous.
func TestVerdictCallsAGoodLevelGood(t *testing.T) {
	sigma := 32768 * math.Pow(10, -27.0/20) // peaks near -15 dBFS
	peak, rms := measure(noise(48000, sigma, 3))

	if got := verdict(peak, peak, rms, rms); !strings.Contains(got, "good") {
		t.Errorf("verdict for hiss peaking near -15 dBFS = %q, want it to approve", got)
	}
}

// Too quiet is a real fault too, and a different one: resolution thrown away
// rather than samples destroyed. The threshold is measured, not chosen --
// replaying a real on-air recording, decoding was perfect down to -63 dBFS
// peak, partial at -72 and gone by -78.
func TestVerdictCallsOutAnUnusablyQuietLevel(t *testing.T) {
	sigma := 32768 * math.Pow(10, -85.0/20) // peaks near -73 dBFS
	peak, rms := measure(noise(48000, sigma, 13))

	if got := verdict(peak, peak, rms, rms); !strings.Contains(got, "too quiet") {
		t.Errorf("verdict for hiss peaking near -73 dBFS = %q, want it to say this is too quiet", got)
	}
}

// A level well inside the measured 62 dB window must be approved even though
// it is nowhere near the -15 dBFS the banner suggests aiming for. Suggesting
// a target and faulting everything else is how the -50 dBFS mistake sent an
// operator chasing a setting their volume control could not reach.
func TestVerdictApprovesAnythingInsideTheMeasuredWindow(t *testing.T) {
	// Targets are RMS; hiss peaks some 12 dB above that, and the window is
	// defined on peak. -20 dBFS RMS already peaks near -8.
	for _, target := range []float64{-20, -30, -40, -50, -60} {
		sigma := 32768 * math.Pow(10, target/20)
		peak, rms := measure(noise(48000, sigma, 5))
		got := verdict(peak, peak, rms, rms)
		if !strings.Contains(got, "good") {
			t.Errorf("verdict for hiss at %.0f dBFS RMS (peak %.0f) = %q, want approval: "+
				"this recording decoded 7/7 anywhere from -1 to -63 dBFS peak",
				target, 20*math.Log10(peak/32768), got)
		}
	}
}

// The floor must survive a transmission passing through, or the meter would
// re-baseline every time somebody talked and lose the one comparison that
// makes a signal report meaningful.
func TestFloorIgnoresABriefTransmission(t *testing.T) {
	var f floorTracker
	quiet := 100.0
	for i := 0; i < floorWindow; i++ {
		f.observe(quiet)
	}
	before := f.observe(quiet)

	// A burst shorter than staleAfter.
	var during float64
	for i := 0; i < staleAfter-1; i++ {
		during = f.observe(quiet * 30)
	}
	if during > before*2 {
		t.Errorf("floor moved from %.0f to %.0f during a brief transmission; "+
			"it should describe the channel between transmissions", before, during)
	}
}

// ...but it must NOT survive the operator turning the volume knob. This is
// the bug that printed "signal 28 dB over the floor" at an idle channel for
// half a minute after every adjustment, outranking and hiding the verdict the
// operator was turning the knob in order to read.
func TestFloorRebaselinesWhenTheLevelItselfChanges(t *testing.T) {
	var f floorTracker
	quiet := 100.0
	for i := 0; i < floorWindow; i++ {
		f.observe(quiet)
	}

	// The knob moves: a new, higher level that simply stays.
	loud := quiet * 30
	var floor float64
	for i := 0; i < staleAfter; i++ {
		floor = f.observe(loud)
	}
	if floor < loud/2 {
		t.Errorf("after %d intervals at a new level the floor is still %.0f, not near %.0f: "+
			"the meter is comparing against a radio that no longer exists",
			staleAfter, floor, loud)
	}
}

// Denied microphone access on macOS yields zeros rather than an error, and a
// meter that renders that as "-inf dB, idle" invites the operator to spend an
// evening adjusting a radio that was never being listened to.
func TestVerdictNamesDigitalSilence(t *testing.T) {
	got := verdict(0, 0, 0, 0)
	if !strings.Contains(got, "silence") {
		t.Errorf("verdict for all-zero audio = %q, want it to name the silence", got)
	}
	if crestDB(0, 0) != "  n/a" {
		t.Errorf("crest factor of silence = %q, want n/a rather than a number", crestDB(0, 0))
	}
}

// Clipping outranks everything: the samples are already destroyed, and a
// clipped waveform's crest factor is meaningless.
func TestVerdictReportsClippingFirst(t *testing.T) {
	sq := make([]float64, 48000)
	for i := range sq {
		if i%2 == 0 {
			sq[i] = 32767
		} else {
			sq[i] = -32767
		}
	}
	peak, rms := measure(sq)
	if got := verdict(peak, peak, rms, rms); !strings.Contains(got, "CLIPPING") {
		t.Errorf("verdict for a full-scale square = %q, want CLIPPING", got)
	}
}

// The reading that cost an afternoon on the air.
//
// A handheld delivered 96% of its audio power below 100 Hz — rumble no carrier
// of ours occupies — and the meter, measuring the converter, reported -21 dBFS
// and called it healthy. The modem was seeing -54. Every symptom that followed
// looked like a weak link, and the level was the one thing that appeared fine.
func TestVerdictSaysWhenTheLevelIsMostlyRumble(t *testing.T) {
	// Converter sees a strong signal; almost none of it is in the band.
	raw := 32768 * math.Pow(10, -21.0/20)
	inBand := 32768 * math.Pow(10, -54.0/20)

	got := verdict(raw, inBand, inBand, inBand)
	if !strings.Contains(got, "rumble") {
		t.Errorf("verdict for -21 dBFS at the converter and -54 in the band = %q; "+
			"it must say the level is not where the modem can use it", got)
	}
	if strings.Contains(got, "good") {
		t.Errorf("verdict = %q, which approves a level the demodulator cannot use", got)
	}
}

// ...and the ordinary case, where the two agree, must not be flagged.
func TestVerdictIsQuietWhenThereIsNoRumble(t *testing.T) {
	sigma := 32768 * math.Pow(10, -27.0/20)
	peak, rms := measure(noise(48000, sigma, 3))
	if got := verdict(peak, peak, rms, rms); strings.Contains(got, "rumble") {
		t.Errorf("clean hiss was reported as rumble: %q", got)
	}
}

// Clipping is a property of the converter, so it must be judged there. An
// in-band figure is measured after filtering and cannot see the peaks that
// destroy samples: a real radio read peak -6.7 dBFS with in-band -8.1 and was
// told "good — leave it here", a few dB from losing frames outright.
func TestNearClippingIsJudgedOnTheConverterNotTheBand(t *testing.T) {
	raw := 32768 * math.Pow(10, -3.0/20)
	inBand := 32768 * math.Pow(10, -20.0/20) // comfortable, on its own

	got := verdict(raw, inBand, inBand, inBand)
	if strings.Contains(got, "good") {
		t.Errorf("verdict = %q for a converter 3 dB from full scale; the in-band "+
			"level looks fine and the samples are nearly being destroyed", got)
	}
	if !strings.Contains(got, "clipping") {
		t.Errorf("verdict = %q, want it to name the clipping risk", got)
	}
}

// The gauge's middle is the level to aim for and both its ends are failures,
// so "centre the marker" is the whole instruction. That shape matters on a
// handheld whose volume control crosses the entire usable range in a
// millimetre of travel: a scale that spends most of its width on levels nobody
// will see makes the marker appear to teleport between verdicts.
func TestGaugeCentresOnTheLevelToAimFor(t *testing.T) {
	ideal := gauge(gaugeIdeal, gaugeIdeal, gaugeIdeal)
	i := strings.Index(ideal, "#")
	body := ideal[strings.Index(ideal, "[")+1 : strings.Index(ideal, "]")]
	centre := strings.Index(ideal, "[") + 1 + len(body)/2
	if i != centre {
		t.Errorf("the ideal level marks cell %d of a line whose centre is %d: %s",
			i, centre, ideal)
	}

	// Too quiet goes left, near clipping goes right, and neither is centred.
	quiet := strings.Index(gauge(-54, -54, -54), "#")
	hot := strings.Index(gauge(-7, -7, -7), "#")
	if !(quiet < centre && centre < hot) {
		t.Errorf("quiet at %d, ideal at %d, hot at %d: the line must run quiet "+
			"to clipping left to right", quiet, centre, hot)
	}
}

// A knob being turned reads as a span, not as a number that will not settle.
func TestGaugeShowsRecentMovementAsASpan(t *testing.T) {
	still := gauge(-30, -30, -30)
	moving := gauge(-30, -48, -12)
	if strings.Contains(still, "=") {
		t.Errorf("a steady level drew a movement span: %s", still)
	}
	if !strings.Contains(moving, "=") {
		t.Errorf("a level that moved 36 dB in the last few seconds drew no span: %s", moving)
	}
}
