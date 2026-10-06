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

// The test above sends frames of at most 200 bytes on a waveform built at
// each mode, 0.57 to 0.92 s each, and that size hid a limit: no batch of
// them runs five seconds past its first frame. The rate ladder does not keep
// frames that short. A waveform's block count is fixed when it is built, so
// a step down keeps every frame's size in bytes and stretches its airtime —
// anyradio's full 448-byte frame built at QAM16-3/4 lasts 2.9 s at QPSK-1/2
// and 5.8 s at BPSK-1/2. Four of those with less than ten milliseconds
// between them lost the later frames: once the first frame had been decoded
// out of the burst, the floor tracker read the rest of it as a channel that
// had got louder and lifted the gate threshold into the signal (see
// floorDeafAfter). Measured before the fix over twelve trials, the last
// three frames at QPSK-1/2 came out 12, 0 and 0 of 12 at 0 ms, 12, 3 and 0
// at 1 ms and 12, 12 and 11 at 3 ms; at BPSK-1/2, 4, 0 and 0 at 0 ms. Every
// frame decoded from 10 ms up, at every rung.
func TestFullSizeFramesStepDownBackToBack(t *testing.T) {
	type batch struct {
		mode  string
		gapMs int
		chunk int
	}
	// The gaps that lost frames first, so the -race build's two cases are
	// the ones that matter; the bottom rung's frames are the longest a
	// QAM16-3/4 waveform sends. The last case is fed in 256-sample periods:
	// the limit counted calls, not audio, and there it took the second frame
	// as well.
	cases := []batch{
		{"QPSK-1/2", 0, 4800}, {"BPSK-1/2", 0, 4800},
		{"QPSK-1/2", 3, 4800}, {"BPSK-1/2", 3, 4800},
		{"QPSK-1/2", 50, 4800}, {"BPSK-1/2", 50, 4800},
		{"QPSK-1/2", 250, 4800}, {"BPSK-1/2", 250, 4800},
		{"QPSK-1/2", 0, 256},
	}
	for _, c := range cases[:sweep(len(cases))] {
		rng := rand.New(rand.NewSource(int64(c.gapMs) + 23))
		var stream []int16
		want := make([][]byte, 4)
		var rx *Rx
		for i := range want {
			w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			for w.TxMode() != c.mode {
				if !w.StepDown() {
					t.Fatalf("%s is not below QAM16-3/4", c.mode)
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
			gap := make([]int16, 48*c.gapMs)
			for j := range gap { // quieted-carrier residual, as on a real key-up
				gap[j] = int16(rng.NormFloat64() * 82)
			}
			stream = append(stream, gap...)
		}
		full := append(append(make([]int16, 96000), stream...), make([]int16, 96000)...)
		cfg := channel.NarrowFM
		cfg.SNRdB = 20
		full = channel.New(cfg, 48000).Apply(full)

		got := feed(rx, full, c.chunk)
		ok := 0
		for i, p := range got {
			if i < len(want) && bytes.Equal(p, want[i]) {
				ok++
			}
		}
		t.Logf("%-8s x4 of %d B, gap=%3dms, chunk %4d  decoded %d/4 (in order: %d)",
			c.mode, len(want[0]), c.gapMs, c.chunk, len(got), ok)
		if ok != len(want) {
			t.Errorf("%s at a %d ms gap in %d-sample chunks: %d of %d full-size frames decoded in order. "+
				"A batch must decode whatever its frames' length; if the later "+
				"frames are the ones lost, the floor tracker is reading a long "+
				"transmission as a louder channel again",
				c.mode, c.gapMs, c.chunk, ok, len(want))
		}
	}
}
