package link

import (
	"math"
	"testing"
)

// A failure that cannot be reproduced cannot be fixed, so the stream must be
// a pure function of its seed — and different per seed, or the two ends of
// the cable would share a floor.
func TestNoiseIsDeterministicFromItsSeed(t *testing.T) {
	a, b := newLCGNoise(7), newLCGNoise(7)
	for i := 0; i < 4096; i++ {
		if av, bv := a.next(), b.next(); av != bv {
			t.Fatalf("same seed diverges at sample %d: %v vs %v", i, av, bv)
		}
	}
	c, d := newLCGNoise(7), newLCGNoise(8)
	same := true
	for i := 0; i < 4096; i++ {
		if c.next() != d.next() {
			same = false
			break
		}
	}
	if same {
		t.Fatal("seeds 7 and 8 produced the same 4096 samples")
	}
}

// The floor a squelch learns must mean what EndpointSpec.NoiseRMS says:
// zero-mean, unit RMS before scaling — and hard-bounded, which is what lets
// cable tests assert exact sample ranges instead of probabilistic ones.
func TestNoiseIsZeroMeanUnitRMSAndBounded(t *testing.T) {
	g := newLCGNoise(42)
	const n = 1 << 18
	var sum, sumSq float64
	for i := 0; i < n; i++ {
		v := g.next()
		if math.Abs(v) > lcgMaxDeviate {
			t.Fatalf("sample %d is %v, beyond the %v bound", i, v, lcgMaxDeviate)
		}
		sum += v
		sumSq += v * v
	}
	mean := sum / n
	rms := math.Sqrt(sumSq / n)
	if math.Abs(mean) > 0.01 {
		t.Errorf("mean %v, want ~0", mean)
	}
	if math.Abs(rms-1) > 0.01 {
		t.Errorf("RMS %v, want ~1", rms)
	}
}
