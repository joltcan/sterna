package hum

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// keyUp builds what a receiver with its squelch open hears when the far
// station keys: a second of hiss, the quieted carrier for secs seconds with
// comb added to it, and hiss again. comb(i) is the hum at sample i.
func keyUp(rng *rand.Rand, secs float64, comb func(i int) float64) []int16 {
	const hiss, quieted = 2000.0, 60.0
	n := int(secs * audio.SampleRate)
	var out []int16
	for i := 0; i < audio.SampleRate; i++ {
		out = append(out, int16(rng.NormFloat64()*hiss))
	}
	for i := 0; i < n; i++ {
		out = append(out, int16(math.Round(rng.NormFloat64()*quieted+comb(i))))
	}
	for i := 0; i < audio.SampleRate; i++ {
		out = append(out, int16(rng.NormFloat64()*hiss))
	}
	return out
}

// mains is a comb at f0 with every harmonic up to 3 kHz at amplitude a, each
// with its own phase.
func mains(f0, a float64, rng *rand.Rand) func(int) float64 {
	return comb(f0, a, rng, func(int) bool { return true })
}

// comb is a comb at f0 carrying only the harmonics k that keep accepts: a
// full-wave rectifier's ripple is the even ones, a 100 Hz comb on a 50 Hz grid.
func comb(f0, a float64, rng *rand.Rand, keep func(k int) bool) func(int) float64 {
	var ks []int
	var ph []float64
	for k := 1; float64(k)*f0 < 3000; k++ {
		if keep(k) {
			ks = append(ks, k)
			ph = append(ph, rng.Float64()*2*math.Pi)
		}
	}
	return func(i int) float64 {
		t := float64(i) / audio.SampleRate
		var v float64
		for j, k := range ks {
			v += a * math.Sin(2*math.Pi*f0*float64(k)*t+ph[j])
		}
		return v
	}
}

// wandering is a comb whose fundamental swings dev either side of f0 at rate
// hertz, as a generator's governor hunts, with the phase of every line
// continuous. Only the harmonics k that keep accepts are present.
func wandering(f0, dev, rate, a float64, rng *rand.Rand, keep func(k int) bool) func(int) float64 {
	var ks []int
	var ph []float64
	for k := 1; float64(k)*f0 < 3000; k++ {
		if keep(k) {
			ks = append(ks, k)
			ph = append(ph, rng.Float64()*2*math.Pi)
		}
	}
	return func(i int) float64 {
		t := float64(i) / audio.SampleRate
		phase := 2 * math.Pi * f0 * t
		if dev > 0 {
			phase -= dev / rate * (math.Cos(2*math.Pi*rate*t) - 1)
		}
		var v float64
		for j, k := range ks {
			v += a * math.Sin(float64(k)*phase+ph[j])
		}
		return v
	}
}

// bell202 is a 1200-baud AFSK burst, mark 1200 Hz and space 2200 Hz, NRZI:
// flags (0x7E) for flagSecs, as a packet station's TXDELAY sends, then random
// bits for dataSecs.
func bell202(rng *rand.Rand, flagSecs, dataSecs float64) []float64 {
	const baud = 1200.0
	var bits []int
	for i := 0; i < int(flagSecs*baud/8); i++ {
		for b := 0; b < 8; b++ {
			bits = append(bits, (0x7E>>b)&1)
		}
	}
	for i := 0; i < int(dataSecs*baud); i++ {
		bits = append(bits, rng.Intn(2))
	}
	var out []float64
	tone, phase := 1200.0, 0.0
	for i, b := range bits {
		if b == 0 { // NRZI: a zero is a change of tone
			tone = 3400 - tone
		}
		for j := int(float64(i) * audio.SampleRate / baud); j < int(float64(i+1)*audio.SampleRate/baud); j++ {
			phase += 2 * math.Pi * tone / audio.SampleRate
			out = append(out, math.Sin(phase))
		}
	}
	return out
}

func run(h *Meter, x []int16) *Meter {
	for _, s := range x {
		h.Add(s)
	}
	return h
}

// The grid is found, never assumed: a comb on a 50 Hz grid reads as 50, one
// on a 60 Hz grid as 60, and each within the 0.02 Hz the fit steps in,
// off-nominal as a real grid runs. A comb on only half the harmonics is a comb
// too — a rectifier's 100 Hz ripple is the even half of a 50 Hz grid — and
// a loud tone in the lead must not drag the fit off the comb. Two seconds of
// carrier is a single keyed-up probe's worth.
func TestHumMeterNamesTheGrid(t *testing.T) {
	all := func(int) bool { return true }
	even := func(k int) bool { return k%2 == 0 }
	odd := func(k int) bool { return k%2 == 1 }
	for _, c := range []struct {
		name string
		f0   float64
		keep func(int) bool
		tone float64 // amplitude of a 2390 Hz tone over the comb, 0 for none
		base int
	}{
		{"every harmonic", 49.97, all, 0, 50},
		{"every harmonic", 50.04, all, 0, 50},
		{"every harmonic", 59.96, all, 0, 60},
		{"every harmonic", 60.03, all, 0, 60},
		{"100 Hz ripple", 50.01, even, 0, 50},
		{"odd harmonics", 59.98, odd, 0, 60},
		{"a beep in the lead", 49.95, all, 1000, 50},
	} {
		rng := rand.New(rand.NewSource(1))
		hum := comb(c.f0, 15, rng, c.keep)
		x := keyUp(rng, 2, func(i int) float64 {
			return hum(i) + c.tone*math.Sin(2*math.Pi*2390*float64(i)/audio.SampleRate)
		})
		rep, ok := run(New(), x).Report(0)
		base, f0, score, hits, scored := rep.Grid, rep.F0, rep.Score, rep.Hits, rep.Scored
		// Half a comb has half the lines to fit, and one 2.93 Hz bin at the
		// 44th harmonic is 0.07 Hz of fundamental.
		tol := 0.03
		if c.name == "100 Hz ripple" || c.name == "odd harmonics" {
			tol = 0.07
		}
		// The lines stand about 20 dB over the floor, and the report must say
		// so: a score scraped over the threshold by noise windows is a comb
		// half-missed.
		if !ok || base != c.base || math.Abs(f0-c.f0) > tol || score < 15 {
			t.Errorf("%s at %.2f Hz: report base %d, f0 %.2f, score %.1f dB, %d of %d windows, ok %v; "+
				"want the %d Hz grid at %.2f", c.name, c.f0, base, f0, score, hits, scored, ok, c.base, c.f0)
		}
	}
}

// A comb on neither mains grid can be a generator's, and is named as one:
// off either grid, at the fundamental it holds, whether the governor holds it
// steady or hunts, on every harmonic or the odd ones, with a beep in the
// lead, loud, and just beyond the grid fit's edge: near the grid the grid fit
// catches part of such a comb, and the comb's own fit must win. A 50 Hz comb
// with the same beep stays a grid comb.
func TestHumMeterNamesAGeneratorsComb(t *testing.T) {
	all := func(int) bool { return true }
	odd := func(k int) bool { return k%2 == 1 }
	for _, c := range []struct {
		name      string
		f0        float64
		dev, rate float64 // the governor's hunting: Hz either side, and how often
		keep      func(int) bool
		amp       float64 // each line's amplitude
		tone      float64 // a 2390 Hz beep in the lead, amplitude
		grid      int
		off       bool
	}{
		{"steady", 48.3, 0, 0, all, 15, 0, 50, true},
		{"steady", 51.6, 0, 0, all, 15, 0, 50, true},
		{"steady", 52.9, 0, 0, all, 15, 0, 50, true},
		{"steady", 57.8, 0, 0, all, 15, 0, 60, true},
		{"steady", 62.0, 0, 0, all, 15, 0, 60, true},
		{"steady", 63.4, 0, 0, all, 15, 0, 60, true},
		{"loud", 49.6, 0, 0, all, 300, 0, 50, true},
		{"loud", 51.0, 0, 0, all, 60, 0, 50, true},
		{"loud", 51.0, 0, 0, all, 300, 0, 50, true},
		{"loud", 52.0, 0, 0, all, 300, 0, 50, true},
		{"loud", 61.6, 0, 0, all, 300, 0, 60, true},
		// Beyond the grid fit's edge, which holds the near part of these:
		{"just off the grid", 50.30, 0, 0, all, 15, 0, 50, true},
		{"just off the grid", 59.70, 0, 0, all, 300, 0, 60, true},
		{"the bulletin's full-load floor", 57.5, 0, 0, all, 60, 0, 60, true},
		{"hunting", 51.5, 0.75, 0.3, all, 15, 0, 50, true},
		{"hunting", 61.9, 0.5, 0.3, all, 15, 0, 60, true},
		{"hunting", 51.5, 0.25, 1, all, 15, 0, 50, true},
		{"odd harmonics", 62.3, 0, 0, odd, 15, 0, 60, true},
		{"a beep in the lead", 51.6, 0, 0, all, 15, 1000, 50, true},
		{"mains, a beep in the lead", 50.0, 0, 0, all, 15, 1000, 50, false},
	} {
		rng := rand.New(rand.NewSource(1))
		hum := wandering(c.f0, c.dev, c.rate, c.amp, rng, c.keep)
		x := keyUp(rng, 2, func(i int) float64 {
			return hum(i) + c.tone*math.Sin(2*math.Pi*2390*float64(i)/audio.SampleRate)
		})
		rep, ok := run(New(), x).Report(0)
		// A hunting governor's fundamental is wherever the swing had it; half
		// a comb fits to within a bin at its top harmonic.
		tol := math.Max(c.dev, 0.07)
		if !ok || rep.Grid != c.grid || rep.OffGrid != c.off || math.Abs(rep.F0-c.f0) > tol || rep.Score < 15 {
			t.Errorf("%s at %.2f Hz: report grid %d, off-grid %v, f0 %.2f, %.1f dB, %d of %d windows, ok %v; "+
				"want off-grid %v near the %d Hz grid at %.2f", c.name, c.f0, rep.Grid, rep.OffGrid, rep.F0,
				rep.Score, rep.Hits, rep.Scored, ok, c.off, c.grid, c.f0)
		}
		if c.off && !strings.Contains(rep.String(), "on neither mains grid") {
			t.Errorf("%s at %.2f Hz: the report does not say the comb is on neither grid: %s", c.name, c.f0, rep)
		}
	}
}

// What must NOT read as hum: the modem's own frames, whose pilots are tones
// on the carrier grid, over the same quieted carrier and hiss; a comb on a
// spacing that is not a grid's, as a switching supply makes; and a receiver
// muted to digital silence, which has no floor for a line to stand over.
func TestHumMeterIsQuietWithoutMains(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	var frames []int16
	for i := 0; i < 4; i++ {
		p := make([]byte, w.MaxPayload())
		rng.Read(p)
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, pcm...)
		frames = append(frames, make([]int16, audio.SampleRate/20)...)
	}
	withFrames := keyUp(rng, float64(len(frames))/audio.SampleRate+1, func(i int) float64 {
		if i < len(frames) {
			return float64(frames[i])
		}
		return 0
	})
	for _, c := range []struct {
		name string
		x    []int16
	}{
		{"frames over a quieted carrier", withFrames},
		{"a bare quieted carrier", keyUp(rng, 3, func(int) float64 { return 0 })},
		{"a 47.3 Hz switching comb", keyUp(rng, 3, mains(47.3, 15, rng))},
		{"digital silence", make([]int16, 3*audio.SampleRate)},
		{"four 1200-baud AFSK bursts, quiet", afskBursts(rng, 4, 0.4, 1000)},
		{"four 1200-baud AFSK bursts at a frame's level", afskBursts(rng, 4, 0.4, 13000)},
		{"two 1200-baud AFSK bursts with long flags", afskBursts(rng, 2, 1.5, 13000)},
	} {
		if rep, ok := run(New(), c.x).Report(0); ok {
			t.Errorf("%s: reported a %d Hz grid comb at %.2f Hz, %.1f dB, in %d of %d windows",
				c.name, rep.Grid, rep.F0, rep.Score, rep.Hits, rep.Scored)
		}
	}
}

// afskBursts is n packet transmissions over a quieted carrier, each flagSecs
// of flags and 0.3 s of data at amplitude a, with hiss between: the preamble
// a wider grid fit took for a comb in review. At 13000 it peaks as the
// modem's own frames do, and from 0.4 s its flags fill neighbouring windows,
// which named it a 50.7 Hz generator's until a comb had to light most of its
// harmonics.
func afskBursts(rng *rand.Rand, n int, flagSecs, a float64) []int16 {
	var out []int16
	for b := 0; b < n; b++ {
		burst := bell202(rng, flagSecs, 0.3)
		out = append(out, keyUp(rng, float64(len(burst))/audio.SampleRate, func(i int) float64 {
			if i < len(burst) {
				return a * burst[i]
			}
			return 0
		})...)
	}
	return out
}

// A comb whose fundamental lies below the off-grid ranges lines up with
// their fundamentals through its harmonics: every harmonic of 2f, the even
// ones of 1.5f. Before the lower comb was checked for, a 34.5 Hz comb was
// named a 51.75 Hz generator's, and a 31 Hz one a 62 Hz one. Whatever the
// grid fit makes of such a comb, the off-grid one must not name it.
func TestHumMeterDoesNotNameALowerCombAGenerators(t *testing.T) {
	for _, f := range []float64{31.0, 34.5, 39.0, 41.5} {
		for seed := int64(1); seed <= 3; seed++ {
			rng := rand.New(rand.NewSource(seed))
			if rep, ok := run(New(), keyUp(rng, 2, mains(f, 15, rng))).Report(0); ok && rep.OffGrid {
				t.Errorf("a %.1f Hz comb (seed %d) was named a generator's at %.2f Hz, %.1f dB",
					f, seed, rep.F0, rep.Score)
			}
		}
	}
}

// Even harmonics alone are equally a comb at twice the fundamental, and a
// voice held steady near 98-126 Hz is one: off the grid such a comb is not
// named, though a generator's rectifier ripple goes unnamed with it, because
// nothing in the spectrum tells the two apart. Whatever the grid fit makes of
// a voice at 100 or 120 Hz is its own and unchanged.
func TestHumMeterDoesNotNameAVoiceAGenerators(t *testing.T) {
	even := func(k int) bool { return k%2 == 0 }
	for _, c := range []struct {
		name string
		x    func(rng *rand.Rand) []int16
	}{
		{"a vowel held at 104 Hz", func(rng *rand.Rand) []int16 { return over(rng, heldVowel(1, 104, 8000)) }},
		{"a vowel held at 122 Hz", func(rng *rand.Rand) []int16 { return over(rng, heldVowel(1, 122, 8000)) }},
		{"a vowel held at 126 Hz", func(rng *rand.Rand) []int16 { return over(rng, heldVowel(1, 126, 8000)) }},
		{"a rectifier's ripple at 2 x 51.2 Hz", func(rng *rand.Rand) []int16 {
			return keyUp(rng, 2, wandering(51.2, 0, 0, 15, rng, even))
		}},
	} {
		rng := rand.New(rand.NewSource(1))
		if rep, ok := run(New(), c.x(rng)).Report(0); ok && rep.OffGrid {
			t.Errorf("%s was named a generator's comb at %.2f Hz, %.1f dB", c.name, rep.F0, rep.Score)
		}
	}
}

// heldVowel is a vowel held at a steady pitch: the pitch's harmonics shaped
// by three formants (730, 1090 and 2440 Hz, an /a/), peaking at a.
func heldVowel(secs, pitch, a float64) []float64 {
	out := make([]float64, int(secs*audio.SampleRate))
	gain := func(f float64) float64 {
		g := 0.15
		for _, fm := range [][2]float64{{730, 90}, {1090, 110}, {2440, 170}} {
			g += math.Exp(-0.5 * math.Pow((f-fm[0])/fm[1], 2))
		}
		return g * 100 / f
	}
	var peak float64
	for i := range out {
		t := float64(i) / audio.SampleRate
		for k := 1; float64(k)*pitch < 3500; k++ {
			out[i] += gain(float64(k)*pitch) * math.Sin(2*math.Pi*float64(k)*pitch*t)
		}
		peak = math.Max(peak, math.Abs(out[i]))
	}
	for i := range out {
		out[i] *= a / peak
	}
	return out
}

// over lays sig over a quieted carrier between hiss, as keyUp does a comb.
func over(rng *rand.Rand, sig []float64) []int16 {
	return keyUp(rng, float64(len(sig))/audio.SampleRate, func(i int) float64 {
		if i < len(sig) {
			return sig[i]
		}
		return 0
	})
}

// Two far stations heard in one span, one with mains hum and one on a
// generator, or two generators, are two combs: the report names one of them,
// at the fundamental it has. A median over both named a comb at a
// fundamental neither had.
func TestHumMeterNamesOneCombOfTwo(t *testing.T) {
	for _, c := range [][2]float64{{50, 52}, {51, 52.5}, {60, 52}, {50, 61.5}} {
		for seed := int64(1); seed <= 3; seed++ {
			rng := rand.New(rand.NewSource(seed))
			x := append(keyUp(rng, 1, mains(c[0], 15, rng)), keyUp(rng, 1, mains(c[1], 15, rng))...)
			rep, ok := run(New(), x).Report(0)
			if !ok || (math.Abs(rep.F0-c[0]) > 0.05 && math.Abs(rep.F0-c[1]) > 0.05) {
				t.Errorf("%.1f then %.1f Hz (seed %d): report %.2f Hz, off-grid %v, ok %v; want one of the two",
					c[0], c[1], seed, rep.F0, rep.OffGrid, ok)
			}
		}
	}
}

// The second fit searches wider than it names, so that a comb below the
// ranges fits to its own fundamental and is not named: searched only inside
// them, a 42.5 Hz comb was named a 63.08 Hz generator's. 46.875 Hz is the
// modem's own carrier spacing. Whatever the grid fit makes of such a comb is
// its own and unchanged.
func TestHumMeterDoesNotNameACombBelowTheRanges(t *testing.T) {
	for _, f := range []float64{42.5, 46.875, 47.0, 47.3} {
		for seed := int64(1); seed <= 10; seed++ {
			for _, a := range []float64{15, 40} {
				rng := rand.New(rand.NewSource(seed))
				if rep, ok := run(New(), keyUp(rng, 3, mains(f, a, rng))).Report(0); ok && rep.OffGrid {
					t.Errorf("a %.3f Hz comb (seed %d, amplitude %.0f) was named a generator's at %.2f Hz",
						f, seed, a, rep.F0)
				}
			}
		}
	}
}

// The recordings: cuts from the stations that had the hum, whose keyups carry
// a 50 Hz comb in their leads, and two from August, on other hardware, with no
// comb anywhere in 213 and 238 s of frames, hiss and keyups. A recording that
// debug/ lacks is passed over, and a run that finds none of them skips: this
// is the only check of the meter against real audio, and a PASS that read
// nothing would say it had been made.
func TestHumMeterOnRecordings(t *testing.T) {
	read := 0
	for _, c := range []struct {
		file string
		hum  bool
	}{
		{"ofdm-first-keyup-over-hiss-20260928.wav", true},
		{"ofdm-connack-after-first-keyup-20260926.wav", true},
		// Two windows of comb, the fewest that report.
		{"ofdm-first-keyup-over-hiss-2-20260928.wav", true},
		{"ofdm-f4-after-failed-f3-20260925.wav", true},
		{"ofdm-ack-undecodable-session-20260807.wav", false},
		{"blocks32-undecodable-group-rx.wav", false},
	} {
		x, err := audio.ReadWAV(filepath.Join("..", "..", "debug", c.file))
		if err != nil {
			t.Logf("skipping %s: %v", c.file, err)
			continue
		}
		read++
		rep, ok := run(New(), x).Report(0)
		if ok != c.hum || (ok && rep.Grid != 50) {
			t.Errorf("%s: report grid %d, f0 %.2f, %.1f dB, %d of %d windows, ok %v; want hum %v on the 50 Hz grid",
				c.file, rep.Grid, rep.F0, rep.Score, rep.Hits, rep.Scored, ok, c.hum)
		}
	}
	if read == 0 {
		t.Skip("recording not in this checkout (none of the six); see docs/TESTING.md, Recordings")
	}
}

// A report takes two windows that show the comb, and the windows a muted
// receiver delivers, digital silence with no floor to measure against, are
// not counted among those scored — but they are audio all the same, so a
// minute of them ages a comb out of the last minute's report. Counted only in
// windows that were scored, a muted receiver kept a comb in "the last minute"
// for as long as it stayed muted.
func TestHumMeterReportRule(t *testing.T) {
	h := &Meter{windows: 10, loudAt: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9},
		hits: []humHit{{base: 50, f0: 50, score: 20, at: 3}}}
	if _, ok := h.Report(0); ok {
		t.Error("one window showing a comb made a report")
	}
	h.hits = append(h.hits, humHit{base: 50, f0: 50.02, score: 18, at: 4})
	if rep, ok := h.Report(0); !ok || rep.Grid != 50 || rep.Hits != 2 || rep.Score != 19 {
		t.Errorf("two windows: grid %d, score %.1f, hits %d, ok %v; want a report at 19 dB", rep.Grid, rep.Score, rep.Hits, ok)
	}
	if _, ok := h.Report(4); ok {
		t.Error("a report counted a window from before the span it was asked about")
	}
	silent := run(New(), make([]int16, 3*audio.SampleRate))
	if len(silent.loudAt) != 0 || silent.windows == 0 {
		t.Errorf("three seconds of digital silence: %d windows, %d of them scored; want them counted, none scored",
			silent.windows, len(silent.loudAt))
	}

	// An off-grid window counts only beside another within humOffPairHz,
	// and only beside one inside the span asked about: one outside it is
	// what Forget drops, and the report must not depend on it.
	off := &Meter{windows: 20, loudAt: []int{8, 9, 10, 11, 12, 13, 14, 15, 16, 17}}
	off.offs = []humHit{{base: 50, f0: 51.5, score: 20, at: 9}, {base: 50, f0: 51.52, score: 20, at: 10},
		{base: 50, f0: 51.5, score: 20, at: 13}, {base: 50, f0: 52.2, score: 20, at: 14}}
	if rep, ok := off.Report(0); !ok || !rep.OffGrid || rep.Hits != 2 || math.Abs(rep.F0-51.51) > 1e-9 {
		t.Errorf("windows 9 and 10 agree, 13 and 14 do not: %+v, ok %v; want an off-grid report of 2 windows at 51.51", rep, ok)
	}
	if rep, ok := off.Report(10); ok {
		t.Errorf("from window 10, its partner at 9 lies outside the span, and still made a report: %+v", rep)
	}
	off.offs = append(off.offs, humHit{base: 50, f0: 51.5, score: 20, at: 15}, humHit{base: 50, f0: 51.5, score: 20, at: 16})
	if rep, ok := off.Report(10); !ok || rep.Hits != 2 {
		t.Errorf("from window 10, only 15 and 16 pair inside the span: %d windows, ok %v; want 2", rep.Hits, ok)
	}

	rng := rand.New(rand.NewSource(4))
	m := run(New(), keyUp(rng, 2, mains(50.0, 15, rng)))
	if _, ok := m.Report(0); !ok {
		t.Fatal("the comb itself was not reported")
	}
	run(m, make([]int16, 70*audio.SampleRate))
	if rep, ok := m.Report(m.Since(time.Minute)); ok {
		t.Errorf("70 s of a muted receiver after the comb, and the last minute still reports it (%d windows)", rep.Hits)
	}
}

// A meter run for days keeps only what it is asked about: Forget drops the
// windows before a point on its clock, and a report over what is left is the
// same as before.
func TestHumMeterForgets(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	m := New()
	for i := 0; i < 5; i++ {
		run(m, keyUp(rng, 2, mains(50.0, 15, rng)))
	}
	from := m.Since(5 * time.Second)
	want, wantOK := m.Report(from)
	m.Forget(from)
	if len(m.loudAt) > WindowsIn(5*time.Second)+1 {
		t.Errorf("after forgetting all but the last 5 s, %d scored windows are held, want at most %d",
			len(m.loudAt), WindowsIn(5*time.Second)+1)
	}
	if got, ok := m.Report(from); ok != wantOK || got != want {
		t.Errorf("the report over the kept span changed when the rest was forgotten: %+v then %+v", want, got)
	}
}

// A comb that is not the grid's lines up with part of it: a comb at two
// thirds of the grid's fundamental with every even harmonic, one at four
// thirds with every other even one, and one of closely spaced lines with
// whatever falls inside the three bins a harmonic is scored over. The grid
// fit read each of these as mains, at a fundamental the audio does not hold:
// 33.3 Hz as 49.94, 40 as 59.98, 47.7 as 59.96, 66.7 as 50.02, 80 as 59.96.
// A CTCSS tone's harmonics are such a comb, 67.0 and 79.7 Hz among them.
// What such a comb has and mains hum has not is lines the grid does not
// account for, at least as many as the grid's own that it lights.
func TestHumMeterDoesNotNameAnotherCombMains(t *testing.T) {
	for _, f := range []float64{31.5, 33.3, 36.4, 40, 43.6, 47.6, 47.7, 47.8, 66.7, 67.0, 79.7, 80} {
		for seed := int64(1); seed <= 3; seed++ {
			for _, a := range []float64{15, 40, 300} {
				rng := rand.New(rand.NewSource(seed))
				if rep, ok := run(New(), keyUp(rng, 2, mains(f, a, rng))).Report(0); ok {
					t.Errorf("a %.1f Hz comb (seed %d, amplitude %.0f) was reported: %.2f Hz, off-grid %v, %.1f dB in %d windows",
						f, seed, a, rep.F0, rep.OffGrid, rep.Score, rep.Hits)
				}
			}
		}
	}
}

// Two combs at once, neither on the grid, are two sets of lines, and the
// grid fit found a third comb between them: 51 with 52.5 Hz read as 49.90 Hz
// mains, 52 with 48 as 59.98, 51.2 with 48.7 as 59.80. The report names one
// of the two or nothing.
func TestHumMeterNamesNoCombBetweenTwo(t *testing.T) {
	for _, c := range [][2]float64{{51, 52.5}, {52, 48}, {51.2, 48.7}, {48.5, 51.5}, {58.5, 61.5}} {
		for seed := int64(1); seed <= 3; seed++ {
			rng := rand.New(rand.NewSource(seed))
			m1, m2 := mains(c[0], 15, rng), mains(c[1], 15, rng)
			rep, ok := run(New(), keyUp(rng, 2, func(i int) float64 { return m1(i) + m2(i) })).Report(0)
			if ok && math.Abs(rep.F0-c[0]) > 0.05 && math.Abs(rep.F0-c[1]) > 0.05 {
				t.Errorf("%.1f with %.1f Hz (seed %d): report %.2f Hz, off-grid %v; want one of the two or none",
					c[0], c[1], seed, rep.F0, rep.OffGrid)
			}
		}
	}
}

// A vowel held steady at 98 Hz was reported as 50.11 Hz mains: its harmonics
// near 2.2 kHz fall on the grid's. It has more lines the grid does not
// account for than lines it does.
func TestHumMeterDoesNotNameAVoiceMains(t *testing.T) {
	for _, pitch := range []float64{96, 97, 98, 99, 101, 103, 104} {
		rng := rand.New(rand.NewSource(1))
		if rep, ok := run(New(), over(rng, heldVowel(1, pitch, 8000))).Report(0); ok {
			t.Errorf("a vowel held at %.0f Hz was reported: %.2f Hz, off-grid %v, %.1f dB", pitch, rep.F0, rep.OffGrid, rep.Score)
		}
	}
}

// What the meter still gets wrong, pinned so that it is known and so that a
// change which cures one of these says so. Each case fails when its misread
// goes away: delete the case then, and its sentence in Meter's comment.
//
//   - A vowel held steady at 102 Hz reads as 49.84 Hz mains. Its harmonics
//     near 1.1 and 2.2 kHz light ten of the grid's lines and leave eight to
//     ten lines over, a few short of what sets another comb aside.
//   - A vowel at 100 Hz, or any even-only comb within 0.4 Hz of 100 or 120,
//     is a rectifier's ripple on the grid to this meter, and nothing in the
//     spectrum says otherwise.
//   - A chord held in exact tune over a root inside the off-grid ranges is a
//     comb at that root, and is named a generator's.
func TestHumMeterKnownMisreads(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	if rep, ok := run(New(), over(rng, heldVowel(1, 102, 8000))).Report(0); !ok || rep.OffGrid || rep.Grid != 50 {
		t.Errorf("a vowel held at 102 Hz: report %.2f Hz, off-grid %v, ok %v; it used to read as 50 Hz mains", rep.F0, rep.OffGrid, ok)
	}
	rng = rand.New(rand.NewSource(1))
	if rep, ok := run(New(), over(rng, heldVowel(1, 100, 8000))).Report(0); !ok || rep.OffGrid || rep.Grid != 50 {
		t.Errorf("a vowel held at 100 Hz: report %.2f Hz, off-grid %v, ok %v; it used to read as 50 Hz mains", rep.F0, rep.OffGrid, ok)
	}
	// A 2:3:4:5:6 chord over a 51 Hz root: every note's harmonics are
	// harmonics of the root.
	rng = rand.New(rand.NewSource(1))
	var notes []func(int) float64
	for _, n := range []float64{2, 3, 4, 5, 6} {
		notes = append(notes, mains(51*n, 15, rng))
	}
	chord := func(i int) float64 {
		var v float64
		for _, n := range notes {
			v += n(i)
		}
		return v
	}
	if rep, ok := run(New(), keyUp(rng, 2, chord)).Report(0); !ok || !rep.OffGrid || math.Abs(rep.F0-51) > 0.05 {
		t.Errorf("a chord in tune over 51 Hz: report %.2f Hz, off-grid %v, ok %v; it used to be named a generator's comb at its root",
			rep.F0, rep.OffGrid, ok)
	}
}

// The measurement behind anotherComb's figures. Not a test of anything: it
// puts a true comb, every harmonic, under a two-second keyup at each
// fundamental from 30 to 130 Hz in 0.1 Hz steps, once at each of the three
// amplitudes the tests above use, and prints how many the meter names at a
// fundamental they do not have. It runs only when asked:
//
//	STERNA_HUM_SWEEP=1 go test -run TestHumAliasSweep -v ./internal/hum
//
// A report is right when it names the comb's fundamental, or half of it, to
// 0.1 Hz: a comb at 100.0 Hz is the even half of a 50 Hz grid's, and the
// meter says 50. Anything else it reports is misnamed, on the grid or off it.
//
// The counts hang on that 0.1 Hz. Combs at 99.4, 100.6, 119.4 and 120.6 Hz
// are reported at the end of the fit's reach, 49.80, 50.20, 59.80 and 60.20,
// which is 0.1 Hz from half their fundamental exactly, and they count as
// right. Judged to 0.05 Hz they and five more (99.5, 100.5, 119.5, 120.2
// and 120.5) count as misnamed: 15, 20 and 21 on this rule where 0.1 Hz
// gives 6, 11 and 12, and 125, 184 and 257 before the rule where it gives
// 116, 175 and 248. The rule's effect is the same 109, 164 and 236 either
// way.
// The combs it has to report, whatever else changes, are the ones on a grid:
// within the 0.2 Hz the fit reaches of 50 or 60 Hz, or of twice that of 100
// or 120.
func TestHumAliasSweep(t *testing.T) {
	if os.Getenv("STERNA_HUM_SWEEP") == "" {
		t.Skip("a measurement, not a test: set STERNA_HUM_SWEEP=1")
	}
	for _, a := range []float64{15, 40, 300} {
		reported, misnamed, asMains, onGrid, onGridNamed := 0, 0, 0, 0, 0
		var which, unnamed []string
		for step := 300; step <= 1300; step++ {
			f := float64(step) / 10
			grid := math.Abs(f-50) <= 0.2 || math.Abs(f-60) <= 0.2 || math.Abs(f-100) <= 0.4 || math.Abs(f-120) <= 0.4
			if grid {
				onGrid++
			}
			rng := rand.New(rand.NewSource(1))
			rep, ok := run(New(), keyUp(rng, 2, mains(f, a, rng))).Report(0)
			// A hair over 0.1, so that the four combs reported exactly 0.1 Hz
			// from half their fundamental do not fall either side by rounding.
			const tol = 0.1 + 1e-6
			right := ok && (math.Abs(rep.F0-f) <= tol || math.Abs(rep.F0-f/2) <= tol)
			if grid && right {
				onGridNamed++
			} else if grid {
				unnamed = append(unnamed, fmt.Sprintf("%.1f", f))
			}
			if !ok {
				continue
			}
			reported++
			if right {
				continue
			}
			misnamed++
			kind := "off-grid"
			if !rep.OffGrid {
				asMains++
				kind = "mains"
			}
			which = append(which, fmt.Sprintf("%.1f as %.2f %s", f, rep.F0, kind))
		}
		t.Logf("amplitude %.0f: 1001 combs, %d reported, %d misnamed (%d of them as mains); on a grid %d, named right %d",
			a, reported, misnamed, asMains, onGrid, onGridNamed)
		t.Logf("amplitude %.0f misnamed: %s", a, strings.Join(which, "; "))
		t.Logf("amplitude %.0f on a grid and not named right: %s", a, strings.Join(unnamed, ", "))
	}
}
