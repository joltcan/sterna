package channel

import (
	"math"
	"testing"
)

// The rate is per MINUTE, and reading it as per second or per sample would be
// an easy mistake to make and a hard one to notice: the impairment would still
// fire, still look plausible, and be wrong by four or six orders of magnitude.
func TestExcisionRateIsPerMinute(t *testing.T) {
	const (
		rate    = 48000
		seconds = 20
		cut     = 300
	)
	in := make([]int16, rate*seconds)
	for i := range in {
		in[i] = int16(1 + i%30000) //nolint:gosec // bounded by the modulus
	}

	// Twenty seconds at 60 per minute is 20 expected excisions per run, so
	// about 800 across 40 runs. The bounds are loose on purpose: this asserts
	// the unit, not that the generator is precisely Poisson.
	lost := 0
	for seed := int64(0); seed < 40; seed++ {
		c := New(Config{NoNoise: true, ExcisionsPerMinute: 60, ExcisionSamples: cut, Seed: seed}, rate)
		lost += len(in) - len(c.Apply(in))
	}
	got := float64(lost) / cut
	if got < 500 || got > 1200 {
		t.Errorf("40 runs of 20 s at 60/min lost %.0f excisions' worth, expected around 800; "+
			"the rate is being read in the wrong unit", got)
	}
}

// One excision, examined closely: it must remove exactly the length it claims,
// leave no gap or level step behind, and shift everything after it early by
// exactly that much.
//
// The last part is why the impairment defeats the receiver. Every timing knob
// in this package is smooth by construction -- ClockPPM a constant ratio,
// FreqDriftHzPerSec a ramp, PhaseNoiseDegRMS a filtered wander -- so a
// receiver may track timing with a smooth model and be right about all of
// them. It follows this one perfectly up to the step and is wrong by 300
// samples immediately after, with nothing in the signal to say so.
func TestOneExcisionIsASeamlessShift(t *testing.T) {
	const (
		rate = 48000
		cut  = 300
	)
	in := make([]int16, rate)
	for i := range in {
		in[i] = int16(math.Round(10000 * math.Sin(2*math.Pi*1000*float64(i)/rate)))
	}

	// Find a seed where exactly one excision fired and completed, so the
	// arithmetic below is about one event rather than a sum of several.
	var out []int16
	seed := int64(-1)
	for s := int64(0); s < 200 && seed < 0; s++ {
		c := New(Config{NoNoise: true, ExcisionsPerMinute: 60, ExcisionSamples: cut, Seed: s}, rate)
		if o := c.Apply(in); len(in)-len(o) == cut {
			out, seed = o, s
		}
	}
	if seed < 0 {
		t.Fatal("no seed in 200 produced exactly one complete excision in one second at 60/min")
	}

	// Everything before the excision is untouched.
	d := 0
	for d < len(out) && out[d] == in[d] {
		d++
	}
	if d == len(out) {
		t.Fatalf("seed %d: %d samples vanished without the stream ever diverging", seed, cut)
	}
	// And everything after it is the input, early by exactly the excised
	// amount. No interpolation, no fade, no gap: a clean splice.
	for i := d; i < len(out); i++ {
		if out[i] != in[i+cut] {
			t.Fatalf("seed %d: after the splice at %d, output[%d]=%d but input[%d]=%d — "+
				"the excision is not a clean shift", seed, d, i, out[i], i+cut, in[i+cut])
		}
	}
	t.Logf("seed %d: %d samples spliced out at %d, remainder shifted early by exactly that much",
		seed, cut, d)
}

// Off by default, and off is genuinely off. Every other run in this package,
// and every eval baseline, must be unaffected by the existence of this knob.
func TestExcisionIsOffUnlessBothKnobsAreSet(t *testing.T) {
	in := make([]int16, 48000)
	for i := range in {
		in[i] = int16(1 + i%30000) //nolint:gosec // bounded by the modulus
	}
	for _, cfg := range []Config{
		{NoNoise: true},
		{NoNoise: true, ExcisionsPerMinute: 6000},                     // no length
		{NoNoise: true, ExcisionSamples: 300},                         // no rate
		{NoNoise: true, ExcisionsPerMinute: -1, ExcisionSamples: 300}, // nonsense rate
	} {
		if got := len(New(cfg, 48000).Apply(in)); got != len(in) {
			t.Errorf("%+v: %d samples in, %d out; the channel excised without being asked",
				cfg, len(in), got)
		}
	}
}
