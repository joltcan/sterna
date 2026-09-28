package ofdm

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// How much silence must separate frames inside one key-up?
//
// The answer used to be 200 ms and the reason was the receiver: it padded
// each burst it located by four symbols, about 87 ms, before resuming its
// search, so a following frame that began inside that padding was stepped
// over and lost. Measured then: at 100 ms, QAM64-1/2 decoded one frame of
// four while the lower modes decoded all four, because the overrun landed
// differently depending on frame length.
//
// The fused-batch fix removed that mechanism — the scan now resumes at the
// decoded frame's own end rather than past a padded region — so the
// constraint should be gone. This measures it rather than assuming: four
// frames per key-up, gaps from 250 ms down to none at all, through a
// narrow-FM channel at 20 dB, at three modes spanning the ladder.
func TestFramesInOneKeyUpNeedAlmostNoGap(t *testing.T) {
	gaps := []int{250, 200, 150, 100, 50, 22, 0}
	for _, mode := range []string{"QPSK-1/2", "QAM16-3/4", "QAM64-1/2"} {
		for _, gapMs := range gaps[:sweep(len(gaps))] {
			w, err := NewWaveformProfile(mode, AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			rng := rand.New(rand.NewSource(5))
			var stream []int16
			want := make([][]byte, 4)
			for i := range want {
				want[i] = bytes.Repeat([]byte{byte(0x30 + i)}, min(200, w.MaxPayload()))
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
			// One stream through one channel: leading floor, the frames and
			// their gaps, then trailing floor. Feeding the receiver a clean
			// floor and an impaired burst separately is a harness artefact —
			// it learns a floor the signal never shares, and reads the whole
			// capture as one endless burst.
			lead := make([]int16, 96000)
			tail := make([]int16, 96000)
			full := append(append(append([]int16{}, lead...), stream...), tail...)
			cfg := channel.NarrowFM
			cfg.SNRdB = 20
			full = channel.New(cfg, 48000).Apply(full)

			rx := w.NewRx()
			var got [][]byte
			for lo := 0; lo < len(full); lo += 4800 {
				got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
			}
			ok := 0
			for i, p := range got {
				if i < 4 && bytes.Equal(p, want[i]) {
					ok++
				}
			}
			t.Logf("%-10s gap=%3dms  decoded %d/4  (in order: %d)", mode, gapMs, len(got), ok)
			if ok != 4 {
				t.Errorf("%s at a %d ms gap: %d of 4 frames decoded in order. "+
					"Frames in one key-up no longer need separating — if this "+
					"fails, the receiver has gone back to consuming a whole "+
					"region per decode and the transmit gap is load-bearing again",
					mode, gapMs, ok)
			}
		}
	}
}
