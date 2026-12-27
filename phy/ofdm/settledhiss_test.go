package ofdm

import (
	"fmt"
	"math/rand"
	"testing"
)

// A region that begins in open-squelch hiss and holds a keyup.
//
// It happens to a station whose floor sits under its hiss: one that learned
// the floor from a closed squelch or from its radio's receive mute, which is
// where every station is after its first transmission (see departureRatio).
// The hiss is then over the threshold, and so is the carrier that quiets it,
// so hiss, carrier and frames are one region from the moment the squelch
// opened until the mute after the keyup ends it. When the streaming scan,
// the settled pass and the regions starting with a receive step were
// reworked on 2026-09-26, "settled regions that start in hiss" was written
// down as not fixed, with no test and no figure. This is both.
//
// Fed as a capture backend feeds it, 100 ms at a time, the keyup is
// delivered: the streaming scan reads the frames as they arrive, each within
// a chunk of its end, and only the audio since its last look, so the hiss is
// behind it. Twelve of twelve frames over six alignments with 0.1, 1 and 10 s
// of hiss ahead, at birch's levels (hiss -30 dBFS, frames -52 over a carrier
// at -61) and at alder's (hiss and frames both -36, carrier -55).
//
// The settled pass was another matter, and it is reached whenever the keyup
// is whole in the buffer at the first look: here by handing it over in one
// call. acquireStarts admits a lag as a sync candidate only within 6 dB of
// the loudest level the region holds for a whole preamble, so that a click
// cannot veto a region; hiss holds its level for as long as it lasts.
// Measured 2026-12-27 before the receiver looked under a region's own level,
// frames at -52 dBFS, six alignments, frames delivered of twelve by the
// length and level of the hiss at the head of the region:
//
//	none                12
//	40 ms, any level    12   shorter than a preamble
//	80 ms or more, up to 6 dB over the frames     12
//	80 ms or more, 9 dB or more over the frames    0
//
// and at alder's levels, where the frames are as loud as the hiss, 12. A frame
// lost this way moved no counter, and the instrumented receiver showed why:
// in the one look that held the frames their true starts scored 0.80 on the
// Schmidl & Cox metric with their windows at -51 dBFS, the level test stood
// at -36 (hiss at -30) or -49.5 (80 ms of it at -43), every lag of both
// frames was refused, and the hiss itself offered no candidate over 0.10, so
// nothing reached the demodulator and the region was consumed.
//
// A region that decodes nothing at its own level is now looked at under it
// (quieterSpans), and every row above reads 12. The cases are asserted, with
// the number delivered as well as the order.
func TestAKeyupInARegionThatBeganInHiss(t *testing.T) {
	if raceEnabled {
		// 27 s there even at two alignments, on one goroutine, in a package
		// already near go test's default timeout under -race.
		t.Skip("a count over six alignments on one goroutine; the plain suite runs it")
	}
	w, want, frames := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const mute = -92.0
	type scene struct {
		hissMs               int
		hiss, carrier, frame float64
		oneCall              bool // the keyup whole at the first look: the settled pass
	}
	cases := []scene{
		// The streaming scan, at both stations' levels.
		{100, -30, -61, -52, false}, {1000, -30, -61, -52, false},
		{10000, -30, -61, -52, false}, {1000, -36, -55, -36, false},
		// The settled pass: what always decoded, then what the hiss cost.
		{0, -30, -61, -52, true},
		{40, -30, -61, -52, true},
		{1000, -46, -61, -52, true},
		{1000, -36, -55, -36, true},
		{80, -43, -61, -52, true},
		{1000, -43, -61, -52, true},
		{1000, -30, -61, -52, true},
		{10000, -30, -61, -52, true},
	}
	for _, c := range cases {
		delivered, out, sent, attempts := 0, 0, 0, 0
		const alignments = 6
		for a := 0; a < alignments; a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			if got := feed(rx, levelAt(rng, 3*sampleRate+a*480, mute), 4800); len(got) != 0 {
				t.Fatalf("the radio's mute decoded as %d frames", len(got))
			}
			hiss := levelAt(rng, ms(c.hissMs), c.hiss)
			var keyup []int16
			keyup = append(keyup, levelAt(rng, ms(430), c.carrier)...)
			for i, f := range frames {
				if i > 0 {
					keyup = append(keyup, levelAt(rng, ms(50), c.carrier)...)
				}
				keyup = append(keyup, onCarrier(rng, f, c.frame, c.carrier)...)
			}
			keyup = append(keyup, levelAt(rng, ms(230), c.carrier)...)
			keyup = append(keyup, levelAt(rng, ms(900), mute)...)
			var got [][]byte
			if c.oneCall {
				got = feed(rx, hiss, 4800)
				got = append(got, rx.Process(keyup)...)
			} else {
				got = feed(rx, append(hiss, keyup...), 4800)
			}
			got = append(got, feed(rx, levelAt(rng, sampleRate, mute), 4800)...)
			delivered += inOrder(got, want)
			out += len(got)
			sent += len(want)
			attempts += rx.HeaderFails() + rx.Undecoded()
		}
		how := "streamed in 100 ms chunks"
		if c.oneCall {
			how = "whole at the first look"
		}
		what := fmt.Sprintf("%d ms of hiss at %.0f dBFS, then a keyup at %.0f over a carrier at %.0f, %s",
			c.hissMs, c.hiss, c.frame, c.carrier, how)
		t.Logf("%s: %d of %d frames (failed headers and payloads counted: %d)", what, delivered, sent, attempts)
		if delivered != sent || out != sent {
			t.Errorf("%s: %d of %d frames in order, %d delivered", what, delivered, sent, out)
		}
	}
}
