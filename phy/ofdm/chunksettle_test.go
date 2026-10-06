package ofdm

import (
	"bytes"
	"math"
	"math/rand"
	"slices"
	"testing"
)

// A burst may be judged ended only by the audio, never by where the buffer
// happens to end: §20.9.1 item 5 asks for the same decodes however the audio
// is sliced.
//
// The gate bridges a quiet run of up to closeGap blocks inside a burst, but a
// run that reached the end of the buffer used to be left open, so whenever the
// newest one to four blocks dipped under the threshold the region before them
// settled. It was then decoded as a finished burst, failed as a fragment and
// was consumed, sync symbol included. At 100 ms chunks the buffer rarely ends
// in a dip; at 256-sample periods every block of a pending burst is the newest
// one once. Found on the 2026-09-25 f4 capture fed without its silence lead,
// whose floor is learned from the far carrier and whose first frame sits a
// median of about 2 dB over the threshold: that frame came out only at 2400-
// and 4800-sample chunks.
//
// Here three frames, 50 ms apart as the sender spaces them, sit 15 dB over
// white noise: their median block clears the gate by about 3 dB, and somewhere
// in every frame a block's worth of audio dips under it. Noise at one steady
// level gives the floor nothing chunk-dependent to learn, which leaves the
// settle rule as the only thing that can tell the chunkings apart. Measured
// before the fix, at all four seeds: no frame delivered at 256 samples, one or
// two at 1024, all three at 4800 — and at 256 and 1024 the floor climbed 4.7
// to 6.4 dB in the wake of the early settles, where now it stays within a
// decibel at every size.
func TestABurstThatDipsUnderTheGateDecodesTheSameInAnyChunking(t *testing.T) {
	const (
		sigma   = 40.0 // noise, in sample units
		levelDB = 15.0 // signal power over the noise
		frames  = 3
	)
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	seeds := []int64{1, 2, 3, 4}
	for _, seed := range seeds[:sweep(len(seeds))] {
		rng := rand.New(rand.NewSource(seed))
		var air []float64
		quiet := func(n int) { air = append(air, make([]float64, n)...) }
		var want [][]byte
		var spans [][2]int
		quiet(sampleRate)
		for f := 0; f < frames; f++ {
			p := make([]byte, 200)
			rng.Read(p)
			want = append(want, p)
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			var acc float64
			for _, s := range pcm {
				acc += float64(s) * float64(s)
			}
			g := sigma * math.Pow(10, levelDB/20) / math.Sqrt(acc/float64(len(pcm)))
			at := len(air)
			for _, s := range pcm {
				air = append(air, float64(s)*g)
			}
			spans = append(spans, [2]int{at, len(air)})
			if f < frames-1 {
				quiet(50 * sampleRate / 1000)
			}
		}
		quiet(sampleRate / 2)
		stream := make([]int16, len(air))
		for i, v := range air {
			stream[i] = int16(math.Round(v + rng.NormFloat64()*sigma))
		}

		for _, chunk := range []int{256, 1024, 4800} {
			rx := w.NewRx()
			seen := make([]int, frames)
			for i := 0; i < len(stream); i += chunk {
				for _, f := range rx.Process(stream[i:min(i+chunk, len(stream))]) {
					k := slices.IndexFunc(want, func(p []byte) bool { return bytes.Equal(p, f) })
					if k < 0 {
						t.Fatalf("seed %d, %d-sample chunks: delivered a frame that was never sent", seed, chunk)
					}
					seen[k]++
				}
			}
			if !slices.Equal(seen, slices.Repeat([]int{1}, frames)) {
				t.Errorf("seed %d, %d-sample chunks: delivered %v of each frame, want one of each",
					seed, chunk, seen)
			}
			if chunk != 256 {
				continue
			}
			// The frames must actually dip under the gate the receiver ended up
			// with, or a quieter channel or a louder signal would leave this
			// passing without exercising anything. Where the receiver's blocks
			// fall depends on its buffer trims, so slide the block along the
			// frame in steps of an eighth.
			fl, _ := rx.Floor()
			thr := math.Pow(fl*32768, 2) * burstThreshold
			hp := newHighpass(HighpassCornerFor(AnyRadio))
			x := make([]float64, len(stream))
			for i, s := range stream {
				x[i] = hp.step(float64(s))
			}
			for k, sp := range spans {
				dips := 0
				for b := sp[0] + rampLen; b+256 <= sp[1]-rampLen; b += 32 {
					var acc float64
					for _, v := range x[b : b+256] {
						acc += v * v
					}
					if acc/256 < thr {
						dips++
					}
				}
				if dips == 0 {
					t.Fatalf("seed %d: frame %d never dips under the gate, so this test is not "+
						"exercising the settle it exists for", seed, k+1)
				}
			}
		}
	}
}
