package main

import (
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// These tests synthesise waveforms rather than assert on remembered numbers,
// because the property under test is about the shape of a signal and a
// hard-coded dB figure would only restate the implementation.

// measure reduces a waveform to the two figures the meter takes of a
// reading's audio.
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

// steady is a reading of one unchanging thing, for the tests of the verdict:
// a converter peak, an in-band peak, a floor, an in-band RMS and the signal
// heard, or zero for none. It counts no samples over the clipping lines — a
// test of those sets the counts itself — and it is a reading that follows
// another like it, which is what the rumble verdict asks for. Where the peak
// stands over the floor as a signal's would, a signal arrived in it.
func steady(raw, peak, floor, rms, heard float64) reading {
	r := reading{
		n: audio.SampleRate, raw: raw, plain: peak, held: peak,
		elRaw: raw, elHeld: peak, rms: rms, floor: floor, heard: heard,
		mark: peak, ideal: hissTarget,
	}
	r.rumble = peak > 0 && dbfsOf(raw)-dbfsOf(peak) > rumbleOver
	if dbfsOf(peak)-dbfsOf(floor) > 20 {
		r.signal = peak
	}
	if heard > 0 {
		r.mark, r.ideal = heard, gaugeIdeal
	}
	return r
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

	got := steady(peak, peak, rms, rms, 0).verdict()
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

	got := steady(peak, peak, rms, rms, 0).verdict()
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

	if got := steady(peak, peak, rms, rms, 0).verdict(); faulted(got) {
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

	if got := steady(peak, peak, rms, rms, 0).verdict(); !strings.Contains(got, "too quiet") {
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
		got := steady(peak, peak, rms, rms, 0).verdict()
		if faulted(got) {
			t.Errorf("verdict for hiss at %.0f dBFS RMS (peak %.0f) = %q, want no fault: "+
				"this recording decoded 7/7 anywhere from -1 to -63 dBFS peak",
				target, 20*math.Log10(peak/32768), got)
		}
	}
}

// hissChunks feeds a channel n chunks of an idle channel at rms, peaking 10 dB
// over it as hiss does, with hiss's shape (a power ratio of 3.5, 5.4 dB: the
// recordings' idle chunks have a median of 5.2 to 5.6).
func hissChunks(c *idleChannel, n int, rms float64) {
	for range n {
		c.observe(rms, rms*3.2, rms*3.2, 3.5)
	}
}

// The floor must survive a transmission passing through, or the meter would
// re-baseline every time somebody talked and lose the one comparison that
// makes a signal report meaningful.
func TestFloorIgnoresABriefTransmission(t *testing.T) {
	const stale = int(floorStaleTime * audio.SampleRate / time.Second / levelsChunk)
	var c idleChannel
	quiet := 100.0
	hissChunks(&c, 2*stale, quiet)
	before := c.floor

	// A burst one chunk shorter than the patience, as loud as it likes.
	for range stale - 1 {
		c.observe(quiet*30, quiet*90, quiet*90, 3.5)
	}
	if c.floor > before*2 {
		t.Errorf("floor moved from %.0f to %.0f during a brief transmission; "+
			"it should describe the channel between transmissions", before, c.floor)
	}

	// ...and a transmission of any length, where it is shaped like a frame:
	// that is the one loud thing known not to be a volume turned up. A file
	// transfer's frames must not become the floor they are measured against.
	hissChunks(&c, stale, quiet)
	for range 4 * stale {
		c.observe(quiet*30, quiet*90, quiet*90, 3.5*20)
	}
	if c.floor > before*2 {
		t.Errorf("floor moved from %.0f to %.0f under %d chunks shaped like a frame",
			before, c.floor, 4*stale)
	}
}

// ...but it must NOT survive the operator turning the volume knob. This is
// the bug that printed "signal 28 dB over the floor" at an idle channel for
// half a minute after every adjustment, outranking and hiding the verdict the
// operator was turning the knob in order to read.
func TestFloorRebaselinesWhenTheLevelItselfChanges(t *testing.T) {
	const stale = int(floorStaleTime * audio.SampleRate / time.Second / levelsChunk)
	var c idleChannel
	quiet := 100.0
	hissChunks(&c, 2*stale, quiet)

	// The knob moves: a new, higher level that simply stays.
	loud := quiet * 30
	hissChunks(&c, stale, loud)
	if c.floor < loud/2 {
		t.Errorf("after %d chunks at a new level the floor is still %.0f, not near %.0f: "+
			"the meter is comparing against a radio that no longer exists",
			stale, c.floor, loud)
	}
}

// Denied microphone access on macOS yields zeros rather than an error, and a
// meter that renders that as "-inf dB, idle" invites the operator to spend an
// evening adjusting a radio that was never being listened to.
func TestVerdictNamesDigitalSilence(t *testing.T) {
	got := steady(0, 0, 0, 0, 0).verdict()
	if !strings.Contains(got, "silence") {
		t.Errorf("verdict for all-zero audio = %q, want it to name the silence", got)
	}
	if crestDB(0, 0) != "  n/a" {
		t.Errorf("crest factor of silence = %q, want n/a rather than a number", crestDB(0, 0))
	}
}

// Clipping outranks everything: the samples are already destroyed, and a
// clipped waveform's crest factor is meaningless.
//
// What counts as clipping is a millisecond of samples over the line, so the
// reading is handed the square wave's count of them and not only its peak:
// one or two samples at the rail are what a radio's receive mute ends on (see
// TestAPopIsNotClipping).
func TestVerdictReportsClippingFirst(t *testing.T) {
	sq := make([]float64, 48000)
	over := 0
	for i := range sq {
		if i%2 == 0 {
			sq[i] = 32767
		} else {
			sq[i] = -32767
		}
		if math.Abs(sq[i]) > clipLine {
			over++
		}
	}
	peak, rms := measure(sq)
	r := steady(peak, peak, rms, rms, 0)
	r.clipped, r.hot = over, over
	if got := r.verdict(); !strings.Contains(got, "CLIPPING") {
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

	got := steady(raw, inBand, inBand, inBand, 0).verdict()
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
	if got := steady(peak, peak, rms, rms, 0).verdict(); strings.Contains(got, "rumble") {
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

	// A millisecond of the converter's samples over -6 dBFS; the band holds
	// none.
	r := steady(raw, inBand, inBand, inBand, 0)
	r.hot = radio.ClickSamples
	got := r.verdict()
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
	quiet := steady(peak, peak, rms, rms, 0).verdict()
	if faulted(quiet) || !strings.Contains(quiet, "far station") {
		t.Errorf("with only hiss seen the verdict was %q; it must send the "+
			"operator on to the far station's signal, not fault the hiss or "+
			"let them believe the job is finished", quiet)
	}

	// A signal arrived at -1 dBFS, nearly full scale.
	hot := steady(peak, peak, rms, rms, 32768*math.Pow(10, -1.0/20)).verdict()
	if !strings.Contains(hot, "turn down") {
		t.Errorf("a signal peaking at -1 dBFS drew %q, while the hiss it was set "+
			"against looks perfectly fine", hot)
	}

	// ...and one that landed where it should.
	good := steady(peak, peak, rms, rms, 32768*math.Pow(10, -15.0/20)).verdict()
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
	var c idleChannel
	for i := range 100 {
		if kind, _ := c.observe(rms, peak, peak, 3.5); kind == chunkSignal {
			t.Fatalf("chunk %d: hiss was mistaken for a signal against itself", i)
		}
	}
	// 20 dB over, in RMS and in peak, and it stays for a second chunk.
	c.observe(rms*10, peak*10, peak*10, 3.5)
	if kind, got := c.observe(rms*10, peak*10, peak*10, 3.5); kind != chunkSignal || got != peak*10 {
		t.Errorf("a signal 20 dB over the floor was not recognised: kind %d, peak %.0f", kind, got)
	}
}

// The marker follows the knob in BOTH directions, immediately. This is the
// contract the meter's first operator found broken: the old code reported the
// loudest peak of the last minute, so a volume turned down kept reading its
// stale maximum for up to sixty seconds while the operator kept turning.
func TestTheMarkerFollowsTheKnobDown(t *testing.T) {
	loud := 32768 * math.Pow(10, -10.0/20)
	quieter := 32768 * math.Pow(10, -25.0/20) // knob turned down, still signal
	var tr signalTracker
	now := time.Now()
	if tr.observe(loud, now) != loud {
		t.Fatal("the loud signal was not marked")
	}
	if got := tr.observe(quieter, now.Add(250*time.Millisecond)); got != quieter {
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
	loud := 32768 * math.Pow(10, -15.0/20)
	var tr signalTracker
	now := time.Now()
	tr.observe(loud, now)
	if got := tr.observe(0, now.Add(time.Second)); got != loud {
		t.Errorf("one second after the burst the marker reads %v, want the "+
			"burst held", got)
	}
	if got := tr.observe(0, now.Add(signalHold+time.Second)); got != 0 {
		t.Errorf("%v after the burst the marker still reads %v; the hold "+
			"never releases", signalHold+time.Second, got)
	}
}

// A signal near the rail is told to turn down in the reading it arrives in.
// How far it stands over the floor is true as well and helps nobody: with
// clipping now a count, a signal peaking a little over -6 dBFS puts a
// millisecond of samples over neither line (the frames of 2026-11-05,
// amplified, first put one over -6 dBFS at peaks of -4.5 to -3.3), and
// "signal 37 dB over floor" was all it drew until it had ended and was held.
func TestAHotSignalIsToldToTurnDownAtOnce(t *testing.T) {
	db := func(d float64) float64 { return 32768 * math.Pow(10, d/20) }
	arriving := steady(db(-3), db(-3), db(-40), db(-13), db(-3))
	if arriving.signal == 0 {
		t.Fatal("the reading is not of a signal arriving, which is what it is here for")
	}
	if got := arriving.verdict(); !strings.Contains(got, "turn down") {
		t.Errorf("a signal arriving at -3 dBFS drew %q", got)
	}
}

// A closed squelch used to read as "too quiet — turn up", which sent the
// operator hunting a volume problem that did not exist. The quiet verdicts
// now name the squelch and the workflow.
func TestQuietVerdictsNameTheClosedSquelch(t *testing.T) {
	sigma := 32768 * math.Pow(10, -70.0/20)
	peak, rms := measure(noise(48000, sigma, 3))
	v := steady(peak, peak, rms, rms, 0).verdict()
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
	db := func(d float64) float64 { return 32768 * math.Pow(10, d/20) }

	// Every verdict the switch can produce, driven through the real renderer,
	// at the widest its numbers get. Each case names the verdict it is there
	// for: a case that falls into another branch measures the wrong line, and
	// three of the eleven that were here once did.
	floor := db(-60)
	for _, c := range []struct {
		name string
		r    reading
		want string
	}{
		{"digital silence", steady(0, 0, 0, 0, 0), "silence — wrong device?"},
		{"clipping", func() reading {
			r := steady(32768, 32768, floor, 20000, 0)
			r.clipped, r.hot = radio.ClickSamples, radio.ClickSamples
			return r
		}(), "CLIPPING — turn down"},
		{"near clipping", func() reading {
			r := steady(db(-3), db(-3), floor, 9000, 0)
			r.hot = radio.ClickSamples
			return r
		}(), "near clipping — back off"},
		{"rumble", steady(db(-5), db(-104.6), db(-110), db(-112), 0), "rumble below band 100 dB"},
		{"nothing in the band", steady(1, 0, 0, 0, 0), "nothing in the band"},
		{"a tone", steady(db(-50), db(-50), db(-53), db(-53), 0), "a tone — open the squelch"},
		{"signal too hot", steady(3000, 3000, floor, 900, db(-5.4)), "-5 dBFS — turn down 10 dB"},
		{"signal over floor", steady(db(-10), db(-10), db(-110), 3000, 0), "signal 100 dB over floor"},
		{"signal too quiet", steady(300, 300, 100, 90, db(-99.6)), "-100 dBFS — turn up 85 dB"},
		{"signal good", steady(3000, 3000, 1000, 900, db(-44.6)), "good — -45 dBFS"},
		// The receiver quieted by more than the two digits there is room for.
		{"hiss down", func() reading {
			r := steady(db(-20), db(-20), db(-5), db(-30), 0)
			r.last, r.lastRMS = chunkQuiet, db(-130)
			return r
		}(), "hiss down 99 dB — carrier?"},
		// Crest factor about 10 dB and a floor within 20 dB of the peak, or
		// these fall through to the tone and signal-over-floor branches and
		// the verdicts named here are never rendered at all.
		{"hiss only", steady(db(-50), db(-50), db(-68), db(-60), 0), "hiss — key the far station"},
		{"quiet", steady(db(-65), db(-65), db(-80), db(-75), 0), "quiet — squelch closed?"},
		{"too quiet", steady(db(-80), db(-80), db(-95), db(-90), 0), "too quiet — squelch?"},
	} {
		if got := c.r.verdict(); got != c.want {
			t.Errorf("%s: the reading renders %q, not the verdict this case is for, %q", c.name, got, c.want)
		}
		line := c.r.line(false)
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
	db := func(d float64) float64 { return 32768 * math.Pow(10, d/20) }
	// two chunks running, which is what a signal takes
	twice := func(c *idleChannel, rms, peak float64) (chunkKind, float64) {
		c.observe(rms, peak, peak, 3.5)
		return c.observe(rms, peak, peak, 3.5)
	}

	// A collapsed floor, and "loud" noise 30 dB above it — but still far
	// below anything a radio would deliver.
	var closed idleChannel
	hissChunks(&closed, 100, db(-95))
	if kind, _ := twice(&closed, db(-75), db(-65)); kind == chunkSignal {
		t.Errorf("noise at -65 dBFS over a -95 dBFS floor was called a signal; "+
			"30 dB of ratio against a collapsed floor is not evidence, and "+
			"treating it as one shifts the gauge by %.0f dB", gaugeIdeal-hissTarget)
	}

	// The same ratio, at a level a radio actually produces, still counts.
	var open idleChannel
	hissChunks(&open, 100, db(-55))
	if kind, got := twice(&open, db(-35), db(-25)); kind != chunkSignal || got != db(-25) {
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

	// Standard output alone: the banner on standard error holds both of the
	// words a reading is told by, and with it counted this test passed on a
	// meter that printed no reading at all.
	out, err := exec.Command(buildSterna(t), "levels", "-audio", "wav", "-in", wav,
		"-plain", "-detail", "-interval", "100ms").Output()
	if err != nil {
		t.Fatalf("levels: %v", err)
	}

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

// ---------------------------------------------------------------------------
// The meter against a far station's keyup.
//
// What follows drives the meter itself — audio in, readings out — on scenes
// built to the levels the two bench stations recorded, and then on the
// recordings.
// ---------------------------------------------------------------------------

// The Digirig bench station on 2026-11-05, as this meter measures
// debug/levels-digirig-keyups-20261105.wav chunk by chunk: idle hiss at an
// in-band RMS of -25.5 dBFS (median of 245 chunks), a far carrier taking it
// down by 29.7 dB (median of 41), and the far station's frames at -37.7 over
// a frame's length (-37.8 where a chunk is all frame, the median of eight) —
// 12 dB UNDER the hiss they replace.
const (
	hissDB    = -25.5
	carrierDB = 30.0
	frameDB   = -37.7
)

// The same station on 2026-09-28, the far station driving its transmitter
// lightly (the two debug/ofdm-first-keyup-over-hiss recordings): hiss at
// -30.2 dBFS, the carrier taking it down the same 30 dB, and frames at -51.9
// — 21.7 dB under the hiss and only 9 over what the carrier leaves of it,
// peaking at -41 dBFS, 4 dB clear of the meter's absolute bar. It is the
// thinnest a frame the meter made out stood from hiss while it asked for 6
// dB: 6.1 to 8.1 dB over the idle shape. It asks for 3 now, and of the frames
// of 2026-11-02, which stood 1.5 to 4.2 dB over it, makes out those that
// reach that (see shapeStep).
const (
	weakHissDB  = -30.2
	weakFrameDB = -51.9
)

// air synthesises the audio a receiver hands the sound card, a piece at a
// time, in int16 units.
type air struct {
	x      []float64
	rng    *rand.Rand
	y1, y2 float64 // the receiver's audio response; see noise
	// Things laid over the audio once it is all there: a thump and a pop's
	// step ride on whatever follows them.
	add []overlay
	fix []struct {
		at int
		v  float64
	}
	framePeak float64 // the last frame's loudest sample
}

type overlay struct {
	at int
	w  []float64
}

func newAir(seed int64) *air { return &air{rng: rand.New(rand.NewSource(seed))} }

// noise is one sample of receiver noise at unit gain.
//
// Not white. A receiver's hiss reaches the sound card through its audio
// stages, and what the meter keys on is how the hiss divides between the band
// and the noise band: in-band power over noise-band power is 3.8 to 7.3 dB
// over the idle hiss of the five 2026 recordings, median 5.2 to 5.6. White
// noise has 20 dB there — more than a frame — and a meter tested on it is
// tested on a radio that does not exist. Two one-pole lowpasses at 900 and
// 1500 Hz give 4.2 to 7.5, median 5.6; TestTheSyntheticAirIsShapedLikeARadios
// holds them to it.
func (a *air) noise() float64 {
	a.y1 += hissPole1 * (a.rng.NormFloat64() - a.y1)
	a.y2 += hissPole2 * (a.y1 - a.y2)
	return a.y2
}

var (
	hissPole1 = 1 - math.Exp(-2*math.Pi*900/audio.SampleRate)
	hissPole2 = 1 - math.Exp(-2*math.Pi*1500/audio.SampleRate)
)

// hissUnit is the in-band RMS of noise at unit gain, measured through the
// meter's own receive filter, so a level asked for is the level the meter
// reads.
var hissUnit = sync.OnceValue(func() float64 {
	a, band := newAir(99), ofdm.NewReceiveFilter(ofdm.AnyRadio)
	var sumSq float64
	const n = 20 * audio.SampleRate
	for range n {
		v := band.Step(a.noise())
		sumSq += v * v
	}
	return math.Sqrt(sumSq / n)
})

func amplitude(dbfs float64) float64 { return 32768 * math.Pow(10, dbfs/20) }

// hiss appends receiver noise at an in-band RMS of rms dBFS: idle hiss, or
// what a far carrier leaves of it.
func (a *air) hiss(sec, rms float64) *air {
	g := amplitude(rms) / hissUnit()
	for range int(sec * audio.SampleRate) {
		a.x = append(a.x, g*a.noise())
	}
	return a
}

// frame appends a burst of the default profile's 36 carriers, 1031 to 2672 Hz
// at random phase, at an in-band RMS of rms dBFS, over what the carrier under
// it leaves of the hiss. The phases stay put for the burst, so it peaks at
// one level from end to end and a test can say what the meter should read.
func (a *air) frame(sec, rms, residue float64) *air {
	const carriers, spacing = 36, 48000.0 / 1024
	amp := amplitude(rms) / math.Sqrt(carriers/2.0)
	g := amplitude(residue) / hissUnit()
	phase := make([]float64, carriers)
	for k := range phase {
		phase[k] = 2 * math.Pi * a.rng.Float64()
	}
	n := int(sec * audio.SampleRate)
	a.framePeak = 0
	for i := range n {
		var v float64
		for k := range phase {
			v += math.Sin(2*math.Pi*float64(22+k)*spacing*float64(i)/audio.SampleRate + phase[k])
		}
		// The burst's own 4 ms raised-cosine edges.
		edge := 1.0
		if d := min(i, n-1-i); d < 192 {
			edge = (1 - math.Cos(math.Pi*float64(d)/192)) / 2
		}
		v = amp*edge*v + g*a.noise()
		a.framePeak = math.Max(a.framePeak, math.Abs(v))
		a.x = append(a.x, v)
	}
	return a
}

// mute appends a radio's dead output: the converter's own noise, a count or
// so.
func (a *air) mute(sec float64) *air {
	for range int(sec * audio.SampleRate) {
		a.x = append(a.x, []float64{-1, 0, 0, 1, 1, 2}[a.rng.Intn(6)])
	}
	return a
}

// thump lays the Digirig station's unkey thump over what follows: when the
// far carrier drops, the radio's output steps to about -12000 counts
// (-8.8 to -8.6 dBFS) inside 2 ms, is back through zero at 36 ms, overshoots
// by some 600 counts and decays with a 170 ms time constant. Low-frequency,
// and at the converter the loudest thing in the recording but for the pop.
func (a *air) thump() *air {
	w := make([]float64, audio.SampleRate*9/10)
	for i := range w {
		switch t := float64(i) / audio.SampleRate; {
		case t < 0.0017:
			w[i] = -12000 * (1 - math.Cos(math.Pi*t/0.0017)) / 2
		case t < 0.036:
			w[i] = -12000 * math.Cos(math.Pi/2*(t-0.0017)/(0.036-0.0017))
		default:
			u := t - 0.036
			w[i] = 590 * (1 - math.Exp(-u/0.008)) * math.Exp(-u/0.170)
		}
	}
	a.add = append(a.add, overlay{len(a.x), w})
	return a
}

// pop appends what that radio's receive mute ends on: a sample at the rail —
// these four are from the recording — and a step of some 8700 counts under
// the returning hiss, gone in tens of milliseconds.
func (a *air) pop() *air {
	a.x = append(a.x, 1223, -4470, 32767, -26654)
	w := make([]float64, audio.SampleRate/10)
	for i := range w {
		w[i] = 8700 * math.Exp(-float64(i)/(0.012*audio.SampleRate))
	}
	a.add = append(a.add, overlay{len(a.x), w})
	return a
}

// unkey appends the far station unkeying as the Digirig station's radio
// renders it: the thump, 0.9 s of dead output (0.84 to 0.91 s measured), and
// the pop.
func (a *air) unkey() *air { return a.thump().mute(0.9).pop() }

// rail puts n samples at level counts into the audio already there, every
// 20th sample from at: the tops of something too hot for the converter.
func (a *air) rail(at, n int, level float64) *air {
	for i := range n {
		a.fix = append(a.fix, struct {
			at int
			v  float64
		}{at + 20*i, level})
	}
	return a
}

// samples is the audio as the converter delivers it.
func (a *air) samples() []int16 {
	x := slices.Clone(a.x)
	for _, o := range a.add {
		for i, v := range o.w {
			if o.at+i < len(x) {
				x[o.at+i] += v
			}
		}
	}
	for _, f := range a.fix {
		x[f.at] = f.v
	}
	out := make([]int16, len(x))
	for i, v := range x {
		out[i] = int16(math.Round(min(max(v, -32768), 32767)))
	}
	return out
}

// readAll runs audio through the meter the way cmdLevels runs a recording,
// and returns every reading.
func readAll(pcm []int16, every time.Duration) []reading {
	m := newMeter(every)
	var rs []reading
	for off := 0; off < len(pcm); off += levelsChunk {
		rs = append(rs, m.add(pcm[off:min(len(pcm), off+levelsChunk)])...)
	}
	if rd, ok := m.end(); ok {
		rs = append(rs, rd)
	}
	return rs
}

// covering is the index of the reading that holds the audio at sec seconds.
func covering(rs []reading, sec float64) int {
	n := 0
	for i, r := range rs {
		if n += r.n; float64(n) > sec*audio.SampleRate {
			return i
		}
	}
	return len(rs) - 1
}

// The scenes above are only worth testing on if the meter measures them as it
// measures a radio. This holds the synthetic hiss, carrier and frame to what
// the recordings show in the two figures the meter tells them apart by.
func TestTheSyntheticAirIsShapedLikeARadios(t *testing.T) {
	shapes := func(pcm []int16) (lo, median, hi float64) {
		band, nb := ofdm.NewReceiveFilter(ofdm.AnyRadio), radio.NoiseBandOf(ofdm.AnyRadio, audio.SampleRate)
		var got []float64
		for off := 0; off+levelsChunk <= len(pcm); off += levelsChunk {
			var sumSq float64
			for _, s := range pcm[off : off+levelsChunk] {
				v := band.Step(float64(s))
				sumSq += v * v
			}
			p := nb.Power(pcm[off:off+levelsChunk]) * 32768 * 32768
			if off > 0 { // the first chunk is the filters settling
				got = append(got, 10*math.Log10(sumSq/levelsChunk/p))
			}
		}
		slices.Sort(got)
		return got[0], got[len(got)/2], got[len(got)-1]
	}
	// Idle hiss in the recordings, before the first keyup of each: 3.8 to
	// 7.3 dB, median 5.2 to 5.6.
	if lo, med, hi := shapes(newAir(1).hiss(30, hissDB).samples()); med < 5.0 || med > 6.0 || lo < 3.5 || hi > 8.0 {
		t.Errorf("synthetic hiss has a shape of %.1f to %.1f dB, median %.1f; a radio's is 3.8 to 7.3, median 5.2 to 5.6", lo, hi, med)
	}
	// A carrier's residue has hiss's shape: medians of 4.2 to 5.8.
	if _, med, _ := shapes(newAir(2).hiss(30, hissDB-carrierDB).samples()); med < 4.0 || med > 6.0 {
		t.Errorf("the synthetic carrier's residue has a median shape of %.1f dB; a radio's is 4.2 to 5.8", med)
	}
	// Chunks that are all frame: 17.8 to 18.9 dB at the Digirig station on
	// 2026-11-05 (16.9 where a frame fills half the chunk), 15.2 to 16.0 at
	// the AIOC one on 2026-09-28. The synthetic
	// frame is a decibel cleaner than the cleanest of those, and is let be:
	// what would move it is a guess at what else a transmitter sends.
	if lo, med, hi := shapes(newAir(3).frame(3, frameDB, hissDB-carrierDB).samples()); lo < 15 || hi > 20.5 {
		t.Errorf("a synthetic frame has a shape of %.1f to %.1f dB, median %.1f; the recorded ones 15.2 to 18.9", lo, hi, med)
	}
	// The weakly driven frames of 2026-09-28: 13.1 to 13.8 dB where they fill a
	// chunk, 11.8 at the least in a chunk the meter made out.
	if lo, med, hi := shapes(newAir(4).frame(3, weakFrameDB, weakHissDB-carrierDB).samples()); lo < 11.5 || hi > 15 {
		t.Errorf("a weak synthetic frame has a shape of %.1f to %.1f dB, median %.1f; the recorded ones 11.8 to 13.8", lo, hi, med)
	}
}

// keyups is a station's idle hiss and then n far keyups with nothing sent on
// them, as the Digirig station hears each: the hiss gives way to a quieted
// carrier for 0.8 s, the radio thumps, mutes and pops, and the hiss is back
// for a second.
func keyups(seed int64, n int) *air {
	a := newAir(seed).hiss(3, hissDB)
	for range n {
		a.hiss(0.8, hissDB-carrierDB).unkey().hiss(1.1, hissDB)
	}
	return a.hiss(3, hissDB)
}

// The first of the two faults reported from the air on 2026-11-05: at the
// Digirig station every keyup of the far station read once as "CLIPPING —
// turn down", with the marker at 0 dBFS.
//
// The samples are real, and they are not the signal. That radio mutes its
// receiver for 0.84 to 0.91 s after a far carrier drops and comes back on one
// or two samples at the rail; the far station's frames peaked at -28 dBFS.
// One sample over -1 dBFS was the whole test for clipping, and the loudest
// in-band sample was the marker, so the meter told the operator to turn down
// a signal 27 dB clear of the converter.
func TestAPopIsNotClipping(t *testing.T) {
	pcm := newAir(1).hiss(6, hissDB).mute(0.9).pop().hiss(6, hissDB).samples()
	// The interval the meter runs at and the one the documented command for
	// a recording gives it. At a second the gauge remembers two readings and
	// marks the louder, so the pop's own reading is where it would show.
	for _, every := range []time.Duration{250 * time.Millisecond, time.Second} {
		rs := readAll(pcm, every)
		popped := rs[covering(rs, 6.9)]
		if dbfsOf(popped.raw) < -1 {
			t.Fatalf("the reading with the pop peaks at %.1f dBFS at the converter; this test needs it at the rail", dbfsOf(popped.raw))
		}
		hissPeak := 0.0
		for _, r := range rs[:covering(rs, 5.9)] {
			hissPeak = math.Max(hissPeak, r.plain)
		}
		for i, r := range rs {
			for _, bad := range []string{"CLIPPING", "clipping", "turn"} {
				if v := r.verdict(); strings.Contains(v, bad) {
					t.Errorf("-interval %v, reading %d: %q, over hiss with one sample at the rail in it", every, i, v)
				}
			}
			if dbfsOf(r.mark) > dbfsOf(hissPeak)+3 {
				t.Errorf("-interval %v, reading %d: the marker reads %.1f dBFS; the hiss peaks at %.1f and nothing louder was held",
					every, i, dbfsOf(r.mark), dbfsOf(hissPeak))
			}
		}
	}
}

// ...and clipping that is clipping is still said at once, in the reading it
// happens in and in no other, whatever the meter makes of the audio around
// it: hiss, a receiver just quieted, or a far station's frame arriving hot
// enough to flatten. A millisecond of samples over the line is all it waits
// for.
func TestClippingIsSaidInTheReadingItHappensIn(t *testing.T) {
	railed := func(before func(a *air) *air) []int16 {
		a := before(newAir(2).hiss(3, hissDB))
		at := len(a.x)
		return a.hiss(3, hissDB).rail(at+100, radio.ClickSamples, 32767).samples()
	}
	for _, c := range []struct {
		name string
		pcm  []int16
	}{
		{"in hiss", railed(func(a *air) *air { return a })},
		{"after a quieted receiver", railed(func(a *air) *air { return a.hiss(0.4, hissDB-carrierDB) })},
		{"a frame that flattens", newAir(2).hiss(3, hissDB).hiss(0.4, hissDB-carrierDB).
			frame(0.3, -6, hissDB-carrierDB).hiss(0.3, hissDB-carrierDB).hiss(3, hissDB).samples()},
	} {
		at, said := 0, 0
		for i, r := range readAll(c.pcm, 250*time.Millisecond) {
			over := 0
			for _, s := range c.pcm[at : at+r.n] {
				if math.Abs(float64(s)) > clipLine {
					over++
				}
			}
			at += r.n
			got := strings.Contains(r.verdict(), "CLIPPING")
			if got != (over >= radio.ClickSamples) {
				t.Errorf("%s: reading %d says %q and holds %d samples over -1 dBFS", c.name, i, r.verdict(), over)
			}
			if got {
				said++
			}
		}
		if said == 0 {
			t.Errorf("%s: no reading said CLIPPING, and this scene clips", c.name)
		}
	}
}

// The line between a click and clipping is a millisecond of samples in one
// reading, at either level: 47 are not, 48 are.
func TestClippingTakesAMillisecondNotASample(t *testing.T) {
	for _, c := range []struct {
		n     int
		level float64
		want  string // "" for neither verdict
	}{
		{radio.ClickSamples - 1, 30000, ""},
		{radio.ClickSamples, 30000, "CLIPPING — turn down"},
		{radio.ClickSamples - 1, 17000, ""},
		{radio.ClickSamples, 17000, "near clipping — back off"},
		// ...and where the two lines are: a millisecond at -2 dBFS is over
		// the lower and not the upper, and at -7 over neither.
		{radio.ClickSamples, amplitude(-2), "near clipping — back off"},
		{radio.ClickSamples, amplitude(-7), ""},
	} {
		a := newAir(3).hiss(3, hissDB)
		at := len(a.x)
		rs := readAll(a.hiss(3, hissDB).rail(at+100, c.n, c.level).samples(), 250*time.Millisecond)
		got := rs[covering(rs, float64(at+100)/audio.SampleRate)].verdict()
		if c.want == "" && strings.Contains(strings.ToLower(got), "clipping") || c.want != "" && got != c.want {
			t.Errorf("%d samples at %.1f dBFS in one reading: %q, want %q", c.n, dbfsOf(c.level), got, c.want)
		}
	}
}

// The second fault reported from the air: the floor fell onto the quieted
// receiver, and from then on the hiss coming back was the loudest thing
// heard and was reported as the signal.
//
// On the Digirig station's recording the old floor went from -25.5 dBFS to
// -90.7 in eight keyups — past the carrier to the radio's receive mute — and
// 47 of 128 readings said "signal N dB over floor", most of them of hiss.
func TestTheFloorStaysOnTheHissThroughAKeyup(t *testing.T) {
	a := keyups(4, 4)
	rs := readAll(a.samples(), 250*time.Millisecond)
	for i, r := range rs {
		if d := dbfsOf(r.floor) - hissDB; math.Abs(d) > 1 {
			t.Errorf("reading %d: floor %.1f dBFS, %.1f dB from the hiss it was learned on", i, dbfsOf(r.floor), d)
		}
		// Nothing was sent on any of the four carriers.
		if v := r.verdict(); r.heard > 0 || strings.Contains(v, "signal") || strings.Contains(v, "good") {
			t.Errorf("reading %d: %q, heard %.1f dBFS; no frame was sent", i, v, dbfsOf(r.heard))
		}
	}
	// The first reading that is all hiss again after the last keyup.
	back := rs[covering(rs, float64(len(a.x))/audio.SampleRate-2.5)]
	if v := back.verdict(); !strings.HasPrefix(v, "hiss —") {
		t.Errorf("the hiss after the last keyup reads %q", v)
	}
}

// A far carrier with nothing on it is named, and that is all. It is not a
// fault and not a level; the number is how far the hiss went down, taken
// where the reading ends, so the reading the carrier arrives in says the same
// as the ones after it.
func TestAQuietedCarrierIsNamedNotJudged(t *testing.T) {
	// 3.1 s, so the carrier arrives a chunk into a reading.
	pcm := newAir(5).hiss(3.1, hissDB).hiss(2, hissDB-carrierDB).hiss(2, hissDB).samples()
	rs := readAll(pcm, 250*time.Millisecond)
	down := regexp.MustCompile(`^hiss down (29|30|31) dB — carrier\?$`)
	first, last := covering(rs, 3.15), covering(rs, 5.05)
	if rs[first].n != 3*levelsChunk || first != covering(rs, 3.05) {
		t.Fatalf("reading %d does not hold both hiss and carrier, which is what it is here for", first)
	}
	for i := first; i <= last; i++ {
		v := rs[i].verdict()
		if !down.MatchString(v) {
			t.Errorf("reading %d, under a carrier %.0f dB down: %q", i, carrierDB, v)
		}
		if faulted(v) {
			t.Errorf("reading %d: %q faults a far station for keying", i, v)
		}
	}
}

// The other half of the second fault: until the floor had fallen, the frames
// themselves read "hiss". They arrive UNDER the hiss — 12 dB under at the
// Digirig station on 2026-11-05, 22 on 2026-09-28 — so no test of level
// finds them. Their shape does, wherever the frame falls against the meter's
// chunks.
//
// The frames of 2026-11-05 were 179 ms, and one that long, or the 130.5 ms of
// the shortest frame there is, is heard wherever it falls. The weak frames of
// 2026-09-28 were 310 ms; TestAWeakFrameIsHeardFromAQuarterSecond says what
// becomes of a shorter one.
func TestAFrameUnderTheHissIsTheSignal(t *testing.T) {
	for _, c := range []struct {
		name             string
		hiss, frame, sec float64
		within           float64 // dB of the frame's own peak
	}{
		{"2026-11-05", hissDB, frameDB, 0.1305, 1.5},
		{"2026-11-05", hissDB, frameDB, 0.18, 1.5},
		// What the carrier leaves of the hiss is only 9 dB under this one,
		// and its peaks come and go with it.
		{"2026-09-28, a weak frame", weakHissDB, weakFrameDB, 0.31, 3},
	} {
		for _, lead := range []float64{3, 3.025, 3.05, 3.075} {
			a := newAir(6).hiss(lead, c.hiss).hiss(0.4, c.hiss-carrierDB).
				frame(c.sec, c.frame, c.hiss-carrierDB).hiss(0.3, c.hiss-carrierDB).hiss(2, c.hiss)
			frame := dbfsOf(a.framePeak)
			found := false
			for _, r := range readAll(a.samples(), 250*time.Millisecond) {
				if r.heard == 0 {
					continue
				}
				found = true
				if d := dbfsOf(r.heard) - frame; math.Abs(d) > c.within {
					t.Errorf("%s, frame %.3f s in: heard at %.1f dBFS, the frame peaks at %.1f", c.name, lead+0.4, dbfsOf(r.heard), frame)
				}
				if v := r.verdict(); !strings.HasPrefix(v, "good — ") {
					t.Errorf("%s, frame %.3f s in: %q for a frame peaking at %.1f dBFS", c.name, lead+0.4, v, frame)
				}
				if r.ideal != gaugeIdeal || r.mark != r.heard {
					t.Errorf("%s, frame %.3f s in: the gauge marks %.1f dBFS on a centre of %.0f; a signal is marked at its own level, on the signal's scale",
						c.name, lead+0.4, dbfsOf(r.mark), r.ideal)
				}
			}
			if !found {
				t.Errorf("%s, frame %.3f s in: no reading heard it, %.1f dB under the hiss", c.name, lead+0.4, c.hiss-c.frame)
			}
		}
	}
}

// With its shape so little over the hiss's, a weakly driven frame is a signal
// only in a chunk it nearly fills, and a signal takes two chunks. From a
// quarter of a second it has them wherever it falls. Shorter, it depends on
// where: synthesised at the levels of 2026-09-28, a 130.5 ms frame was heard
// at 90 of 100 placements against the meter's chunks (and a 180 ms one at
// every one; 29 and 74 while the shape had to stand 6 dB over the hiss's),
// and the rest read as their carrier and nothing more. That is the meter
// saying less than there is, never something else, and it is not fixed here;
// -v measures the two counts again.
func TestAWeakFrameIsHeardFromAQuarterSecond(t *testing.T) {
	// A frame sec long, at every 5 ms of a chunk, in seeds different hisses.
	heard := func(sec float64, seeds int64) (n int) {
		for seed := int64(1); seed <= seeds; seed++ {
			for ms := 0; ms < 100; ms += 5 {
				a := newAir(seed).hiss(3+float64(ms)/1000, weakHissDB).hiss(0.4, weakHissDB-carrierDB).
					frame(sec, weakFrameDB, weakHissDB-carrierDB).hiss(0.3, weakHissDB-carrierDB).hiss(2, weakHissDB)
				if slices.ContainsFunc(readAll(a.samples(), 250*time.Millisecond), func(r reading) bool { return r.heard > 0 }) {
					n++
				}
			}
		}
		return n
	}
	if n := heard(0.25, 2); n != 40 {
		t.Errorf("a weak frame of 250 ms was heard at %d of 40 placements against the meter's chunks", n)
	}
	if testing.Verbose() {
		for _, sec := range []float64{0.18, 0.1305} {
			t.Logf("a weak frame of %.1f ms: heard at %d of 100 placements", 1000*sec, heard(sec, 5))
		}
	}
}

// Hiss is never a signal, at any volume and through the volume being turned.
// The old meter asked only for a peak 16 dB over the floor, and hiss turned
// up 8 dB is that.
func TestHissIsNeverASignal(t *testing.T) {
	a := newAir(7).hiss(15, hissDB-10).hiss(15, hissDB-2).hiss(15, hissDB-10).hiss(15, hissDB-7)
	for i, r := range readAll(a.samples(), 250*time.Millisecond) {
		if v := r.verdict(); r.heard > 0 || strings.Contains(v, "signal") || strings.Contains(v, "good") {
			t.Errorf("reading %d: %q, heard %.1f dBFS, and there is only hiss", i, v, dbfsOf(r.heard))
		}
	}
}

// One chunk is not a signal; two running are. A pop, a thump and a keying
// edge are all one chunk long, and the shortest frame lies across two.
func TestASignalIsTwoChunksRunning(t *testing.T) {
	var c idleChannel
	hissChunks(&c, 20, 100)
	loud := func(peak float64) (chunkKind, float64) { return c.observe(1000, peak, peak, 3.5) }

	if kind, _ := loud(3000); kind == chunkSignal {
		t.Error("one loud chunk between chunks of hiss was a signal")
	}
	hissChunks(&c, 1, 100)
	if kind, _ := loud(5000); kind == chunkSignal {
		t.Error("one loud chunk after hiss was a signal: the chunk before the hiss was counted")
	}
	// The second speaks for the first as well, which was the louder.
	if kind, peak := loud(3000); kind != chunkSignal || peak != 5000 {
		t.Errorf("two loud chunks running: kind %d, peak %.0f; want a signal at the louder chunk's 5000", kind, peak)
	}
	if kind, peak := loud(2000); kind != chunkSignal || peak != 2000 {
		t.Errorf("a third: kind %d, peak %.0f; want a signal at its own 2000", kind, peak)
	}
}

// A volume turned down looks, for as long as it takes to tell, exactly like a
// far carrier: the hiss is down and nothing has replaced it. So it is asked
// about for five seconds, with the number and the gauge following the knob
// meanwhile, and then it is the hiss.
func TestAVolumeTurnedDownIsTheNewHissAfterFiveSeconds(t *testing.T) {
	const turned = 14.0
	pcm := newAir(9).hiss(6, hissDB).hiss(12, hissDB-turned).samples()
	rs := readAll(pcm, 250*time.Millisecond)
	down := regexp.MustCompile(`^hiss down (13|14|15) dB — carrier\?$`)
	for i := covering(rs, 6.05); i <= covering(rs, 10.75); i++ {
		if v := rs[i].verdict(); !down.MatchString(v) {
			t.Errorf("reading %d, %.0f dB down for under five seconds: %q", i, turned, v)
		}
	}
	// Once the gauge's two seconds have turned over it marks the new level.
	for i := covering(rs, 6.05+gaugeSpanTime.Seconds()+0.3); i < len(rs); i++ {
		if d := dbfsOf(rs[i].mark) - dbfsOf(rs[i].held); math.Abs(d) > 2 {
			t.Errorf("reading %d: the marker reads %.1f dBFS and the hiss now peaks at %.1f", i, dbfsOf(rs[i].mark), dbfsOf(rs[i].held))
		}
	}
	for i := covering(rs, 11.35); i < len(rs); i++ {
		if v := rs[i].verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, more than five seconds after the volume was turned: %q", i, v)
		}
		if d := dbfsOf(rs[i].floor) - (hissDB - turned); math.Abs(d) > 1 {
			t.Errorf("reading %d: floor %.1f dBFS, %.1f dB from the new hiss", i, dbfsOf(rs[i].floor), d)
		}
	}
}

// ...and so a carrier that lasts longer than five seconds is taken for a
// volume turned down, which the level cannot tell it from. What must not
// follow is the old fault by another road: the hiss coming back 30 dB over an
// adopted floor and reading as a signal. The floor that was left is
// remembered, and the hiss is recognised by it.
func TestALongCarrierGivesTheHissBack(t *testing.T) {
	pcm := newAir(10).hiss(6, hissDB).hiss(8, hissDB-carrierDB).hiss(6, hissDB).samples()
	rs := readAll(pcm, 250*time.Millisecond)
	for i := covering(rs, 14.35); i < len(rs); i++ {
		if v := rs[i].verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, hiss after an 8 s carrier: %q", i, v)
		}
		if d := dbfsOf(rs[i].floor) - hissDB; math.Abs(d) > 1 {
			t.Errorf("reading %d: floor %.1f dBFS, %.1f dB from the hiss that came back", i, dbfsOf(rs[i].floor), d)
		}
	}
	for i, r := range rs {
		if r.heard > 0 {
			t.Errorf("reading %d: heard a signal at %.1f dBFS; nothing was sent", i, dbfsOf(r.heard))
		}
	}
}

// ...but only hiss gives the hiss back. A squelch that closes is five seconds
// of quiet as well, and the floor goes to the silence; a frame that then
// arrives as loud as the hiss was is a frame over a closed squelch, and the
// silence is still the floor when it has gone. At the AIOC bench station a
// frame is that loud: within a decibel or two of the hiss.
func TestAFrameAtTheOldHissLevelIsNotTheHissComingBack(t *testing.T) {
	a := newAir(11).hiss(6, hissDB).mute(8).frame(0.3, hissDB, hissDB-36)
	end := float64(len(a.x)) / audio.SampleRate
	rs := readAll(a.mute(3).samples(), 250*time.Millisecond)
	if v := rs[covering(rs, end-0.05)].verdict(); !strings.HasPrefix(v, "signal ") && !strings.HasPrefix(v, "good ") {
		t.Errorf("a frame over a squelch closed 8 s: %q", v)
	}
	for i := covering(rs, end+0.35); i < len(rs); i++ {
		if f := dbfsOf(rs[i].floor); f > -60 {
			t.Errorf("reading %d, after the frame: floor %.1f dBFS; the squelch is closed and the floor was on its silence", i, f)
		}
	}
}

// The hold is three seconds of AUDIO. On the wall clock a recording's three
// seconds never pass — it streams through in milliseconds — so the first
// frame of a file was held to its end.
func TestTheHoldRunsOnAudioTime(t *testing.T) {
	a := newAir(6).hiss(3, hissDB).hiss(0.4, hissDB-carrierDB).frame(0.18, frameDB, hissDB-carrierDB)
	end := float64(len(a.x)) / audio.SampleRate
	rs := readAll(a.hiss(0.3, hissDB-carrierDB).hiss(6, hissDB).samples(), 250*time.Millisecond)

	if v := rs[covering(rs, end+2)].verdict(); !strings.HasPrefix(v, "good — ") {
		t.Errorf("two seconds after the frame: %q; it should still be held to be read", v)
	}
	for i := covering(rs, end+signalHold.Seconds()+0.5); i < len(rs); i++ {
		if v := rs[i].verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, more than %v of audio after the frame: %q", i, signalHold, v)
		}
	}
}

// "Rumble below band" names a failing interface input, and what the Digirig
// station's radio does at every far unkey is not one: a thump at -8.7 dBFS
// over a band gone quiet, a dead output with the thump's tail on it, and a
// pop. The old meter called the readings that held them 14 to 54 dB of
// rumble, 23 of the 128 on that station's recording.
func TestAThumpIsNotRumble(t *testing.T) {
	for i, r := range readAll(keyups(12, 2).samples(), 250*time.Millisecond) {
		if v := r.verdict(); strings.Contains(v, "rumble") {
			t.Errorf("reading %d of a far station keying and unkeying: %q", i, v)
		}
	}
	// A click in each of two readings running is not rumble either.
	pops := newAir(13).hiss(3.05, hissDB).pop().hiss(0.3, hissDB).pop().hiss(3, hissDB)
	for i, r := range readAll(pops.samples(), 250*time.Millisecond) {
		if v := r.verdict(); strings.Contains(v, "rumble") {
			t.Errorf("reading %d of hiss with two pops in it: %q", i, v)
		}
	}

	// What it is there for: a level the band does not hold, reading after
	// reading. Said from the second reading of it, not the first.
	a := newAir(14).hiss(6, -45)
	for i := 3 * audio.SampleRate; i < len(a.x); i++ {
		a.x[i] += amplitude(-20) * math.Sqrt2 * math.Sin(2*math.Pi*40*float64(i)/audio.SampleRate)
	}
	rs := readAll(a.samples(), 250*time.Millisecond)
	first := covering(rs, 3.05)
	for i, r := range rs {
		if got := strings.HasPrefix(r.verdict(), "rumble below band "); got != (i > first) {
			t.Errorf("reading %d: %q; a 40 Hz tone 25 dB over the hiss is in every reading from %d on, "+
				"and one reading of it is not yet rumble", i, r.verdict(), first)
		}
	}
}

// With the squelch closed there is no hiss to have a shape, and the meter is
// where it always was: a signal is what stands far enough over the floor.
func TestAClosedSquelchStillFindsASignalByLevel(t *testing.T) {
	// The carrier's residue is kept clear of the -45 dBFS bar, so the frame
	// is the only thing here that can be a signal.
	const residue = hissDB - 36
	a := newAir(15).mute(3).hiss(0.4, residue).frame(0.18, frameDB, residue)
	end := float64(len(a.x)) / audio.SampleRate
	rs := readAll(a.hiss(0.3, residue).mute(6).samples(), 250*time.Millisecond)

	over := regexp.MustCompile(`^signal \d+ dB over floor$`)
	if v := rs[covering(rs, end-0.05)].verdict(); !over.MatchString(v) {
		t.Errorf("the reading the frame arrives in, over a closed squelch: %q", v)
	}
	if v := rs[covering(rs, end+1.5)].verdict(); !strings.HasPrefix(v, "good — ") {
		t.Errorf("a second and a half after the frame: %q; it should be held and judged", v)
	}
	if v := rs[len(rs)-1].verdict(); strings.Contains(v, "good") || strings.Contains(v, "signal") {
		t.Errorf("the last reading, six seconds after the frame: %q", v)
	}
}

// The meter measures a tenth of a second at a time whatever the sound card
// hands it. Its patience is counted in those, and the click-free peak was
// measured on them, and ALSA settles for a smaller period where a driver will
// not grant the one asked for.
func TestTheMeterReadsTheSameAudioInAnyPieces(t *testing.T) {
	a := keyups(16, 1).hiss(0.4, hissDB-carrierDB).frame(0.18, frameDB, hissDB-carrierDB).hiss(0.3, hissDB-carrierDB)
	// ...and it ends a quarter of a chunk into one, as a recording does.
	pcm := a.unkey().hiss(3.025, hissDB).samples()
	lines := func(piece int) []string {
		m := newMeter(250 * time.Millisecond)
		var out []string
		measured := 0
		for off := 0; off < len(pcm); off += piece {
			for _, r := range m.add(pcm[off:min(len(pcm), off+piece)]) {
				out = append(out, r.line(true))
				measured += r.n
			}
		}
		if r, ok := m.end(); ok {
			out = append(out, r.line(true))
			measured += r.n
		}
		// All of it, but for a tail short of a chunk where no reading was
		// open to take it; see TestATailShortOfAChunkIsNotMeasuredAsOne.
		if short := len(pcm) - measured; short < 0 || short >= levelsChunk {
			t.Errorf("in pieces of %d samples the meter's readings hold %d of %d samples: "+
				"the end of a recording is audio like the rest of it", piece, measured, len(pcm))
		}
		return out
	}
	want := lines(levelsChunk)
	for _, piece := range []int{1024, 4096, 4801, 3 * levelsChunk, len(pcm)} {
		if got := lines(piece); !slices.Equal(got, want) {
			t.Errorf("in pieces of %d samples the meter printed %d readings that differ from the %d it prints in pieces of %d",
				piece, len(got), len(want), levelsChunk)
		}
	}
}

// A recording is cut into readings on audio time alone. It shared the live
// meter's wall-clock ticker, and a tick landing while a long file streamed
// through split a reading: one 238 s recording read as 794 readings or 795
// from one run to the next.
func TestARecordingIsNotCutOnTheWallClock(t *testing.T) {
	for _, backend := range []string{"wav", "WAV"} {
		tick, stop := levelsTick(backend, time.Millisecond)
		if tick != nil {
			t.Errorf("-audio %s: a recording's readings are cut on a wall-clock ticker", backend)
		}
		stop()
	}
	for _, backend := range []string{"", "alsa", "coreaudio", "winmm", "sox", "null"} {
		tick, stop := levelsTick(backend, time.Millisecond)
		if tick == nil {
			t.Errorf("-audio %q: a live meter has no wall clock, and a card that delivers late freezes the display", backend)
		}
		stop()
	}
}

// The meter's clock is the audio it has measured, and it has to outlast a
// meter left running: a sample count times a second's nanoseconds overflows
// after 53 hours.
func TestTheAudioClockOutlastsAMeterLeftRunning(t *testing.T) {
	const week = 7 * 24 * 3600 * audio.SampleRate
	if got := audioTime(week + audio.SampleRate/2).Sub(audioTime(0)); got != 7*24*time.Hour+500*time.Millisecond {
		t.Errorf("a week and half a second of audio is %v on the meter's clock", got)
	}
}

// What is left of a recording short of a whole chunk is not measured as a
// chunk. It was, and a few samples are nothing the meter's rules were
// measured on: hiss that ran 1, 48 or 54 samples past its last reading closed
// on a reading of its own that said "a tone — open the squelch", and one
// sample past a chunk turned an open reading of hiss into "hiss down N dB —
// carrier?".
func TestATailShortOfAChunkIsNotMeasuredAsOne(t *testing.T) {
	const every = 250 * time.Millisecond // three chunks to a reading
	all := newAir(8).hiss(10, hissDB).samples()
	last := func(rs []reading) reading { return rs[len(rs)-1] }

	// No reading open: the tail is dropped, and the recording ends on the
	// last whole reading of its hiss.
	rs := readAll(all[:27*levelsChunk+54], every)
	if len(rs) != 9 || last(rs).n != 3*levelsChunk || last(rs).verdict() != "hiss — key the far station" {
		t.Errorf("27 chunks of hiss and 54 samples: %d readings, the last of %d samples saying %q",
			len(rs), last(rs).n, last(rs).verdict())
	}
	// A reading open: it counts the tail's samples and is otherwise what it
	// was.
	rs = readAll(all[:28*levelsChunk+1], every)
	if len(rs) != 10 || last(rs).n != levelsChunk+1 || last(rs).verdict() != "hiss — key the far station" {
		t.Errorf("28 chunks of hiss and one sample: %d readings, the last of %d samples saying %q",
			len(rs), last(rs).n, last(rs).verdict())
	}
	// ...but for the converter's figures, which are true of any sample:
	// clipping in the tail is still clipping.
	hot := slices.Clone(all[:28*levelsChunk+2400])
	for i := range radio.ClickSamples {
		hot[28*levelsChunk+100+20*i] = 32767
	}
	if v := last(readAll(hot, every)).verdict(); v != "CLIPPING — turn down" {
		t.Errorf("a millisecond of samples at the rail in a recording's last twentieth of a second: %q", v)
	}
	// Audio that never made one chunk is all there is, and is a reading.
	rs = readAll(all[:levelsChunk/2], every)
	if len(rs) != 1 || rs[0].n != levelsChunk/2 {
		t.Errorf("a twentieth of a second of hiss and nothing else: %d readings", len(rs))
	}
}

// One chunk is not a channel. The meter's first tenth of a second was its
// whole idea of the idle channel for the five seconds an adoption takes, and
// where that chunk was louder than what followed it, everything after read
// "hiss down N dB — carrier?" and rumble was not judged. A DC offset does it,
// by ringing the receive highpass from the first sample, and so does a pop.
func TestTheFirstChunkIsNotTheChannel(t *testing.T) {
	// A closed squelch behind a converter with an offset of 256 counts: the
	// same dead output in every reading, and rumble from the second on.
	dc := newAir(29).mute(12)
	for i := range dc.x {
		dc.x[i] += 256
	}
	// A closed squelch that opens on a pop.
	popped := newAir(31).mute(0.02).pop().mute(12)
	for _, every := range []time.Duration{250 * time.Millisecond, time.Second} {
		for i, r := range readAll(dc.samples(), every) {
			v := r.verdict()
			if strings.Contains(v, "carrier?") {
				t.Errorf("-interval %v, reading %d of a closed squelch on a DC offset: %q", every, i, v)
			}
			if got := strings.HasPrefix(v, "rumble below band "); got != (i > 0) {
				t.Errorf("-interval %v, reading %d of a closed squelch on a DC offset: %q; "+
					"the offset is in every reading, and rumble is said from the second", every, i, v)
			}
		}
		for i, r := range readAll(popped.samples(), every) {
			if v := r.verdict(); v != "too quiet — squelch?" {
				t.Errorf("-interval %v, reading %d of a closed squelch that began on a pop: %q", every, i, v)
			}
		}
	}
}

// Rumble is one peak against another, and both have to be there. Digital
// silence that has lasted five seconds is the idle channel, and its chunks
// leave a converter peak of zero over a band peak that is the receive filter
// dying away: too small to survive a division, but not zero. A reading that
// held such a chunk and a pop said "rumble below band +Inf dB". It takes the
// silence to end inside a reading, so every placement is tried.
func TestDigitalSilenceIsNotRumble(t *testing.T) {
	for ms := 0; ms < 300; ms += 10 {
		a := newAir(51).hiss(3, hissDB)
		for range (6000 + ms) * audio.SampleRate / 1000 {
			a.x = append(a.x, 0)
		}
		a.pop().hiss(0.8, hissDB-carrierDB).frame(0.18, frameDB, hissDB-carrierDB).hiss(0.3, hissDB-carrierDB).hiss(3, hissDB)
		for i, r := range readAll(a.samples(), 250*time.Millisecond) {
			if v := r.verdict(); strings.Contains(v, "rumble") || strings.Contains(v, "Inf") {
				t.Errorf("%d ms of digital silence, then a pop and a keyup: reading %d says %q", 6000+ms, i, v)
				break
			}
		}
	}
}

// A signal does not count toward a new, lower floor. The Digirig station's
// frames arrive 12 dB under its hiss, which is quiet enough to be a volume
// turned down, and a transfer's frame can outlast the five seconds an
// adoption takes: twenty seconds of one stays the signal, over a floor that
// stays on the hiss.
func TestALongFrameUnderTheHissIsNotANewFloor(t *testing.T) {
	a := newAir(21).hiss(6, hissDB).hiss(0.4, hissDB-carrierDB)
	start := float64(len(a.x)) / audio.SampleRate
	a.frame(20, frameDB, hissDB-carrierDB)
	end := float64(len(a.x)) / audio.SampleRate
	rs := readAll(a.hiss(0.3, hissDB-carrierDB).hiss(6, hissDB).samples(), 250*time.Millisecond)
	for i, r := range rs {
		if d := dbfsOf(r.floor) - hissDB; math.Abs(d) > 1 {
			t.Errorf("reading %d: floor %.1f dBFS, %.1f dB from the hiss", i, dbfsOf(r.floor), d)
		}
	}
	for i := covering(rs, start+0.35); i <= covering(rs, end-0.05); i++ {
		if v := rs[i].verdict(); !strings.HasPrefix(v, "good — ") {
			t.Errorf("reading %d, %.1f s into a frame of 20 s: %q", i, float64(i)*0.3-start, v)
		}
	}
}

// How far down the hiss has to go to be a carrier: 6 dB, quietRatio. The
// shallowest far carrier in the debug/ recordings took it down 16 dB, and
// one with mains hum on its path 13 (2026-11-02), while no chunk of idle
// hiss fell more than 2 dB under its median. So 8 dB down is named, and 4 dB
// down is hiss a little lower.
func TestHissEightDecibelsDownIsACarrierAndFourIsNot(t *testing.T) {
	rs := readAll(newAir(22).hiss(6, hissDB).hiss(2, hissDB-8).hiss(4, hissDB).samples(), 250*time.Millisecond)
	down := regexp.MustCompile(`^hiss down (7|8|9) dB — carrier\?$`)
	for i := covering(rs, 6.05); i <= covering(rs, 7.75); i++ {
		if v := rs[i].verdict(); !down.MatchString(v) {
			t.Errorf("reading %d, hiss 8 dB down for two seconds: %q", i, v)
		}
	}
	for i, r := range readAll(newAir(23).hiss(6, hissDB).hiss(6, hissDB-4).hiss(4, hissDB).samples(), 250*time.Millisecond) {
		if v := r.verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, hiss 4 dB down for six seconds: %q", i, v)
		}
	}
}

// The hiss a long carrier was adopted over is remembered for half a minute,
// floorTime, and no longer. Within it the hiss coming back is the hiss at
// once. After it the meter has only the adopted floor to go by, and the hiss
// is 30 dB over that: it reads as a signal until five seconds of it have been
// adopted in their turn, and is held for three more.
func TestTheHissLeftBehindIsRememberedHalfAMinute(t *testing.T) {
	rs := readAll(newAir(24).hiss(6, hissDB).hiss(20, hissDB-carrierDB).hiss(6, hissDB).samples(), 250*time.Millisecond)
	for i, r := range rs {
		if r.heard > 0 {
			t.Errorf("a 20 s carrier, reading %d: heard a signal at %.1f dBFS; nothing was sent", i, dbfsOf(r.heard))
		}
	}
	for i := covering(rs, 26.05); i < len(rs); i++ {
		if v := rs[i].verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, hiss after a 20 s carrier: %q", i, v)
		}
	}

	// Forty seconds: 35 into the carrier the hiss has been forgotten. This is
	// the Known issue in docs/RELEASE-NOTES.md, pinned so the two agree.
	rs = readAll(newAir(25).hiss(6, hissDB).hiss(40, hissDB-carrierDB).hiss(12, hissDB).samples(), 250*time.Millisecond)
	for i := covering(rs, 46.05); i <= covering(rs, 53.65); i++ {
		if v := rs[i].verdict(); !strings.HasPrefix(v, "signal ") && !strings.HasPrefix(v, "good — ") {
			t.Errorf("reading %d, %.1f s of hiss after a 40 s carrier: %q; the hiss was forgotten "+
				"and is read against the carrier's floor", i, float64(i+1)*0.3-46, v)
		}
	}
	for i := covering(rs, 54.35); i < len(rs); i++ {
		if v := rs[i].verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d, more than eight seconds of hiss after a 40 s carrier: %q", i, v)
		}
	}
}

// A meter that starts on digital silence — a sound card not yet delivering —
// has no channel to measure the first hiss against, and takes that hiss for
// the channel. A floor of zero is not a floor: anything at all is infinitely
// far over it.
func TestHissAfterDigitalSilenceIsTheChannel(t *testing.T) {
	a := newAir(26)
	for range audio.SampleRate / 5 {
		a.x = append(a.x, 0)
	}
	for i, r := range readAll(a.hiss(6, hissDB).samples(), 250*time.Millisecond) {
		if v := r.verdict(); v != "hiss — key the far station" {
			t.Errorf("reading %d of hiss after a fifth of a second of digital silence: %q", i, v)
		}
	}
}

// A chunk with nothing at all in the noise band has no shape to compare, and
// is not a frame for it: the meter hands such a chunk an infinite shape, and
// an infinite shape is over any idle shape there is.
func TestAChunkWithNoShapeIsNotAFrame(t *testing.T) {
	var c idleChannel
	hissChunks(&c, 20, 1000)
	for i := range 3 {
		if kind, _ := c.observe(1000, 3200, 3200, math.Inf(1)); kind == chunkSignal {
			t.Fatalf("chunk %d at the hiss's own level, with no power in the noise band, was a signal", i)
		}
	}
}

// An -interval of no time is refused by name before anything is opened. Zero
// used to panic, dividing by it.
func TestLevelsRefusesAnIntervalOfNoTime(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent.wav")
	for _, interval := range []string{"0", "0s", "-250ms"} {
		err := cmdLevels([]string{"-audio", "wav", "-in", absent, "-interval=" + interval})
		if err == nil || !strings.Contains(err.Error(), "-interval") || !strings.Contains(err.Error(), "positive duration") {
			t.Errorf("-interval=%s: %v; want it refused as not a positive duration", interval, err)
		}
	}
}

// buildSterna builds the binary these tests drive.
func buildSterna(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// levelsOn builds the binary and returns a function that reads one of the
// named recordings from debug/ with it, as an operator would, and returns the
// readings it printed. A checkout without every one of the recordings skips:
// debug/ is not in the repository.
func levelsOn(t *testing.T, names ...string) func(name string, args ...string) []string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the binary")
	}
	for _, name := range names {
		if _, err := os.Stat("../../debug/" + name); err != nil {
			t.Skipf("%s: %v (recording not in this checkout; see docs/TESTING.md, Recordings)", name, err)
		}
	}
	bin := buildSterna(t)
	return func(name string, args ...string) []string {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"levels", "-audio", "wav",
			"-in", "../../debug/" + name, "-plain", "-detail"}, args...)...).Output()
		if err != nil {
			t.Fatalf("levels %s: %v", name, err)
		}
		var readings []string
		for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
			if !strings.HasPrefix(l, "hum:") { // the hum meter's own lines
				readings = append(readings, l)
			}
		}
		return readings
	}
}

// floorOf is the floor column of a -detail line.
func floorOf(t *testing.T, line string) float64 {
	t.Helper()
	m := regexp.MustCompile(`floor +(-?[0-9.]+)`).FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no floor in %q", line)
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func verdictOf(line string) string { return line[strings.LastIndex(line, "| ")+2:] }

// The recording both reported faults were found on: the Digirig bench
// station hearing eight keyups of the far station on 2026-11-05, squelch
// open, ten frames in all. Every one decoded. The meter of that day read it
// as 8 CLIPPING, 23 rumble and 47 "signal N dB over floor", with a floor
// that fell to -90.7 dBFS, and called the first keyup's frames hiss.
func TestLevelsAtTheDigirigStationOnTheAir(t *testing.T) {
	const fixture = "levels-digirig-keyups-20261105.wav"
	read := levelsOn(t, fixture)
	lines := read(fixture)

	// 38.3 s in readings of three chunks: the same number every run.
	if len(lines) != 128 {
		t.Fatalf("%d readings of a 38.3 s recording, want 128", len(lines))
	}
	good := regexp.MustCompile(`^good — -2[789] dBFS$`)
	goods := 0
	for i, l := range lines {
		for _, bad := range []string{"CLIPPING", "clipping", "rumble", "over floor", "turn"} {
			if strings.Contains(l, bad) {
				t.Errorf("reading %d: %s", i+1, l)
			}
		}
		if f := floorOf(t, l); f < -26.5 || f > -24.5 {
			t.Errorf("reading %d: floor %.1f dBFS; the hiss is at -25.5\n  %s", i+1, f, l)
		}
		if good.MatchString(verdictOf(l)) {
			goods++
		}
	}
	// The hiss before the first keyup, and after the last frame's hold.
	for _, i := range append(span(1, 43), span(124, 128)...) {
		if v := verdictOf(lines[i-1]); v != "hiss — key the far station" {
			t.Errorf("reading %d: %q, want hiss", i, v)
		}
	}
	// The far carrier arrives, and then its frame.
	if v := verdictOf(lines[43]); !regexp.MustCompile(`^hiss down (29|30|31) dB — carrier\?$`).MatchString(v) {
		t.Errorf("reading 44, the first keyup's carrier: %q", v)
	}
	if v := verdictOf(lines[44]); !good.MatchString(v) {
		t.Errorf("reading 45, the first frame: %q", v)
	}
	if goods < 70 {
		t.Errorf("%d readings judge the far station's frames good at -27 to -29 dBFS, want at least 70", goods)
	}

	// The same file reads the same way twice, and at the interval the
	// documented command for a recording uses.
	if again := read(fixture); !slices.Equal(again, lines) {
		t.Error("the same recording read twice printed different readings")
	}
	slow := read(fixture, "-interval", "1s")
	if len(slow) != 39 {
		t.Fatalf("-interval 1s: %d readings, want 39", len(slow))
	}
	goods = 0
	for i, l := range slow {
		for _, bad := range []string{"CLIPPING", "clipping", "rumble", "over floor", "turn"} {
			if strings.Contains(l, bad) {
				t.Errorf("-interval 1s, reading %d: %s", i+1, l)
			}
		}
		if good.MatchString(verdictOf(l)) {
			goods++
		}
	}
	if goods < 20 {
		t.Errorf("-interval 1s: %d readings judge the frames good, want at least 20", goods)
	}
}

func span(a, b int) []int {
	var s []int
	for i := a; i <= b; i++ {
		s = append(s, i)
	}
	return s
}

// The AIOC bench station on 2026-09-28, hearing the far station's ID and
// CONNECT land 1 to 3 dB under its own hiss: where level alone has nothing to
// find, and the frame is the signal all the same.
func TestLevelsAtTheAIOCStationHearsAFrameAtHissLevel(t *testing.T) {
	const fixture = "carrier-sense-frames-at-hiss-level-20260928.wav"
	lines := levelsOn(t, fixture)(fixture)
	var carrier, good bool
	for i, l := range lines {
		if f := floorOf(t, l); f < -36.5 || f > -35.0 {
			t.Errorf("reading %d: floor %.1f dBFS; the hiss is at -35.7\n  %s", i+1, f, l)
		}
		for _, bad := range []string{"CLIPPING", "clipping", "rumble", "over floor", "turn"} {
			if strings.Contains(l, bad) {
				t.Errorf("reading %d: %s", i+1, l)
			}
		}
		carrier = carrier || regexp.MustCompile(`^hiss down 2[123] dB — carrier\?$`).MatchString(verdictOf(l))
		good = good || regexp.MustCompile(`^good — -2[89] dBFS$`).MatchString(verdictOf(l))
	}
	if !carrier {
		t.Errorf("no reading names the far carrier, 22 dB down:\n%s", strings.Join(lines, "\n"))
	}
	if !good {
		t.Errorf("no reading judges the far station's frames, at -28 to -29 dBFS:\n%s", strings.Join(lines, "\n"))
	}
}

// The same station on 2026-10-06 with the far station keyed for five seconds
// and nothing sent: a carrier is named for as long as it could be one, and
// neither it nor the hiss that follows it is ever a signal.
func TestLevelsNamesACarrierWithNothingOnIt(t *testing.T) {
	const fixture = "levels-aioc-carrier-only-20261006.wav"
	lines := levelsOn(t, fixture)(fixture)
	down := regexp.MustCompile(`^hiss down 1[567] dB — carrier\?$`)
	named := 0
	for i, l := range lines {
		switch v := verdictOf(l); {
		case down.MatchString(v):
			named++
		case v != "hiss — key the far station":
			t.Errorf("reading %d: %s", i+1, l)
		}
	}
	if named < 14 {
		t.Errorf("%d readings name the carrier, want the 16 of its first five seconds or near it:\n%s", named, strings.Join(lines, "\n"))
	}
}

// The Digirig station on 2026-09-28, the far station driving its transmitter
// so lightly that its frames peak at -40 to -43 dBFS, 22 dB under the hiss in
// RMS and a few dB over the meter's absolute bar: still the signal, and the
// pop its radio ends the keyup on still not clipping.
func TestLevelsAtTheDigirigStationHearsAWeakFrame(t *testing.T) {
	fixtures := []string{"ofdm-first-keyup-over-hiss-20260928.wav", "ofdm-first-keyup-over-hiss-2-20260928.wav"}
	read := levelsOn(t, fixtures...)
	for _, f := range fixtures {
		lines := read(f)
		good := false
		for i, l := range lines {
			for _, bad := range []string{"CLIPPING", "clipping", "rumble", "over floor", "turn"} {
				if strings.Contains(l, bad) {
					t.Errorf("%s reading %d: %s", f, i+1, l)
				}
			}
			good = good || regexp.MustCompile(`^good — -4[0-3] dBFS$`).MatchString(verdictOf(l))
		}
		if !good {
			t.Errorf("%s: no reading judges the far station's frames, at -40 to -43 dBFS:\n%s", f, strings.Join(lines, "\n"))
		}
	}
}

// A bench session of 2026-08-07 on the dataport profile, recorded through a
// converter that sits 253 counts off zero. To the meter that offset is
// rumble, 21 to 26 dB of it, in 680 of the recording's 709 readings. It also
// rings the receive highpass from the first sample: the first tenth of a
// second reads -71.2 dBFS in the band, where the channel after it reads
// -79.7. With that chunk for the idle channel, the first sixteen readings
// said "hiss down N dB — carrier?" of a channel nobody had keyed, and rumble
// was first said in the eighteenth.
func TestLevelsDoesNotTakeARecordingsFirstChunkForItsChannel(t *testing.T) {
	const fixture = "ofdm-ack-undecodable-session-20260807.wav"
	read := levelsOn(t, fixture)
	lines := read(fixture)
	if len(lines) != 709 {
		t.Fatalf("%d readings of a 212.6 s recording, want 709", len(lines))
	}
	for i, l := range lines {
		if strings.Contains(l, "carrier?") {
			t.Errorf("reading %d: %s", i+1, l)
		}
	}
	rumble := regexp.MustCompile(`^rumble below band \d+ dB$`)
	for i := 2; i <= 17; i++ {
		if v := verdictOf(lines[i-1]); !rumble.MatchString(v) {
			t.Errorf("reading %d: %q; the offset is in every reading, and rumble is said from the second", i, v)
		}
	}
	for i, l := range read(fixture, "-interval", "1s") {
		if strings.Contains(l, "carrier?") {
			t.Errorf("-interval 1s, reading %d: %s", i+1, l)
		}
	}
}

// A frame's shape 3.6 dB over the idle channel's is a signal, and 2.6 dB is
// not. The first is what a frame leaves of its shape on a path with hum on
// it; the second is inside what idle hiss does by itself, whose chunks run to
// 2.1 dB over the median of their recording.
func TestAFrameThreeDecibelsOverTheHisssShapeIsASignal(t *testing.T) {
	for _, c := range []struct {
		overDB float64
		want   chunkKind
	}{{3.6, chunkSignal}, {2.6, chunkQuiet}} {
		var ch idleChannel
		hissChunks(&ch, 20, 1000)
		shape := 3.5 * math.Pow(10, c.overDB/10)
		// Under the hiss, as a frame on a quieted receiver is, and well over
		// the absolute bar.
		ch.observe(300, 900, 900, shape)
		if kind, _ := ch.observe(300, 900, 900, shape); kind != c.want {
			t.Errorf("two chunks running with a shape %.1f dB over the idle channel's: kind %d, want %d", c.overDB, kind, c.want)
		}
	}
}

// The Digirig station on 2026-11-02, mains hum on the path into it, taking a
// 2000-byte transfer whose frames stood 1.5 to 4.2 dB over the idle channel's
// shape. Every one of the recording's 499 readings said hiss or "hiss down N
// dB — carrier?", through a transfer the modem decoded frames of. The far
// carrier first arrives 6.8 s in, in the 28th reading; before it there is
// only hiss.
func TestLevelsHearsFramesOnAPathWithHum(t *testing.T) {
	const fixture = "levels-frames-under-hum-20261102.wav"
	lines := levelsOn(t, fixture)(fixture)
	good := 0
	for i, l := range lines {
		for _, bad := range []string{"CLIPPING", "clipping", "rumble", "over floor", "turn"} {
			if strings.Contains(l, bad) {
				t.Errorf("reading %d: %s", i+1, l)
			}
		}
		if regexp.MustCompile(`^good — -2[3-7] dBFS$`).MatchString(verdictOf(l)) {
			good++
			if i < 27 {
				t.Errorf("reading %d, %s: a signal in the idle hiss before the transfer", i+1, l)
			}
		}
	}
	if good < 100 {
		t.Errorf("%d of %d readings judge the far station's frames, at -24 to -27 dBFS; want 100 at least", good, len(lines))
	}
	t.Logf("%d of %d readings judge a frame", good, len(lines))
}
