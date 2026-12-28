package ofdm

import (
	"math/rand"
	"testing"
)

// The starts one acquisition offers are a symbol or more apart.
//
// decodeSpan skips a start within a symbol of one whose header this look has
// already judged, so that a frame between the two level lines is tried and
// counted once (see lookTried). The list is emptied for each region, so the
// skip can only fire inside a stretch under a region's level if a single
// acquisition never offers two starts that close together, and "a look that
// decodes at its region's own level goes exactly as before" rests on that.
// It holds by construction: acquireStarts sorts the matched filter's hits
// and merges every run of them less than a symbol apart into one start. A
// review on 2026-12-28 read the half-symbol separation of syncCandidates as
// the separation of the starts; an instrumented build counted the skip
// firing 0 times at a region's level and 28 times in stretches over this
// package's tests and every recording under debug/. This pins the property
// the count follows from, on audio that offers as many starts as there are
// slots.
func TestStartsOneAcquisitionOffersAreASymbolApart(t *testing.T) {
	w, _, frames := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	offered := 0
	for seed := int64(1); seed <= 40; seed++ {
		rng := rand.New(rand.NewSource(seed))
		// Two frames closer together than any sender leaves them, a third
		// cut short, and noise at their own level before, between and
		// after, where the metric finds peaks of its own.
		air := levelAt(rng, ms(40+rng.Intn(60)), -30)
		air = append(air, onCarrier(rng, frames[0], -30, -40)...)
		air = append(air, levelAt(rng, ms(rng.Intn(30)), -30)...)
		air = append(air, onCarrier(rng, frames[1], -30, -40)...)
		air = append(air, onCarrier(rng, frames[0][:len(frames[0])/3], -30, -40)...)
		air = append(air, levelAt(rng, ms(40+rng.Intn(60)), -30)...)
		region := make([]float64, len(air))
		for i, v := range air {
			region[i] = float64(v)
		}
		starts := w.NewRx().acquireStarts(region)
		offered += len(starts)
		for i := 1; i < len(starts); i++ {
			if d := starts[i] - starts[i-1]; d < symLen {
				t.Errorf("seed %d: starts %v, two of them %d samples apart, under the %d of a symbol", seed, starts, d, symLen)
			}
		}
	}
	if offered < 80 {
		t.Fatalf("%d starts offered over forty regions: too few to have tested their spacing", offered)
	}
	t.Logf("%d starts over forty regions, none within a symbol of another", offered)
}
