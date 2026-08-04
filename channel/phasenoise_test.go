package channel

import (
	"math"
	"testing"
)

// Measure the phase deviation actually delivered, in degrees RMS.
//
// The rule this test exists for: a passband-tilt knob in this same file once
// delivered 0.2 dB when asked for 12, and the mode screen it fed reported every
// mode surviving. An impairment that looks applied and is not produces results
// that look like evidence. So recover the phase from the output and compare it
// with the input's, rather than trusting the arithmetic in applyPhaseNoise.
func TestPhaseNoiseDeliversTheRequestedDeviation(t *testing.T) {
	const rate = 48000
	const hz = 1500.0
	const n = rate * 2

	measure := func(deg float64) float64 {
		ch := New(Config{PhaseNoiseDegRMS: deg, PhaseNoiseCornerHz: 20,
			NoNoise: true, Seed: 1}, rate)
		in := make([]int16, n)
		for i := range in {
			in[i] = int16(8000 * math.Sin(2*math.Pi*hz*float64(i)/rate))
		}
		out := ch.Apply(in)
		// Recover instantaneous phase by mixing to baseband and low-passing.
		var sre, sim float64
		var acc []float64
		const win = 480 // 10 ms, well above the 20 Hz corner
		for i := 0; i < n; i++ {
			th := 2 * math.Pi * hz * float64(i) / rate
			sre += float64(out[i]) * math.Cos(th)
			sim += float64(out[i]) * -math.Sin(th)
			if (i+1)%win == 0 {
				acc = append(acc, math.Atan2(sim, sre))
				sre, sim = 0, 0
			}
		}
		// Drop the Hilbert filter's settling transient, then take the RMS
		// deviation about the mean.
		acc = acc[10:]
		var mean float64
		for _, v := range acc {
			mean += v
		}
		mean /= float64(len(acc))
		var ss float64
		for _, v := range acc {
			d := v - mean
			for d > math.Pi {
				d -= 2 * math.Pi
			}
			for d < -math.Pi {
				d += 2 * math.Pi
			}
			ss += d * d
		}
		return math.Sqrt(ss/float64(len(acc))) * 180 / math.Pi
	}

	zero := measure(0)
	if zero > 0.5 {
		t.Errorf("zero phase noise measured %.2f deg; the path is not clean", zero)
	}
	prev := zero
	for _, want := range []float64{2, 5, 10, 20} {
		got := measure(want)
		t.Logf("requested %5.1f deg RMS -> delivered %5.1f deg", want, got)
		// Substantial, and monotonic. Not exact: the measurement window
		// averages over part of the jitter's own bandwidth, so it reads a
		// little low by construction.
		if got < want/3 {
			t.Errorf("requested %.1f deg RMS, delivered only %.1f", want, got)
		}
		if got <= prev {
			t.Errorf("requested %.1f deg but delivered %.1f, no more than the %.1f before it",
				want, got, prev)
		}
		prev = got
	}
}

// Zero must be a bit-exact wire, or every earlier result changes meaning.
func TestPhaseNoiseZeroIsTransparent(t *testing.T) {
	ch := New(Config{NoNoise: true}, 48000)
	in := make([]int16, 4800)
	for i := range in {
		in[i] = int16(6000 * math.Sin(2*math.Pi*1000*float64(i)/48000))
	}
	out := ch.Apply(in)
	for i := range in {
		if in[i] != out[i] {
			t.Fatalf("zero phase noise changed sample %d: %d -> %d", i, in[i], out[i])
		}
	}
}
