package channel

import (
	"math"
	"testing"
)

// powerBelow is the share of x's power below each of the given frequencies,
// in rising order, by direct transform of a whole number of seconds (so every
// bin is a whole number of hertz and none leaks into the next).
func powerBelow(t *testing.T, x []float64, hz ...int) []float64 {
	t.Helper()
	if len(x)%rate != 0 {
		t.Fatalf("%d samples is not a whole number of seconds", len(x))
	}
	secs := len(x) / rate
	var total float64
	for _, v := range x {
		total += v * v
	}
	total /= float64(len(x))
	out := make([]float64, 0, len(hz))
	var below float64
	k := 0
	for _, edge := range hz {
		for ; k < edge*secs; k++ {
			var re, im float64
			w := 2 * math.Pi * float64(k) / float64(len(x))
			for i, v := range x {
				re += v * math.Cos(w*float64(i))
				im += v * math.Sin(w*float64(i))
			}
			p := (re*re + im*im) / (float64(len(x)) * float64(len(x)))
			if k > 0 {
				p *= 2 // the negative-frequency half
			}
			below += p
		}
		out = append(out, below/total)
	}
	return out
}

// RumbleDB is the instrument phy/ofdm's microphone-path finding was taken
// with: which profiles survive a receiver that adds sub-audible noise under
// the signal. Nothing in this package measured what it delivers, and its one
// user passed unchanged with the level halved in decibels (20 where the
// setting said 10). A simulator that is wrong by 5 dB gives a table that
// reads like a waveform result, and this project has spent days on those.
//
// The level is relative to the signal's own power, and the energy sits where
// the measurement that prompted it found it, below the band any profile
// uses, so that a receiver with room to high-pass can remove it.
func TestRumbleHitsTheRequestedLevelBelowTheBand(t *testing.T) {
	// Quiet enough that tone and rumble together stay inside the converter:
	// the level control is the next test's.
	in := tone(rate, 1500, 0.01)
	for _, db := range []float64{-6, 6, 10} {
		out := New(Config{NoNoise: true, RumbleDB: db, Seed: 11}, rate).Apply(in)
		if len(out) != len(in) {
			t.Fatalf("%d samples in, %d out", len(in), len(out))
		}
		added := make([]float64, len(in))
		var sig, add float64
		for i := range in {
			added[i] = float64(out[i]) - float64(in[i])
			sig += float64(in[i]) * float64(in[i])
			add += added[i] * added[i]
		}
		if got := 10 * math.Log10(add/sig); math.Abs(got-db) > 0.5 {
			t.Errorf("RumbleDB %+.0f added %+.2f dB of the signal's power", db, got)
		}
		if db != 10 {
			continue // the level scales what is added and does not shape it
		}
		// 375 Hz is the lowest carrier of the widest profiles.
		below := powerBelow(t, added, 150, 375)
		if below[0] < 0.95 {
			t.Errorf("%.1f%% of what was added is below 150 Hz; want it sub-audible", 100*below[0])
		}
		if below[1] < 0.99 {
			t.Errorf("%.2f%% of what was added is at 375 Hz or above, on the carriers", 100*(1-below[1]))
		}
	}

	// Zero is no rumble, not rumble at the signal's own level.
	if out := New(Config{NoNoise: true, Seed: 11}, rate).Apply(in); rms(out) != rms(in) {
		t.Error("a channel with RumbleDB 0 changed the signal")
	}
}

// The rumble takes headroom. Where signal and rumble together would pass
// full scale the receiver's level control brings the sum back inside, and
// the wanted signal shrinks by as much: that, not a hard clip, is what makes
// the impairment survivable by a receiver that can filter. A sum left to
// clip is destroyed nonlinearly and no filter recovers it.
func TestRumbleIsFittedInsideTheConverterNotClipped(t *testing.T) {
	in := tone(2*rate, 1500, 0.5)
	out := New(Config{NoNoise: true, RumbleDB: 20, Seed: 11}, rate).Apply(in)
	const limit = 0.82 * 32767
	peak := 0.0
	for _, v := range out {
		peak = math.Max(peak, math.Abs(float64(v)))
	}
	if peak > limit+1 {
		t.Fatalf("the sum peaks at %.0f, %.2f of full scale; the level control stops it at 0.82", peak, peak/32767)
	}
	if peak < limit-1 {
		t.Fatalf("the sum peaks at %.0f; 20 dB of rumble over half scale must have reached the level control at %.0f", peak, limit)
	}
	// Scaled, not clipped: the tone is still one line, 20 dB under the
	// rumble as it was asked to be, and smaller than it went in.
	toneIn, toneOut := binPower(in, 1500), binPower(out, 1500)
	if toneOut >= toneIn {
		t.Errorf("the wanted tone came out no smaller (%.0f then %.0f); the rumble took no headroom", toneIn, toneOut)
	}
	var total float64
	for _, v := range out {
		total += float64(v) * float64(v)
	}
	total /= float64(len(out))
	// binPower of a sine of power P is P/2.
	if got := 10 * math.Log10((total-2*toneOut)/(2*toneOut)); math.Abs(got-20) > 0.5 {
		t.Errorf("after the level control the rumble is %+.1f dB over the tone; want the 20 it was added at", got)
	}
}
