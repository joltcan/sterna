package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The floor tracker's rates were per call, and how often it is called
// depends on how the audio is chunked: while a burst is pending, once per
// chunk. Its deaf limit, fifty calls, was five seconds at the 100 ms chunks
// the capture backends deliver, 1.07 s at a 1024-sample ALSA period and
// 0.27 s at a 256-sample one, and the receiver's decodes changed with it —
// which SPEC §20.9.1 item 5 forbids. See floorStep.

// One stream, fed three ways, must deliver the same frames.
//
// Four full-size anyradio frames at the QAM16-3/4 ceiling with no gap
// between them — the bottom of the 0 to 250 ms that SPEC §20.8.8 says a
// receiver must take; the sender itself leaves 50 ms — through the
// narrow-FM simulator: they are one burst from end to end, so once the
// first is decoded out of it nothing left in the buffer is below threshold.
// Measured before the change on streams built the same way: at 4800-sample
// chunks all four delivered; at 1024 the first two, at 256 the first alone,
// in each of four seeds. One of the cases steps a frame down a rung, and
// one destroys the second frame's header symbol: that frame is
// lost however it is fed, and the two after it must not be lost with it —
// before the change they were, at 256 and at 1024. The hold a decoded frame
// puts on the deaf count (see floorDeafAfter) covers this stream as well:
// on that alone it passes, and the deaf-limit test below, with no frame in
// it, is the one that fails — measured, +26.9 dB at 256 and +25.9 at 1024.
func TestTheSameBatchDecodesTheSameInAnyChunking(t *testing.T) {
	type batch struct {
		name    string
		rungs   []string
		killHdr int // frame whose header symbol is replaced by noise, or -1
		seed    int64
	}
	cases := []batch{
		{"four at the ceiling", []string{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-3/4"}, -1, 31},
		{"the second's header lost", []string{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-3/4"}, 1, 32},
		{"one a rung down", []string{"QAM16-3/4", "QAM16-1/2", "QAM16-3/4", "QAM16-3/4"}, -1, 33},
	}
	for _, c := range cases[:sweep(len(cases))] {
		rng := rand.New(rand.NewSource(c.seed))
		var stream []int16
		var sent, want [][]byte
		var rx func() *Rx
		for i, rung := range c.rungs {
			w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			for w.TxMode() != rung {
				if !w.StepDown() {
					t.Fatalf("%s is not below QAM16-3/4", rung)
				}
			}
			if rx == nil {
				rx = w.NewRx
			}
			p := make([]byte, w.MaxPayload())
			rng.Read(p)
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			sent = append(sent, p)
			if i == c.killHdr {
				var acc float64
				for _, s := range pcm {
					acc += float64(s) * float64(s)
				}
				sd := math.Sqrt(acc / float64(len(pcm)))
				for j := rampLen + 3*symLen; j < rampLen+4*symLen; j++ {
					pcm[j] = int16(rng.NormFloat64() * sd)
				}
			} else {
				want = append(want, p)
			}
			stream = append(stream, pcm...)
		}
		full := append(append(make([]int16, 96000), stream...), make([]int16, 96000)...)
		cfg := channel.NarrowFM
		cfg.SNRdB = 20
		full = channel.New(cfg, 48000).Apply(full)

		var got [3][][]byte
		for k, chunk := range []int{256, 1024, 4800} {
			got[k] = feed(rx(), full, chunk)
		}
		same := func(a, b [][]byte) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if !bytes.Equal(a[i], b[i]) {
					return false
				}
			}
			return true
		}
		if !same(got[0], want) || !same(got[1], want) || !same(got[2], want) {
			t.Errorf("%s: delivered %s at 256-sample chunks, %s at 1024, %s at 4800; want %s at all three. "+
				"A decode that depends on the chunking is a floor tracker counting calls again",
				c.name, deliveredOf(got[0], sent), deliveredOf(got[1], sent), deliveredOf(got[2], sent), deliveredOf(want, sent))
		}
	}
}

// deliveredOf names the frames of sent that got holds, by their place in it
// and in order, for a failure message; "?" is a frame that was not sent.
func deliveredOf(got, sent [][]byte) string {
	s := "frames ["
	k := 0
	for _, g := range got {
		for k < len(sent) && !bytes.Equal(g, sent[k]) {
			k++
		}
		if k == len(sent) {
			s += " ?"
			continue
		}
		s += fmt.Sprintf(" %d", k+1)
		k++
	}
	return s + " ]"
}

// The deaf limit itself, without a frame in sight: a receive volume turned up
// while we were keyed, so the audio after Reset is louder than the floor by
// far more than the threshold and nothing in any buffer is below it. The
// floor must hold for five seconds of that audio, which no legitimate
// transmission's leading edge outlasts, and then follow it — five seconds
// of audio, not fifty calls. Measured before the change: at 4800-sample
// chunks the floor held to 5.0 s; at 1024 it had risen by 1.5 s, at 256 by
// 0.5 s.
func TestTheFloorWaitsFiveSecondsOfAudioInAnyChunking(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []int{256, 1024, 4800} {
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate, -70), chunk)
		quiet, _ := rx.Floor()
		rx.Reset()
		loud := levelAt(rng, 6*sampleRate, -40)
		held := math.Inf(-1)
		var followed float64
		for i := 0; i < len(loud); i += chunk {
			e := min(i+chunk, len(loud))
			rx.Process(loud[i:e])
			f, _ := rx.Floor()
			followed = 20 * math.Log10(f/quiet)
			if e <= 48*sampleRate/10 {
				held = max(held, followed)
			}
		}
		if held > 0.5 {
			t.Errorf("%d-sample chunks: the floor rose %.1f dB within 4.8 s of all-loud audio; "+
				"a transmission that long cannot yet be ruled out", chunk, held)
		}
		if followed < 10 {
			t.Errorf("%d-sample chunks: the floor rose only %.1f dB by 6.0 s of audio 30 dB over it; "+
				"past five seconds it must follow the channel", chunk, followed)
		}
	}
}
