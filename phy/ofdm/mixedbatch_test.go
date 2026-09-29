package ofdm

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The bursts of one keyed transmission need not share a mode.
//
// The link layer sends a group's polled frame one rung below the rest of the
// group, so a batch arrives mixed. Nothing at the receiver has to know: each
// burst's header names its own mode and length, the receiver computes that
// burst's symbol count from them (SPEC §20.8.8) and resumes its search at that
// burst's own end. This measures it rather than assuming it — mixed orders at
// three gaps, through narrow FM at 20 dB, at full-size anyradio frames, the
// size the measured transfers used.
func TestABatchMayMixModes(t *testing.T) {
	orders := [][]string{
		{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-1/2"}, // the lowered poll
		{"QAM16-1/2", "QAM16-1/2", "QAM16-3/4", "QAM16-1/2"}, // repeats lowered, a new frame not
		{"QAM16-1/2", "QAM16-3/4", "QPSK-3/4", "QAM16-3/4"},  // two rungs down, mid-batch
	}
	gaps := []int{250, 50, 0}
	for _, order := range orders {
		for _, gapMs := range gaps[:sweep(len(gaps))] {
			rng := rand.New(rand.NewSource(int64(gapMs) + 17))
			var stream []int16
			want := make([][]byte, len(order))
			var rx *Rx
			for i, mode := range order {
				w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
				if err != nil {
					t.Fatal(err)
				}
				for w.TxMode() != mode {
					if !w.StepDown() {
						t.Fatalf("%s is not below QAM16-3/4", mode)
					}
				}
				if rx == nil {
					rx = w.NewRx()
				}
				want[i] = make([]byte, w.MaxPayload())
				rng.Read(want[i])
				pcm, err := w.Modulate(want[i])
				if err != nil {
					t.Fatal(err)
				}
				stream = append(stream, pcm...)
				gap := make([]int16, 48*gapMs)
				for j := range gap { // quieted-carrier residual, as on a real key-up
					gap[j] = int16(rng.NormFloat64() * 82)
				}
				stream = append(stream, gap...)
			}
			full := append(append(make([]int16, 96000), stream...), make([]int16, 96000)...)
			cfg := channel.NarrowFM
			cfg.SNRdB = 20
			full = channel.New(cfg, 48000).Apply(full)

			var got [][]byte
			for lo := 0; lo < len(full); lo += 4800 {
				got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
			}
			ok := 0
			for i, p := range got {
				if i < len(want) && bytes.Equal(p, want[i]) {
					ok++
				}
			}
			t.Logf("%v gap=%3dms  decoded %d/4 (in order: %d)", order, gapMs, len(got), ok)
			if ok != len(order) {
				t.Errorf("%v at a %d ms gap: %d of %d frames decoded in order. A batch mixing "+
					"rungs must decode exactly as one that does not; if this fails the "+
					"receiver has started assuming one mode per key-up",
					order, gapMs, ok, len(order))
			}
		}
	}
}

// The squelch-closed form of the same batch: the quieted carrier between
// frames sits above the gate threshold, so the whole transmission is one
// burst region, and every frame of it — at its own mode — must still come out.
func TestAFusedBatchMayMixModes(t *testing.T) {
	order := []string{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-1/2"}
	rng := rand.New(rand.NewSource(11))
	residual := func(n int) []int16 {
		g := make([]int16, n)
		for i := range g {
			g[i] = int16(rng.NormFloat64() * 82) // ~ -52 dBFS
		}
		return g
	}
	var stream []int16
	want := make([][]byte, len(order))
	var rx *Rx
	stream = append(stream, residual(28800)...)
	for i, mode := range order {
		w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
		if err != nil {
			t.Fatal(err)
		}
		for w.TxMode() != mode {
			w.StepDown()
		}
		if rx == nil {
			rx = w.NewRx()
		}
		want[i] = bytes.Repeat([]byte{byte(0x60 + i)}, w.MaxPayload())
		pcm, err := w.Modulate(want[i])
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, pcm...)
		stream = append(stream, residual(2400)...) // the shipped 50 ms gap
	}

	chunk := make([]int16, 4800)
	for i := 0; i < 300; i++ { // thirty seconds of squelch-closed silence
		for j := range chunk {
			chunk[j] = int16(rng.Intn(8) - 4)
		}
		rx.Process(chunk)
	}
	var got [][]byte
	for lo := 0; lo < len(stream); lo += 4800 {
		got = append(got, rx.Process(stream[lo:min(lo+4800, len(stream))])...)
	}
	for i := 0; i < 10; i++ {
		for j := range chunk {
			chunk[j] = int16(rng.Intn(8) - 4)
		}
		got = append(got, rx.Process(chunk)...)
	}
	if len(got) != len(order) {
		t.Fatalf("a fused mixed batch of %d decoded %d frames", len(order), len(got))
	}
	for i, p := range got {
		if !bytes.Equal(p, want[i]) {
			t.Fatalf("frame %d (%s) decoded wrong or out of order", i+1, order[i])
		}
	}
}
