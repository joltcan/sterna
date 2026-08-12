package ofdm

import (
	"bytes"
	"math/rand"
	"testing"
)

// A batched key-up on a squelch-closed receiver: the floor is silence, and
// the radio's quieted-carrier residual fills the 250 ms inter-frame gaps at
// about -52 dBFS — above a threshold anchored 13 dB over silence, so the
// whole batch fuses into one burst region. The receiver must decode all of
// it anyway. It did not: the acquisition found every frame's sync symbol,
// arbitrated to the single best, decoded one frame, and consumed the
// region — measured live in both directions the day the bench radios'
// squelches were first closed (three of every four batched frames lost,
// sessions crawling on retransmissions), and reproduced offline from a
// bench recording. Open-squelch hiss had been hiding it by raising the
// floor and splitting the region.
func TestFusedBatchDecodesEveryFrame(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(11))
	residual := func(n int) []int16 { // the quieted carrier between frames
		g := make([]int16, n)
		for i := range g {
			g[i] = int16(rng.NormFloat64() * 82) // ~ -52 dBFS
		}
		return g
	}

	var stream []int16
	want := make([][]byte, 4)
	stream = append(stream, residual(28800)...) // 600 ms txdelay carrier
	for i := range want {
		want[i] = bytes.Repeat([]byte{byte(0x60 + i)}, 64)
		pcm, err := w.Modulate(want[i])
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, pcm...)
		stream = append(stream, residual(12000)...) // 250 ms gap
	}

	rx := w.NewRx()
	chunk := make([]int16, 4800)
	for i := 0; i < 300; i++ { // thirty seconds of squelch-closed silence
		for j := range chunk {
			chunk[j] = int16(rng.Intn(8) - 4)
		}
		rx.Process(chunk)
	}
	var got [][]byte
	for lo := 0; lo < len(stream); lo += 4800 {
		hi := min(lo+4800, len(stream))
		got = append(got, rx.Process(stream[lo:hi])...)
	}
	for i := 0; i < 10; i++ { // back to silence
		for j := range chunk {
			chunk[j] = int16(rng.Intn(8) - 4)
		}
		got = append(got, rx.Process(chunk)...)
	}

	if len(got) != 4 {
		t.Fatalf("fused batch of four decoded %d frames", len(got))
	}
	for i, p := range got {
		if !bytes.Equal(p, want[i]) {
			t.Fatalf("frame %d decoded wrong or out of order", i+1)
		}
	}
}
