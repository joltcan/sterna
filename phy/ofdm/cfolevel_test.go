package ofdm

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Something short and loud beside a frame that is off frequency.
//
// syncCandidates has judged a lag against the level its audio holds for a
// preamble since the receive step of 2026-09-25, so that a click cannot veto
// the frame behind it. precorrectCFO, which runs first and takes the bulk of
// a carrier offset out, went on judging against the loudest single window,
// so the same click still took the frame's lags out of its search: no offset
// was removed, and a frame 20 Hz off was lost to the correlators behind it.
// On frequency, or 10 Hz off, the same scenes lost nothing. The first of the
// hiss coming back after a keyup is the same thing at the other end of the
// frame: the last case, 400 ms periods with the hiss back 280 ms after the
// frames. The counts are in precorrectCFO.
func TestSomethingShortAndLoudBesideAFrameOffFrequency(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six alignments on one goroutine; the plain suite runs it")
	}
	w, want, clean := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const frame, carrier, mute = -52.0, -61.0, -92.0
	var frames [][]int16
	for _, f := range clean {
		pad := append(append(make([]int16, ms(50)), f...), make([]int16, ms(50))...)
		frames = append(frames, channel.New(channel.Config{NoNoise: true, FreqOffsetHz: 20}, sampleRate).Apply(pad))
	}
	for _, c := range []struct {
		clickMs, chunk int
		hissAfter      bool // no click: 3 s of hiss 230 ms after the last frame instead
	}{{10, 256, false}, {10, 0, false}, {40, 256, false}, {40, 4800, false}, {40, 0, false}, {0, 19200, true}} {
		delivered, out, sent := 0, 0, 0
		for a := 0; a < 6; a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800)
			air := levelAt(rng, ms(c.clickMs), frame+25)
			lead := 70
			if c.hissAfter {
				lead = 430
			}
			air = append(air, levelAt(rng, ms(lead), carrier)...)
			for i, f := range frames {
				if i > 0 {
					air = append(air, levelAt(rng, ms(50), carrier)...)
				}
				air = append(air, onCarrier(rng, f, frame, carrier)...)
			}
			air = append(air, levelAt(rng, ms(230), carrier)...)
			if c.hissAfter {
				air = append(air, levelAt(rng, 3*sampleRate, frame+22)...)
			} else {
				air = append(air, levelAt(rng, ms(900), mute)...)
			}
			chunk := c.chunk
			if chunk == 0 {
				chunk = len(air)
			}
			got := feed(rx, air, chunk)
			if !c.hissAfter {
				got = append(got, feed(rx, levelAt(rng, sampleRate, mute), 4800)...)
			}
			delivered += inOrder(got, want)
			out += len(got)
			sent += len(want)
		}
		what := fmt.Sprintf("a %d ms click 25 dB over the frames, 70 ms ahead of a keyup 20 Hz off, in %d-sample chunks (0 is one call)",
			c.clickMs, c.chunk)
		if c.hissAfter {
			what = fmt.Sprintf("hiss 22 dB over the frames, back 280 ms after a keyup 20 Hz off, in %d-sample chunks", c.chunk)
		}
		t.Logf("%s: %d of %d frames", what, delivered, sent)
		if delivered != sent || out != sent {
			t.Errorf("%s: %d of %d frames in order, %d delivered", what, delivered, sent, out)
		}
	}
}
