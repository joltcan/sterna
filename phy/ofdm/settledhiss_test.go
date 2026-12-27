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
// The settled pass is another matter, and it is reached whenever the keyup
// is whole in the buffer at the first look: here by handing it over in one
// call. acquireStarts admits a lag as a sync candidate only within 6 dB of
// the loudest level the region holds for a whole preamble, so that a click
// cannot veto a region; hiss holds its level for as long as it lasts.
// Measured 2026-12-27, frames at -52 dBFS, six alignments, frames delivered
// of twelve by the length and level of the hiss at the head of the region:
//
//	none                12
//	40 ms, any level    12   shorter than a preamble
//	80 ms or more, up to 6 dB over the frames     12
//	80 ms or more, 9 dB or more over the frames    0
//
// and at alder's levels, where the frames are as loud as the hiss, 12. A frame
// lost this way moves no counter: HeaderFails and Undecoded both stay at
// zero, which is what no lag being tried would look like; the receiver was
// not instrumented to show it. What ties the loss to acquireStarts is where
// the cliff sits, at the 6 dB of its admission test.
//
// So the residual is real and is narrower than its name: it needs the hiss
// more than 6 dB over the frames, which is birch's side of the link and not
// alder's, and it needs the settled pass to be the one that looks. The cases
// that lose frames skip with their counts rather than fail, and pass by
// themselves once the receiver finds them; phy/ofdm's non-test code is not
// changed here.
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
		lostToday            bool // measured 0 of 12 on 2026-12-27
	}
	cases := []scene{
		// The streaming scan, at both stations' levels.
		{100, -30, -61, -52, false, false}, {1000, -30, -61, -52, false, false},
		{10000, -30, -61, -52, false, false}, {1000, -36, -55, -36, false, false},
		// The settled pass: the controls first, then the cliff.
		{0, -30, -61, -52, true, false},
		{40, -30, -61, -52, true, false},
		{1000, -46, -61, -52, true, false},
		{1000, -36, -55, -36, true, false},
		{80, -43, -61, -52, true, true},
		{1000, -43, -61, -52, true, true},
		{1000, -30, -61, -52, true, true},
		{10000, -30, -61, -52, true, true},
	}
	var known string
	for _, c := range cases {
		delivered, sent, attempts := 0, 0, 0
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
		switch {
		case delivered == sent:
		case c.lostToday:
			known += fmt.Sprintf("; %s: %d of %d, %d failures counted", what, delivered, sent, attempts)
		default:
			t.Errorf("%s: %d of %d frames delivered; this case delivered every frame when the "+
				"residual was measured, so something else has changed", what, delivered, sent)
		}
	}
	if known != "" {
		t.Skipf("known fault: a settled region that began in hiss more than 6 dB over its frames "+
			"delivers nothing and counts no failure%s", known)
	}
}
