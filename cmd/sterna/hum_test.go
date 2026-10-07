package main

import (
	"math"
	"math/rand"
	"os/exec"
	"path/filepath"
	"runtime"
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

func run(h *humMeter, x []int16) *humMeter {
	for _, s := range x {
		h.add(s)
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
		base, f0, score, hits, scored, ok := run(newHumMeter(), x).report(0)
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
	} {
		h := run(newHumMeter(), c.x)
		if base, f0, score, hits, scored, ok := h.report(0); ok {
			t.Errorf("%s: reported a %d Hz grid comb at %.2f Hz, %.1f dB, in %d of %d windows",
				c.name, base, f0, score, hits, scored)
		}
	}
}

// The recordings: cuts from the stations that had the hum, whose keyups carry
// a 50 Hz comb in their leads, and two from August, on other hardware, with no
// comb anywhere in 213 and 238 s of frames, hiss and keyups. Skipped where
// debug/ lacks them.
func TestHumMeterOnRecordings(t *testing.T) {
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
		base, f0, score, hits, scored, ok := run(newHumMeter(), x).report(0)
		if ok != c.hum || (ok && base != 50) {
			t.Errorf("%s: report base %d, f0 %.2f, %.1f dB, %d of %d windows, ok %v; want hum %v on the 50 Hz grid",
				c.file, base, f0, score, hits, scored, ok, c.hum)
		}
	}
}

// The line reaches the operator: `sterna levels` reading a recording with the
// comb says so, and reading one without says nothing about hum.
func TestLevelsNamesMainsHum(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	rng := rand.New(rand.NewSource(3))
	for _, c := range []struct {
		name string
		x    []int16
		want bool
	}{
		{"hum", keyUp(rng, 2, mains(50.01, 15, rng)), true},
		{"clean", keyUp(rng, 2, func(int) float64 { return 0 }), false},
	} {
		wav := filepath.Join(dir, c.name+".wav")
		if err := audio.WriteWAV(wav, c.x); err != nil {
			t.Fatal(err)
		}
		out, _ := exec.Command(bin, "levels", "-audio", "wav", "-in", wav, "-plain").CombinedOutput()
		got := strings.Contains(string(out), "hum: a 50.")
		if got != c.want {
			t.Errorf("%s recording: hum line present %v, want %v\n%s", c.name, got, c.want, out)
		}
	}
}

// A report takes two windows that show the comb, and the windows a muted
// receiver delivers, digital silence with no floor to measure against, are
// not counted among those scored — but they are audio all the same, so a
// minute of them ages a comb out of the last minute's report. Counted only in
// windows that were scored, a muted receiver kept a comb in "the last minute"
// for as long as it stayed muted.
func TestHumMeterReportRule(t *testing.T) {
	h := &humMeter{windows: 10, loudAt: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9},
		hits: []humHit{{base: 50, f0: 50, score: 20, at: 3}}}
	if _, _, _, _, _, ok := h.report(0); ok {
		t.Error("one window showing a comb made a report")
	}
	h.hits = append(h.hits, humHit{base: 50, f0: 50.02, score: 18, at: 4})
	if base, _, score, hits, _, ok := h.report(0); !ok || base != 50 || hits != 2 || score != 19 {
		t.Errorf("two windows: base %d, score %.1f, hits %d, ok %v; want a report at 19 dB", base, score, hits, ok)
	}
	if _, _, _, _, _, ok := h.report(4); ok {
		t.Error("a report counted a window from before the span it was asked about")
	}
	silent := run(newHumMeter(), make([]int16, 3*audio.SampleRate))
	if len(silent.loudAt) != 0 || silent.windows == 0 {
		t.Errorf("three seconds of digital silence: %d windows, %d of them scored; want them counted, none scored",
			silent.windows, len(silent.loudAt))
	}

	rng := rand.New(rand.NewSource(4))
	m := run(newHumMeter(), keyUp(rng, 2, mains(50.0, 15, rng)))
	if _, _, _, _, _, ok := m.report(0); !ok {
		t.Fatal("the comb itself was not reported")
	}
	run(m, make([]int16, 70*audio.SampleRate))
	lastMinute := m.windows - int(time.Minute/(time.Second*humHop/audio.SampleRate))
	if _, _, _, hits, _, ok := m.report(lastMinute); ok {
		t.Errorf("70 s of a muted receiver after the comb, and the last minute still reports it (%d windows)", hits)
	}
}
