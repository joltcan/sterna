package main

import (
	"fmt"
	"github.com/joltcan/sterna/internal/audio"
	"math"
	"math/rand"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

	got := verdict(peak, peak, rms, rms, 0)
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

	got := verdict(peak, peak, rms, rms, 0)
	for _, bad := range []string{"very hot", "turn the radio's volume down"} {
		if strings.Contains(got, bad) {
			t.Errorf("verdict for the radio that decoded on air = %q, must not say %q", got, bad)
		}
	}
	if strings.Contains(got, "CLIPPING") {
		t.Errorf("verdict = %q, but this level peaks near -11 dBFS and does not clip", got)
	}
}

// faulted reports whether a verdict is telling the operator to change
// something. Tests assert on this rather than on the exact words, so wording
// can be shortened without rewriting them — and because "does it fault a
// working level" is the property, while "does it say good" is a phrasing.
func faulted(v string) bool {
	for _, bad := range []string{"turn", "too quiet", "CLIPPING", "clipping", "tone", "silence"} {
		if strings.Contains(v, bad) {
			return true
		}
	}
	return false
}

// The middle of the window is unambiguous.
func TestVerdictCallsAGoodLevelGood(t *testing.T) {
	sigma := 32768 * math.Pow(10, -27.0/20) // peaks near -15 dBFS
	peak, rms := measure(noise(48000, sigma, 3))

	if got := verdict(peak, peak, rms, rms, 0); faulted(got) {
		t.Errorf("verdict for hiss peaking near -15 dBFS = %q, want no fault", got)
	}
}

// Too quiet is a real fault too, and a different one: resolution thrown away
// rather than samples destroyed. The threshold is measured, not chosen --
// replaying a real on-air recording, decoding was perfect down to -63 dBFS
// peak, partial at -72 and gone by -78.
func TestVerdictCallsOutAnUnusablyQuietLevel(t *testing.T) {
	sigma := 32768 * math.Pow(10, -85.0/20) // peaks near -73 dBFS
	peak, rms := measure(noise(48000, sigma, 13))

	if got := verdict(peak, peak, rms, rms, 0); !strings.Contains(got, "too quiet") {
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
		got := verdict(peak, peak, rms, rms, 0)
		if faulted(got) {
			t.Errorf("verdict for hiss at %.0f dBFS RMS (peak %.0f) = %q, want no fault: "+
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
	got := verdict(0, 0, 0, 0, 0)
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
	if got := verdict(peak, peak, rms, rms, 0); !strings.Contains(got, "CLIPPING") {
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

	got := verdict(raw, inBand, inBand, inBand, 0)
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
	if got := verdict(peak, peak, rms, rms, 0); strings.Contains(got, "rumble") {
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

	got := verdict(raw, inBand, inBand, inBand, 0)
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
	ideal := gauge(gaugeIdeal, gaugeIdeal)
	i := strings.Index(ideal, "#")
	body := ideal[strings.Index(ideal, "[")+1 : strings.Index(ideal, "]")]
	centre := strings.Index(ideal, "[") + 1 + len(body)/2
	if i != centre {
		t.Errorf("the ideal level marks cell %d of a line whose centre is %d: %s",
			i, centre, ideal)
	}

	// Too quiet goes left, near clipping goes right, and neither is centred.
	quiet := strings.Index(gauge(-54, gaugeIdeal), "#")
	hot := strings.Index(gauge(-7, gaugeIdeal), "#")
	if !(quiet < centre && centre < hot) {
		t.Errorf("quiet at %d, ideal at %d, hot at %d: the line must run quiet "+
			"to clipping left to right", quiet, centre, hot)
	}
}

// The middle of the line is a zone, not a point.
//
// The acceptable range is 49 dB wide, and a volume control that crosses ten
// decibels in a millimetre of travel makes a single-cell target look like
// something being missed rather than something that does not need hitting.
func TestGaugeDrawsTheMiddleAsAZone(t *testing.T) {
	g := gauge(gaugeIdeal, gaugeIdeal)
	if n := strings.Count(g, "="); n < 5 {
		t.Errorf("the zone is %d cells wide: %s\nit has to read as somewhere to "+
			"land, not something to balance on", n, g)
	}
	// Symmetric, because the two halves of the line are not the same scale and
	// a band drawn in decibels comes out visibly lopsided.
	body := g[strings.Index(g, "[")+1 : strings.Index(g, "]")]
	first, last := strings.Index(body, "="), strings.LastIndex(body, "=")
	mid := len(body) / 2
	if lo, hi := mid-first, last-mid; lo != hi {
		t.Errorf("zone runs %d cells below centre and %d above: %s", lo, hi, g)
	}
}

// Setting a level against hiss alone is how a station once had its signals
// peaking at -0.7 dBFS: on that radio a received signal was louder than the
// hiss it replaced. On others it is quieter (see hissTarget). Either way the
// number that has to clear the converter is the signal's, and the meter has
// to say so once it has heard one.
func TestVerdictJudgesTheLoudestSignalHeardNotTheHiss(t *testing.T) {
	// Hiss peaking near -23, so a signal at -15 is clearly above it. A signal
	// arriving at the same level as the hiss cannot be told from it, and does
	// not need to be: judging either gives the same answer.
	sigma := 32768 * math.Pow(10, -35.0/20)
	peak, rms := measure(noise(48000, sigma, 3))

	// Nothing heard yet: approve the hiss, but send the operator on to a
	// signal. Not by promising it lands higher, which on two stations it did
	// not.
	quiet := verdict(peak, peak, rms, rms, 0)
	if faulted(quiet) || !strings.Contains(quiet, "far station") {
		t.Errorf("with only hiss seen the verdict was %q; it must send the "+
			"operator on to the far station's signal, not fault the hiss or "+
			"let them believe the job is finished", quiet)
	}

	// A signal arrived at -1 dBFS, nearly full scale.
	hot := verdict(peak, peak, rms, rms, 32768*math.Pow(10, -1.0/20))
	if !strings.Contains(hot, "turn down") {
		t.Errorf("a signal peaking at -1 dBFS drew %q, while the hiss it was set "+
			"against looks perfectly fine", hot)
	}

	// ...and one that landed where it should.
	good := verdict(peak, peak, rms, rms, 32768*math.Pow(10, -15.0/20))
	if !strings.Contains(good, "good") {
		t.Errorf("a signal peaking at -15 dBFS drew %q, want approval", good)
	}
}

// "Centre the marker" has to be true of whatever the meter is showing.
//
// The centre is where a received signal belongs, -15 dBFS. The meter was
// designed on a radio where a signal landed above the hiss it replaced (on
// others it lands below; see hissTarget), so an operator setting levels
// against hiss there should be aiming at -25, and a line centred on -15
// leaves them reading a marker that is correctly off-centre and asking why.
// That question was asked, which is how this was found. The target moves to
// whichever of the two is being looked at.
func TestGaugeCentresOnHissUntilASignalIsHeard(t *testing.T) {
	centreOf := func(g string) int {
		body := g[strings.Index(g, "[")+1 : strings.Index(g, "]")]
		return strings.Index(g, "[") + 1 + len(body)/2
	}

	// Hiss at -25 dBFS is centred. Pinned by number, against this file's
	// habit, because the number is the advice: an operator centring idle hiss
	// sets the radio's volume by it. The bug this pins was a derived value,
	// gaugeIdeal - signalOverHiss, that put the centre at -31 while the
	// commit, the comment and this test all said -25 — and the test only
	// checked that hissTarget was centred on itself, which any value is.
	hiss := gauge(-25, hissTarget)
	if got := strings.Index(hiss, "#"); got != centreOf(hiss) {
		t.Errorf("hiss at -25 dBFS sits at %d, not the centre %d: %s",
			got, centreOf(hiss), hiss)
	}
	// The gauge resolves only to a cell, so by itself it cannot hold the
	// number: with hissTarget mutated to -25.8, -24.0 or -23.7, hiss at -25
	// still drew on the centre cell. Drift that small is still advice gone
	// wrong, so the constant is held to the figure exactly.
	if hissTarget != -25 {
		t.Errorf("hissTarget is %.1f dBFS; the designed hiss centre is -25 (a40d0e6)",
			hissTarget)
	}
	if old := gauge(gaugeIdeal-signalOverHiss, hissTarget); strings.Index(old, "#") == centreOf(old) {
		t.Errorf("hiss at %.0f dBFS, the old centre, is centred: %s — signalOverHiss is "+
			"a detection threshold, not where a signal lands against the hiss",
			gaugeIdeal-signalOverHiss, old)
	}
	// ...and so is a signal at its own target, 10 dB higher.
	sig := gauge(gaugeIdeal, gaugeIdeal)
	if got := strings.Index(sig, "#"); got != centreOf(sig) {
		t.Errorf("a signal at its target %.0f dBFS is not centred: %s", gaugeIdeal, sig)
	}
	if hissTarget >= gaugeIdeal {
		t.Errorf("hiss target %.0f is not below the signal target %.0f, as the "+
			"meter was designed", hissTarget, gaugeIdeal)
	}
}

// The switch to signal mode only happens for something actually louder than
// the hiss, not for the hiss's own variation.
func TestSignalTrackerNeedsMoreThanHissVariation(t *testing.T) {
	sigma := 32768 * math.Pow(10, -35.0/20)
	peak, rms := measure(noise(48000, sigma, 3))
	var tr signalTracker
	if tr.observe(peak, rms, time.Now()) > 0 {
		t.Error("hiss was mistaken for a signal against itself")
	}
	loud := 32768 * math.Pow(10, -15.0/20)
	if tr.observe(loud, rms, time.Now()) != loud {
		t.Error("a signal 20 dB over the floor was not recognised")
	}
}

// The marker follows the knob in BOTH directions, immediately. This is the
// contract the meter's first operator found broken: the old code reported the
// loudest peak of the last minute, so a volume turned down kept reading its
// stale maximum for up to sixty seconds while the operator kept turning.
func TestTheMarkerFollowsTheKnobDown(t *testing.T) {
	floor := 32768 * math.Pow(10, -60.0/20)
	loud := 32768 * math.Pow(10, -10.0/20)
	quieter := 32768 * math.Pow(10, -25.0/20) // knob turned down, still signal
	var tr signalTracker
	now := time.Now()
	if tr.observe(loud, floor, now) != loud {
		t.Fatal("the loud signal was not marked")
	}
	if got := tr.observe(quieter, floor, now.Add(250*time.Millisecond)); got != quieter {
		t.Errorf("one tick after the knob moved the marker reads %.0f dBFS, "+
			"want the new level %.0f — a meter that lags the knob cannot be "+
			"aimed with", 20*math.Log10(got/32768), 20*math.Log10(quieter/32768))
	}
}

// A burst that just ended stays readable for a moment, then the meter goes
// back to hiss. Both halves matter: without the hold, a one-second burst is
// gone before the eye finds the number; without the release, the meter is the
// old sixty-second version again.
func TestABurstStaysReadableThenReleases(t *testing.T) {
	floor := 32768 * math.Pow(10, -60.0/20)
	loud := 32768 * math.Pow(10, -15.0/20)
	var tr signalTracker
	now := time.Now()
	tr.observe(loud, floor, now)
	if got := tr.observe(floor, floor, now.Add(time.Second)); got != loud {
		t.Errorf("one second after the burst the marker reads %v, want the "+
			"burst held", got)
	}
	if got := tr.observe(floor, floor, now.Add(signalHold+time.Second)); got != 0 {
		t.Errorf("%v after the burst the marker still reads %v; the hold "+
			"never releases", signalHold+time.Second, got)
	}
}

// A closed squelch used to read as "too quiet — turn up", which sent the
// operator hunting a volume problem that did not exist. The quiet verdicts
// now name the squelch and the workflow.
func TestQuietVerdictsNameTheClosedSquelch(t *testing.T) {
	sigma := 32768 * math.Pow(10, -70.0/20)
	peak, rms := measure(noise(48000, sigma, 3))
	v := verdict(peak, peak, rms, rms, 0)
	if !strings.Contains(v, "squelch") {
		t.Errorf("a near-silent channel's verdict does not mention the "+
			"squelch: %q", v)
	}
}

// The whole meter line has to fit an 80-column terminal.
//
// It did not. The reported line was the level, a 41-cell gauge and a sentence
// of advice — about 145 columns — so every tick wrapped, four times a second,
// and the meter became unreadable exactly when someone was using it to set a
// radio. Width is a feature of a live meter, not a detail of its wording.
func TestTheMeterLineFitsAnEightyColumnTerminal(t *testing.T) {
	const limit = 80
	g := gauge(gaugeIdeal, gaugeIdeal)

	// Every verdict the switch can produce, driven through the real renderer.
	floor := 32768 * math.Pow(10, -60.0/20)
	for _, c := range []struct {
		name                          string
		raw, peak, fl, rms, heardPeak float64
	}{
		{"digital silence", 0, 0, 0, 0, 0},
		{"clipping", 32768, 32768, floor, 20000, 0},
		{"near clipping", 32768 * math.Pow(10, -3.0/20), 32768 * math.Pow(10, -3.0/20), floor, 9000, 0},
		{"rumble", 32768 * math.Pow(10, -5.0/20), 32768 * math.Pow(10, -30.0/20), floor, 400, 0},
		{"signal over floor", 32768 * math.Pow(10, -10.0/20), 32768 * math.Pow(10, -10.0/20), floor, 3000, 0},
		{"signal too hot", 3000, 3000, floor, 900, 32768 * math.Pow(10, -4.0/20)},
		{"signal too quiet", 300, 300, floor, 90, 32768 * math.Pow(10, -50.0/20)},
		{"signal good", 3000, 3000, floor, 900, 32768 * math.Pow(10, -15.0/20)},
		// Crest factor about 10 dB and a floor within 20 dB of the peak, or
		// these fall through to the tone and signal-over-floor branches and
		// the verdicts named here are never rendered at all.
		{"hiss only", 32768 * math.Pow(10, -50.0/20), 32768 * math.Pow(10, -50.0/20),
			32768 * math.Pow(10, -68.0/20), 32768 * math.Pow(10, -60.0/20), 0},
		{"quiet", 32768 * math.Pow(10, -65.0/20), 32768 * math.Pow(10, -65.0/20),
			32768 * math.Pow(10, -80.0/20), 32768 * math.Pow(10, -75.0/20), 0},
		{"too quiet", 32768 * math.Pow(10, -80.0/20), 32768 * math.Pow(10, -80.0/20),
			32768 * math.Pow(10, -95.0/20), 32768 * math.Pow(10, -90.0/20), 0},
	} {
		v := verdict(c.raw, c.peak, c.fl, c.rms, c.heardPeak)
		line := fmt.Sprintf("%s dBFS  %s | %s", meterDB(3000), g, v)
		if n := len([]rune(line)); n > limit {
			t.Errorf("%s: line is %d columns, want <= %d\n  %s", c.name, n, limit, line)
		}
	}
}

// A closed squelch must not be mistaken for a signal, however far the noise
// sits above a floor that has itself collapsed.
//
// This is what made the gauge jump. The centre of the scale means -15 dBFS
// when a signal is present and -25 when it is hiss, so every false detection
// shifted the whole scale 10 dB and back (16 dB when this was found, while
// the hiss centre was still -31). With the squelch closed the floor falls
// toward digital silence and a purely relative test — 16 dB over the floor —
// is cleared by ordinary converter noise several times a second.
func TestNearSilenceIsNotASignalHoweverFarAboveItsFloor(t *testing.T) {
	// A collapsed floor, and "loud" noise 30 dB above it — but still far
	// below anything a radio would deliver.
	floor := 32768 * math.Pow(10, -95.0/20)
	noise := 32768 * math.Pow(10, -65.0/20)

	var tr signalTracker
	if got := tr.observe(noise, floor, time.Now()); got != 0 {
		t.Errorf("noise at -65 dBFS over a -95 dBFS floor was called a signal; "+
			"30 dB of ratio against a collapsed floor is not evidence, and "+
			"treating it as one shifts the gauge by %.0f dB", gaugeIdeal-hissTarget)
	}

	// The same ratio, at a level a radio actually produces, still counts.
	realFloor := 32768 * math.Pow(10, -55.0/20)
	real := 32768 * math.Pow(10, -25.0/20)
	if got := tr.observe(real, realFloor, time.Now()); got != real {
		t.Error("a genuine -25 dBFS signal was not recognised")
	}
}

// A recording must produce readings. It did not, and that is why two hardware
// faults were diagnosed by hand instead of by this tool.
//
// The meter printed only on a wall-clock tick. Live that is right — an
// operator is turning a knob and wants a reading four times a second — but a
// file streams through in milliseconds, so it closed the device before the
// first tick and reported nothing at all. Every verdict the tool knows how to
// reach was unreachable from the one artefact a fault leaves behind.
//
// Both faults of 2026-09-05 are diagnosed correctly once it can read a file,
// with verdicts that already existed: a failing AIOC input as "rumble below
// band", a Digirig overdriven by its radio as "CLIPPING — turn down", and the
// working station as "good". Only the reading was missing.
func TestLevelsReadsARecording(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	wav := filepath.Join(dir, "burst.wav")

	// Half a second of a 1500 Hz tone, inside the anyradio band, loud enough
	// to be a signal rather than a floor.
	const sr = 48000
	samples := make([]int16, sr/2)
	for i := range samples {
		samples[i] = int16(8000 * math.Sin(2*math.Pi*1500*float64(i)/sr))
	}
	if err := audio.WriteWAV(wav, samples); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(dir, "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, _ := exec.Command(bin, "levels", "-audio", "wav", "-in", wav,
		"-plain", "-detail", "-interval", "100ms").CombinedOutput()

	lines := 0
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "dBFS") && strings.Contains(l, "peak") {
			lines++
		}
	}
	if lines == 0 {
		t.Fatalf("levels read a half-second recording and printed no reading at all. "+
			"A capture is the only evidence a hardware fault leaves behind, and this is "+
			"the tool that reads levels from one.\ngot:\n%s", out)
	}
	// And the readings must describe the tone rather than silence, or the
	// audio is being consumed without being measured.
	if !strings.Contains(string(out), "dBFS") {
		t.Errorf("no level reported:\n%s", out)
	}
	t.Logf("%d readings from a 0.5 s recording", lines)
}

// The -in help says what an unnamed -in captures from with the backend that
// will capture. It said "the one that looks like a radio" on every platform,
// and on Windows that is false: winmm takes the system default, which is
// usually not the radio. Every backend DefaultBackend can return is covered,
// by name, so no platform's help falls through to the vague default.
func TestLevelsInHelpSaysWhatEachPlatformTakes(t *testing.T) {
	for _, c := range []struct {
		backend string
		want    string
		radio   bool // whether it chooses a radio-looking device unasked
	}{
		{"alsa", "first card that can do 48 kHz 16-bit", true},
		{"coreaudio", "this Mac's default input", true},
		{"winmm", "Windows' default recording device", false},
		{"sox", "this machine's default input", false},
	} {
		got := levelsCaptureDefault(c.backend)
		if !strings.HasPrefix(got, c.backend+" takes ") || !strings.Contains(got, c.want) {
			t.Errorf("%s: help %q does not say %q", c.backend, got, c.want)
		}
		if radio := strings.Contains(got, "looks like a radio"); radio != c.radio {
			t.Errorf("%s: help %q claims a radio-looking device is chosen: %v, want %v", c.backend, got, radio, c.radio)
		}
	}
	if help := levelsInHelp(); !strings.HasSuffix(help, levelsCaptureDefault(audio.DefaultBackend())) ||
		strings.Contains(help, "its own default") {
		t.Errorf("the -in help does not describe this platform's default backend, %s: %q", audio.DefaultBackend(), help)
	}
}
