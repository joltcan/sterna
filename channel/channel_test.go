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

// Clock offset must change the number of samples, in the direction
// Config.ClockPPM states and by the amount: a positive offset brings fewer
// samples out than went in, n/(1+ppm/1e6) of them.
//
// The bar was a thousandth of the input, 48 samples, around a change of 10
// at the 200 ppm it was tried at, so this passed with the sign turned and
// with no resampling at all; and the comment it held said a positive
// offset was a receiver clock running fast, which makes more samples, not
// fewer (test audit 2026-12-28). The counts below are the ones measured.
func TestClockOffsetResamples(t *testing.T) {
	const n = 48000
	for _, c := range []struct {
		ppm  float64
		want int
	}{
		{1000, 47952},
		{-1000, 48048},
		{200, 47990},
		{-200, 48009},
	} {
		in := tone(n, 1500, 0.5)
		out := New(Config{ClockPPM: c.ppm, NoNoise: true}, rate).Apply(in)
		// One sample of slack for where the last read position lands.
		if d := len(out) - c.want; d < -1 || d > 1 {
			t.Errorf("%+.0f ppm: %d samples in, %d out, want %d", c.ppm, n, len(out), c.want)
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

// binPower returns the power of x at one frequency, by correlating against a
// complex exponential there. With an integer number of cycles in the window
// neighbouring bins are orthogonal, so this is a clean single-bin DFT and does
// not need a window function.
func binPower(x []int16, hz float64) float64 {
	var re, im float64
	for i, v := range x {
		th := 2 * math.Pi * hz * float64(i) / rate
		re += float64(v) * math.Cos(th)
		im += float64(v) * math.Sin(th)
	}
	n := float64(len(x))
	return (re*re + im*im) / (n * n)
}

// envelopeSwing returns the ratio of the loudest short window to the quietest,
// in dB. A constant-envelope signal scores near zero.
func envelopeSwing(x []int16, window int) float64 {
	lo, hi := math.Inf(1), 0.0
	for i := 0; i+window <= len(x); i += window {
		r := rms(x[i : i+window])
		lo, hi = math.Min(lo, r), math.Max(hi, r)
	}
	if lo <= 0 {
		return math.Inf(1)
	}
	return 20 * math.Log10(hi/lo)
}

// A frequency offset must move the signal to one new frequency, not smear it
// across two.
//
// This is the test that would have caught the bug that inverted a waveform
// comparison. The old mixer multiplied by a real cosine, putting equal energy
// at f-offset and f+offset; their sum is amplitude modulation, which is a far
// harsher impairment than a frequency error and one that punishes multi-carrier
// waveforms specifically. Every test in this file passed while that was true,
// because they all described the implementation instead of the requirement.
func TestFrequencyOffsetProducesOneSidebandNotTwo(t *testing.T) {
	const f0, offset = 1500.0, 200.0
	in := tone(48000+hilbertLen, f0, 0.5)
	out := New(Config{FreqOffsetHz: offset, NoNoise: true}, rate).Apply(in)
	// Skip the filter's ramp-in, and keep a whole number of seconds so the
	// bins stay orthogonal.
	settled := out[hilbertLen : hilbertLen+48000]

	wanted := binPower(settled, f0+offset)
	image := binPower(settled, f0-offset)
	rejection := 10 * math.Log10(wanted/image)
	if rejection < 30 {
		t.Errorf("image rejection is only %.1f dB: %.0f Hz has power %.3g and the "+
			"unwanted image at %.0f Hz has %.3g. A real mixer would leave nothing there",
			rejection, f0+offset, wanted, f0-offset, image)
	}
	// And the energy really did move, rather than staying put.
	if stayed := binPower(settled, f0); wanted/stayed < 100 {
		t.Errorf("the signal did not shift: %.0f Hz still holds %.3g against %.3g at %.0f Hz",
			f0, stayed, wanted, f0+offset)
	}
}

// Shifting a constant-envelope signal in frequency must leave the envelope
// constant. The broken mixer drove it to zero twice per offset cycle, which is
// how it managed to look like a 4.6 dB inter-carrier impairment.
func TestFrequencyOffsetPreservesTheEnvelope(t *testing.T) {
	in := tone(48000, 1500, 0.5)
	out := New(Config{FreqOffsetHz: 20, NoNoise: true}, rate).Apply(in)
	if swing := envelopeSwing(out[hilbertLen:], 480); swing > 1.0 {
		t.Errorf("envelope swings by %.1f dB across the transmission; a frequency "+
			"offset must not change amplitude at all", swing)
	}
}

// Fading is a real impairment and is still available — under its own name,
// where a reader can see it in the config and a receiver design can account
// for it.
func TestFadeIsAvailableSeparatelyAndDoesMoveTheEnvelope(t *testing.T) {
	in := tone(48000, 1500, 0.5)
	out := New(Config{FadeHz: 5, FadeDepth: 0.9, NoNoise: true}, rate).Apply(in)
	if swing := envelopeSwing(out, 480); swing < 10 {
		t.Errorf("a 90%% fade only moved the envelope %.1f dB", swing)
	}
}

// Audio arrives from a sound card in chunks, never as one buffer, so the
// channel has to give the same answer either way. Anything held in a filter or
// a resample position has to survive the boundary.
func TestChunkedDeliveryEqualsOneShot(t *testing.T) {
	// Every stateful impairment belongs in here. The band limit and the tilt
	// were both absent when this test was written, so for a while it proved
	// chunk-invariance only of the resampler and the Hilbert history — and a
	// filter that resets per chunk is precisely how an impairment goes
	// silently missing in this package's history.
	cfg := Config{
		ClockPPM: 200, FreqOffsetHz: 12, EVMFloorDB: 0, NoNoise: true, Seed: 9,
		PassbandLowHz: 300, PassbandHighHz: 3000, PassbandTiltDB: 6,
	}
	const total = 24000
	in := tone(total, 1500, 0.5)

	oneShot := New(cfg, rate).Apply(in)
	for _, chunk := range []int{256, 1024, 4800} {
		c := New(cfg, rate)
		var got []int16
		for i := 0; i < total; i += chunk {
			got = append(got, c.Apply(in[i:min(i+chunk, total)])...)
		}
		if len(got) != len(oneShot) {
			t.Errorf("chunk %d: produced %d samples, one shot produced %d",
				chunk, len(got), len(oneShot))
			continue
		}
		for i := range got {
			if got[i] != oneShot[i] {
				t.Errorf("chunk %d: diverges from the one-shot result at sample %d (%d vs %d)",
					chunk, i, got[i], oneShot[i])
				break
			}
		}
	}
}

// The clock offset must be exactly the offset that was asked for.
//
// The previous version dropped the fractional part of its read position at
// every chunk boundary, losing most of a sample each time. At 2400-sample
// chunks that is about 400 ppm of extra slip on top of the configured value —
// twice the worst real hardware — and it was invisible because it looked
// exactly like the impairment being requested. Feeding the same stream at
// several chunk sizes is what exposes it: a real clock error does not care how
// the audio is delivered.
func TestClockOffsetIsIndependentOfChunkSize(t *testing.T) {
	const total, ppm = 48000, 200.0
	want := float64(total) / (1 + ppm/1e6)
	in := tone(total, 1500, 0.5)
	for _, chunk := range []int{240, 2400, 48000} {
		c := New(Config{ClockPPM: ppm, NoNoise: true}, rate)
		got := 0
		for i := 0; i < total; i += chunk {
			got += len(c.Apply(in[i:min(i+chunk, total)]))
		}
		// One sample of slack for where the final read position lands; the bug
		// this guards against costs one sample per chunk, which at 240-sample
		// chunks is 200 samples.
		if math.Abs(float64(got)-want) > 2 {
			t.Errorf("chunk %d: %d samples out, want %.0f — the offset depends on "+
				"chunk size, so it is not modelling a clock", chunk, got, want)
		}
	}
}

// A limiter has to cost a peaky signal more than a flat one of the same power.
// Without that, lowering peak-to-average ratio buys nothing measurable here and
// any design decision made for PAPR is untestable.
func TestClippingPunishesPeakySignalsMore(t *testing.T) {
	const n = 24000
	targetRMS := 0.25 * 32767.0

	// A square wave has a crest factor of 1: every sample is at the peak.
	flat := make([]int16, n)
	for i := range flat {
		if (i/16)%2 == 0 {
			flat[i] = int16(targetRMS)
		} else {
			flat[i] = -int16(targetRMS)
		}
	}
	// Eight tones at spread frequencies add up to something far peakier, then
	// gets scaled to the same RMS so only the peaks differ.
	peaky := make([]int16, n)
	raw := make([]float64, n)
	for i := range raw {
		var v float64
		for k := 1; k <= 8; k++ {
			v += math.Sin(2*math.Pi*float64(300*k)*float64(i)/rate + float64(k))
		}
		raw[i] = v
	}
	var p float64
	for _, v := range raw {
		p += v * v
	}
	scale := targetRMS / math.Sqrt(p/float64(n))
	for i := range peaky {
		peaky[i] = int16(raw[i] * scale)
	}

	// Sanity: the two really do differ in crest factor, or the test proves
	// nothing about clipping.
	crest := func(x []int16) float64 {
		peak := 0.0
		for _, v := range x {
			peak = math.Max(peak, math.Abs(float64(v)))
		}
		return peak / rms(x)
	}
	if crest(peaky) < 2*crest(flat) {
		t.Fatalf("the fixture is wrong: crest factors are %.2f and %.2f",
			crest(peaky), crest(flat))
	}

	// Clip between the two peaks, so the flat signal passes untouched.
	cfg := Config{ClipLevel: 0.4, NoNoise: true}
	flatLoss := measureSNR(flat, New(cfg, rate).Apply(flat))
	peakyLoss := measureSNR(peaky, New(cfg, rate).Apply(peaky))
	// Absolute first: the limiter has to actually do something. Without this
	// the comparison below passes vacuously when there is no limiter at all,
	// because an untouched signal scores infinite SNR at both crest factors
	// and "Inf is not 10 dB worse than Inf".
	if peakyLoss > 40 {
		t.Errorf("the peaky signal came through at %.1f dB — the limiter did nothing, "+
			"so peak-to-average ratio is still unmeasurable here", peakyLoss)
	}
	if peakyLoss > flatLoss-10 {
		t.Errorf("clipping cost the peaky signal %.1f dB and the flat one %.1f dB; "+
			"a limiter must punish crest factor or PAPR cannot be measured here",
			peakyLoss, flatLoss)
	}
}

// randomDegradation measures only what the channel adds at random — noise,
// distortion floor and bursts — by comparing against the same channel with the
// random parts switched off.
//
// It deliberately does not measure the deterministic impairments. A frequency
// offset, a clock error and a fade are things a receiver tracks rather than
// suffers, they are checked by their own tests above, and folding them into one
// scalar is what made the old severity numbers meaningless: comparing a
// correctly shifted signal against the unshifted input reports a catastrophic
// SNR for a channel that is barely impaired at all.
func randomDegradation(cfg Config, in []int16) float64 {
	quiet := cfg
	quiet.NoNoise, quiet.EVMFloorDB, quiet.BurstProb = true, 0, 0
	ref := New(quiet, rate).Apply(in)
	got := New(cfg, rate).Apply(in)
	return measureSNR(ref, got[:min(len(ref), len(got))])
}

// The presets should be ordered as their names claim, so a test that says
// "works on MarginalFM" means something.
func TestPresetsAreOrderedBySeverity(t *testing.T) {
	in := tone(48000, 1500, 0.5)
	last := math.Inf(1)
	for _, p := range []struct {
		name string
		cfg  Config
	}{
		{"Cable", Cable}, {"GoodFM", GoodFM}, {"MarginalFM", MarginalFM},
		{"NoisyFM", NoisyFM}, {"Hopeless", Hopeless},
	} {
		snr := randomDegradation(p.cfg, in)
		t.Logf("%-11s %6.1f dB", p.name, snr)
		if snr > last {
			t.Errorf("%s measured %.1f dB, better than the preset before it (%.1f)",
				p.name, snr, last)
		}
		last = snr
	}
}

// Two impairments both need the analytic signal, and for a while they shared
// one transformer. Each chunk then ran two process calls through it, so the
// history the frequency offset saw on the next chunk was the tail of the
// phase-noise-rotated signal rather than of its own input — a discontinuity at
// every chunk boundary, invisible until a configuration turned both on, and
// then indistinguishable from a channel effect.
//
// Chunk-invariance is the property that catches it: with one transformer the
// chunked run diverges from the one-shot run, with two it does not.
func TestFrequencyOffsetAndPhaseNoiseDoNotShareState(t *testing.T) {
	cfg := Config{
		FreqOffsetHz: 12, PhaseNoiseDegRMS: 4, PhaseNoiseCornerHz: 30,
		NoNoise: true, Seed: 5,
	}
	const total = 24000
	in := tone(total, 1500, 0.5)

	oneShot := New(cfg, rate).Apply(in)
	c := New(cfg, rate)
	var got []int16
	for i := 0; i < total; i += 1024 {
		hi := i + 1024
		if hi > total {
			hi = total
		}
		got = append(got, c.Apply(in[i:hi])...)
	}
	if len(got) != len(oneShot) {
		t.Fatalf("chunked delivered %d samples, one-shot %d", len(got), len(oneShot))
	}
	for i := range got {
		if got[i] != oneShot[i] {
			t.Fatalf("chunked and one-shot diverge at sample %d (%d vs %d): the two "+
				"analytic-signal users are sharing history again",
				i, got[i], oneShot[i])
		}
	}
}
