package channel

import (
	"math"
	"testing"
)

// The whole point of the knob, and the one property that separates it from
// every other filter in this package: it delays without attenuating.
//
// A minimum-phase filter cannot do this — its delay and its roll-off are two
// views of one thing — and that is why the simulator could reproduce the MER
// shape of a real dispersive path while getting the LEVEL wrong in the only
// way that mattered. The modem's own diagnosis distinguishes quiet-and-broken
// (ROLLOFF) from loud-and-broken (GROUPDELAY) and prescribes different
// remedies, so a channel that delivers the first while claiming the second
// tests a receiver on a fault it will never meet.
func TestDispersionDoesNotAttenuate(t *testing.T) {
	const rate = 48000
	for _, hz := range []float64{200, 500, 1031, 1500, 2672, 4000} {
		// Long enough that the cascade's own start-up transient is a
		// vanishing fraction, and measured over the tail only.
		n := rate
		in := make([]float64, n)
		for i := range in {
			in[i] = 10000 * math.Sin(2*math.Pi*hz*float64(i)/rate)
		}
		c := New(Config{NoNoise: true, DispersionSamples: 40, DispersionHz: 1031}, rate)
		work := append([]float64(nil), in...)
		c.applyDispersion(work)

		// RMS over the second half, after any transient.
		rms := func(x []float64) float64 {
			var acc float64
			for _, v := range x[len(x)/2:] {
				acc += v * v
			}
			return math.Sqrt(acc / float64(len(x)-len(x)/2))
		}
		gotDB := 20 * math.Log10(rms(work)/rms(in))
		if math.Abs(gotDB) > 0.1 {
			t.Errorf("%.0f Hz came out %+.2f dB through an all-pass cascade; it is supposed to "+
				"be an all-pass, and a level change here means it is modelling roll-off", hz, gotDB)
		}
	}
}

// What the knob actually delivers, measured and recorded rather than trusted.
//
// PassbandTiltDB's comment is the reason this test exists: the first attempt at
// that knob delivered 0.2 dB when asked for 12, and nothing said so.
func TestDispersionDeliversTheDelayItClaims(t *testing.T) {
	const rate = 48000
	for _, want := range []float64{10, 20, 30, 60} {
		c := New(Config{NoNoise: true, DispersionSamples: want, DispersionHz: 1031}, rate)
		got := c.GroupDelaySamples(1031)
		// A cascade is built from a whole number of identical sections, so the
		// delivered figure lands on the next multiple of one section's worth —
		// never below what was asked for.
		if got < want {
			t.Errorf("asked for %.0f samples at 1031 Hz and got %.1f; the cascade must never "+
				"deliver less than requested", want, got)
		}
		if got > want+8 {
			t.Errorf("asked for %.0f samples at 1031 Hz and got %.1f; one section is worth "+
				"about 7.4 samples there, so more than that of overshoot means the "+
				"section count is wrong", want, got)
		}
		// Monotonically falling towards the top of the band, which is a
		// coupling network's shape. If this ever inverts, the model has become
		// a resonant bump and can be fitted to any answer you like.
		lo, mid, hi := c.GroupDelaySamples(1031), c.GroupDelaySamples(2000), c.GroupDelaySamples(3000)
		if !(lo > mid && mid > hi) {
			t.Errorf("delay at 1031/2000/3000 Hz is %.1f/%.1f/%.1f, which is not monotonic",
				lo, mid, hi)
		}
		t.Logf("asked %.0f -> %.1f samples @1031Hz, %.1f @2000Hz, %.1f @3000Hz", want, lo, mid, hi)
	}
}

// Off unless both knobs are set, so no existing run and no eval baseline moves.
func TestDispersionIsOffUnlessAsked(t *testing.T) {
	const rate = 48000
	in := make([]float64, 4800)
	for i := range in {
		in[i] = 10000 * math.Sin(2*math.Pi*1031*float64(i)/rate)
	}
	for _, cfg := range []Config{
		{NoNoise: true},
		{NoNoise: true, DispersionSamples: 40},
		{NoNoise: true, DispersionHz: 1031},
		{NoNoise: true, DispersionSamples: -1, DispersionHz: 1031},
	} {
		c := New(cfg, rate)
		if n := len(c.disperse); n != 0 {
			t.Errorf("%+v built %d all-pass sections without being asked", cfg, n)
		}
		if got := c.GroupDelaySamples(1031); got != 0 {
			t.Errorf("%+v reports %.1f samples of delay with no dispersion configured", cfg, got)
		}
	}
}
