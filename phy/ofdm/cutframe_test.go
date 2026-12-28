package ofdm

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// A frame whose carrier goes while it is still being sent, at a station
// idling in open-squelch hiss, is counted once and waited for no longer.
//
// The hiss comes back over the rest of the frame, louder than the frame was.
// Its header was read while it arrived; what is left of it lies in a stretch
// under the hiss, and the stretch stops where the hiss begins, short of the
// end the header states. Two things have to happen then, and each went
// wrong once.
//
// The appointment for the frame's stated end has to go: the audio up to it
// has arrived, and it is hiss. Kept, it was met on the next look and made
// again on every one after (see decodeSpan); debug/2048.wav showed that by
// accident, through a header one stretch happened to read in a foreign
// waveform, and stopped showing it when a stretch's edges moved by half a
// symbol (2026-12-28: TestAStretchUnderARegionsLevelMakesNoAppointmentItCannotKeep
// passes with the appointment kept). Here it is shown on purpose: with the
// appointment kept, one stood more than a second overdue at 126 to 144
// looks of six receivers over 4 s of hiss and at 606 to 624 over 12 s, and
// scenes that take 10 s to decode took 269.
//
// And the frame has to be counted. Its header decoded and its payload never
// will, which is what Undecoded exists to show, but the appointment was
// dropped with nothing remembered, and on an open squelch the region never
// settles, so no settled pass came to count it: Undecoded read 0 at ten of
// ten receivers after a later keyup had decoded behind the cut frame, and 1
// at each of ten when a mute followed the hiss. It reads 1 in both now, and
// 1 is all it may read: the settled pass that does come after a mute counts
// the frame itself and must not find it counted already.
func TestAFrameCutOffByReturningHissIsCountedOnceAndNotWaitedFor(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over alignments on one goroutine; the plain suite runs it")
	}
	w, want, frames := idAndConnect(t)
	// A data frame at the shipped ceiling, a second long: the keyup's own
	// two frames are too short to cut twenty symbols in.
	data, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	long, err := data.Modulate(bytes.Repeat([]byte{0x5a}, 440))
	if err != nil {
		t.Fatal(err)
	}
	ms := func(n int) int { return n * sampleRate / 1000 }
	const frame, carrier, hiss, mute = -52.0, -61.0, -30.0, -92.0
	for _, then := range []string{"a later keyup under the same hiss", "a mute"} {
		for _, kept := range []int{8, 20} {
			for a := 0; a < 3; a++ {
				rng := rand.New(rand.NewSource(int64(a + 1)))
				rx := w.NewRx()
				if got := feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800); len(got) != 0 {
					t.Fatalf("the radio's mute decoded as %d frames", len(got))
				}
				air := levelAt(rng, ms(430), carrier)
				air = append(air, onCarrier(rng, long[:kept*symLen], frame, carrier)...)
				air = append(air, levelAt(rng, 2*sampleRate, hiss)...)
				var expect [][]byte
				if then == "a mute" {
					air = append(air, levelAt(rng, 2*sampleRate, mute)...)
				} else {
					expect = want
					air = append(air, levelAt(rng, ms(430), carrier)...)
					air = append(air, onCarrier(rng, frames[0], frame, carrier)...)
					air = append(air, levelAt(rng, ms(50), carrier)...)
					air = append(air, onCarrier(rng, frames[1], frame, carrier)...)
					air = append(air, levelAt(rng, ms(230), carrier)...)
					air = append(air, levelAt(rng, 3*sampleRate, hiss)...)
				}
				var got [][]byte
				overdue := 0
				for i := 0; i+4800 <= len(air); i += 4800 {
					got = append(got, rx.Process(air[i:i+4800])...)
					if heard := rx.base + int64(len(rx.buf)); rx.pendingNeed > 0 && rx.pendingNeed <= heard-sampleRate {
						overdue++
					}
				}
				what := fmt.Sprintf("a frame cut %d symbols in by hiss, then %s, alignment %d", kept, then, a)
				if inOrder(got, expect) != len(expect) || len(got) != len(expect) {
					t.Errorf("%s: %d frames delivered, %d of the %d sent after it in order", what, len(got), inOrder(got, expect), len(expect))
				}
				if rx.Undecoded() != 1 || rx.HeaderFails() != 0 {
					t.Errorf("%s: Undecoded %d and HeaderFails %d; the cut frame is one undecodable frame", what, rx.Undecoded(), rx.HeaderFails())
				}
				if overdue != 0 {
					t.Errorf("%s: an appointment for audio that arrived more than a second before stood at %d looks", what, overdue)
				}
			}
		}
	}
}
