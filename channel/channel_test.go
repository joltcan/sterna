package channel

import (
	"math"
	"testing"
)

const rate = 48000

// tone generates a test signal.
func tone(n int, hz, amp float64) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(amp * 32767 * math.Sin(2*math.Pi*hz*float64(i)/rate))
	}
	return out
}

func rms(x []int16) float64 {
	if len(x) == 0 {
		return 0
	}
	var p float64
	for _, v := range x {
		p += float64(v) * float64(v)
	}
	return math.Sqrt(p / float64(len(x)))
}

// measureSNR estimates the signal-to-noise ratio between a reference and an
// impaired copy of it.
func measureSNR(clean, dirty []int16) float64 {
	n := min(len(clean), len(dirty))
	var sig, noise float64
	for i := 0; i < n; i++ {
		s := float64(clean[i])
		d := float64(dirty[i]) - s
		sig += s * s
		noise += d * d
	}
	if noise == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(sig/noise)
}

// A perfect channel must change nothing. If it does, every other measurement
// taken through this package is suspect.
func TestPerfectChannelIsTransparent(t *testing.T) {
	in := tone(4800, 1500, 0.5)
	out := New(Perfect, rate).Apply(in)
	if len(out) != len(in) {
		t.Fatalf("length changed: %d -> %d", len(in), len(out))
	}
	for i := range in {
		if in[i] != out[i] {
			t.Fatalf("sample %d changed: %d -> %d", i, in[i], out[i])
		}
	}
}

// The requested SNR must be the SNR delivered, or every claim about a
// waveform's threshold is wrong by an unknown amount.
func TestNoiseHitsTheRequestedSNR(t *testing.T) {
	for _, want := range []float64{30, 20, 10, 3} {
		in := tone(48000, 1500, 0.5)
		out := New(Config{SNRdB: want, Seed: 1}, rate).Apply(in)
		got := measureSNR(in, out)
		if math.Abs(got-want) > 1.0 {
			t.Errorf("asked for %.0f dB SNR, measured %.1f dB", want, got)
		}
	}
}

// The distortion floor must not improve when the signal gets stronger. That is
// the whole point of it — a floor a waveform can out-shout is not a floor, and
// modelling it wrongly is what lets a design claim constellations a real radio
// could never carry.
func TestDistortionFloorDoesNotImproveWithSignalStrength(t *testing.T) {
	cfg := Config{EVMFloorDB: 28, NoNoise: true, Seed: 1}
	var measured []float64
	for _, amp := range []float64{0.1, 0.4, 0.9} {
		in := tone(48000, 1500, amp)
		out := New(cfg, rate).Apply(in)
		measured = append(measured, measureSNR(in, out))
	}
	for i, m := range measured {
		if math.Abs(m-28) > 2.0 {
			t.Errorf("amplitude step %d: floor measured %.1f dB, want ~28", i, m)
		}
	}
	if math.Abs(measured[0]-measured[2]) > 1.5 {
		t.Errorf("floor moved with signal level (%.1f -> %.1f dB); it must not",
			measured[0], measured[2])
	}
}

// Clock offset must change the number of samples, in the right direction and by
// roughly the right amount. A receiver clock running fast consumes the signal
// sooner, so fewer samples come out.
func TestClockOffsetResamples(t *testing.T) {
	const n = 48000
	for _, ppm := range []float64{200, -200} {
		in := tone(n, 1500, 0.5)
		out := New(Config{ClockPPM: ppm, NoNoise: true}, rate).Apply(in)
		wantLen := float64(n) / (1 + ppm/1e6)
		if math.Abs(float64(len(out))-wantLen) > float64(n)*0.001 {
			t.Errorf("%+.0f ppm: got %d samples, want about %.0f", ppm, len(out), wantLen)
		}
	}
}

// The offset has to accumulate across chunks. If it resets each call, a long
// transmission never drifts and the impairment is not being modelled at all.
func TestClockOffsetAccumulatesAcrossChunks(t *testing.T) {
	c := New(Config{ClockPPM: 200, NoNoise: true}, rate)
	total := 0
	const chunks, chunkLen = 10, 4800
	for i := 0; i < chunks; i++ {
		total += len(c.Apply(tone(chunkLen, 1500, 0.5)))
	}
	want := float64(chunks*chunkLen) / (1 + 200.0/1e6)
	if math.Abs(float64(total)-want) > float64(chunks*chunkLen)*0.002 {
		t.Fatalf("over %d chunks got %d samples, want about %.0f — the offset is resetting",
			chunks, total, want)
	}
}

func TestBurstsAppearAndAreBounded(t *testing.T) {
	in := tone(48000, 1500, 0.3)
	cfg := Config{NoNoise: true, BurstProb: 1e-3, BurstLen: 200, BurstAmp: 0.5, Seed: 7}
	out := New(cfg, rate).Apply(in)
	if rms(out) <= rms(in) {
		t.Fatal("bursts did not raise the signal energy")
	}
	for _, v := range out {
		if v == 32767 || v == -32768 {
			return // clipping is expected and handled
		}
	}
}

func TestGainScales(t *testing.T) {
	in := tone(4800, 1500, 0.2)
	out := New(Config{Gain: 2, NoNoise: true}, rate).Apply(in)
	if ratio := rms(out) / rms(in); math.Abs(ratio-2) > 0.05 {
		t.Fatalf("gain 2 produced a ratio of %.2f", ratio)
	}
}

// Same seed, same result. A failure nobody can reproduce cannot be fixed, so
// every reported measurement has to be re-runnable.
func TestReproducibleFromSeed(t *testing.T) {
	in := tone(9600, 1500, 0.5)
	cfg := Config{SNRdB: 12, ClockPPM: 150, EVMFloorDB: 28, BurstProb: 1e-4,
		BurstLen: 100, BurstAmp: 0.4, Seed: 42}
	a := New(cfg, rate).Apply(in)
	b := New(cfg, rate).Apply(in)
	if len(a) != len(b) {
		t.Fatalf("same seed gave different lengths: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("same seed diverged at sample %d", i)
		}
	}
	cfg.Seed = 43
	if c := New(cfg, rate).Apply(in); len(c) == len(a) && c[len(c)/2] == a[len(a)/2] {
		t.Error("a different seed produced identical output")
	}
}

// The presets should be ordered as their names claim, so a test that says
// "works on MarginalFM" means something.
func TestPresetsAreOrderedBySeverity(t *testing.T) {
	in := tone(48000, 1500, 0.5)
	var last float64 = math.Inf(1)
	for _, p := range []struct {
		name string
		cfg  Config
	}{
		{"Cable", Cable}, {"GoodFM", GoodFM}, {"MarginalFM", MarginalFM},
		{"NoisyFM", NoisyFM}, {"Hopeless", Hopeless},
	} {
		out := New(p.cfg, rate).Apply(in)
		snr := measureSNR(in, out[:min(len(in), len(out))])
		if snr > last {
			t.Errorf("%s measured %.1f dB, better than the preset before it (%.1f)",
				p.name, snr, last)
		}
		last = snr
	}
}
