package link

import "math"

// lcgNoise is the endpoint noise generator: floor and interference.
//
// Deliberately a hand-rolled linear congruential generator rather than
// math/rand (the turnaround_test.go idiom): no seed semantics to explain,
// and the same stream on every machine and every Go release, which is what
// a failure report needs to be reproducible. Four uniform lanes summed give
// a close-enough bell for a squelch to learn; a receiver that could tell
// this from true Gaussian at -60 dBFS does not exist.
type lcgNoise struct {
	state uint64
}

// noiseNorm scales the four-lane sum (variance 4/3) to unit RMS.
var noiseNorm = math.Sqrt(3) / 2

// lcgMaxDeviate bounds |next()|: four lanes of at most 1.0, normalised.
// Deterministic noise with a hard bound is what lets cable tests assert
// exact sample ranges instead of probabilistic ones.
var lcgMaxDeviate = 4 * noiseNorm

func newLCGNoise(seed uint64) *lcgNoise {
	return &lcgNoise{state: seed}
}

// next returns a zero-mean, unit-RMS deviate.
func (g *lcgNoise) next() float64 {
	var s float64
	for i := 0; i < 2; i++ {
		g.state = g.state*6364136223846793005 + 1442695040888963407
		s += float64(int16(g.state>>48)) / 32768 //nolint:gosec // deliberate bit reinterpretation
		s += float64(int16(g.state>>32)) / 32768 //nolint:gosec // deliberate bit reinterpretation
	}
	return s * noiseNorm
}

// deriveSeed spreads one cable seed into independent per-end streams
// (splitmix64 finaliser), so the two ends never share a noise stream even
// when the caller sets nothing.
func deriveSeed(seed int64, salt uint64) uint64 {
	z := uint64(seed) + salt*0x9E3779B97F4A7C15 //nolint:gosec // seed bits, not a value
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}
