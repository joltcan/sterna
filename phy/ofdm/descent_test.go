package ofdm

import (
	"math"
	"math/rand"
	"testing"
)

// What one look reads is bounded, whatever audio it is handed: the region it
// is offered and descentPasses times that under the region's own level.
//
// The audio is the security review's (2026-12-27, L-1): noise that steps down
// 3.2 dB at a time, eighteen times, six symbols a step, and then holds its
// lowest level, 26 rms, for as long as it is given. Under one step after
// another lies a stretch that is nearly all of it, and before there was a
// bound each was read in full: the one look at the end of the burst read it
// 10.9 times over with the 10 s tail used here, and with one of 70 s took
// 8.4 s of an Apple M4 Pro. The count is asserted and not the time, which is
// the machine's.
func TestAStaircaseOfLevelsIsNotReadForEveryStep(t *testing.T) {
	const steps, tail = 19, 10
	rng := rand.New(rand.NewSource(4))
	noise := func(n int, rms float64) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(max(-32768, min(32767, rng.NormFloat64()*rms)))
		}
		return out
	}
	level := func(k int) float64 { return 20000 * math.Pow(10, -3.2*float64(k)/20) }
	air := noise(2*sampleRate, 3)
	quiet := len(air)
	for k := 0; k < steps-1; k++ {
		air = append(air, noise(6*symLen, level(k))...)
	}
	air = append(air, noise(tail*sampleRate, level(steps-1))...)
	burst := len(air) - quiet
	air = append(air, noise(2*sampleRate, 3)...)

	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	most := 0
	for i := 0; i < len(air); i += 4800 {
		if got := rx.Process(air[i:min(len(air), i+4800)]); len(got) != 0 {
			t.Fatalf("noise was delivered as %d frames", len(got))
		}
		most = max(most, rx.read)
	}
	t.Logf("the longest look read %.1f times the burst", float64(most)/float64(burst))
	if most < 2*burst {
		t.Errorf("the longest look read %d samples of a burst of %d; the scene does not send it under a level and shows nothing", most, burst)
	}
	// The region has a margin of six symbols at the most about the burst. The
	// three is written out and not taken from descentPasses: it is what SPEC
	// 20.9.2 and SECURITY.md state, and a limit that moved with the constant
	// would pass whatever the constant said.
	if limit := 3 * (burst + 8*symLen); most > limit {
		t.Errorf("the longest look read %d samples, want %d at the most", most, limit)
	}
}
