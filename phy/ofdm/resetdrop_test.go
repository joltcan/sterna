package ofdm

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// Audio heard before Reset is never delivered after it.
//
// The station calls Reset around its own transmission, and what the
// receiver holds at that moment is a frame the far station was still
// sending, or our own audio coming back. A frame completed after Reset from
// a part heard before it would be delivered as heard now: stitched across a
// transmission that was not in it, and, when the part held is our own
// echo, a frame nobody sent us. Everything above trusts a delivered frame.
//
// Nothing held this. With Reset keeping its buffer (and base with it), a
// frame cut by Reset anywhere short of its end was delivered when the rest
// arrived, in silence and in hiss, and the only tests that failed were two
// about the pace of the noise floor (audit of 2026-12-27, and again at
// 14845bc). TestAFrameSoonAfterResetInEndlessHissIsFound asks the opposite
// question: that a frame after Reset is found.
//
// Each scene is run without the Reset first and must deliver the frame, or
// the silence with it would show only a scene nothing decodes in.
func TestAudioBeforeResetIsNeverDelivered(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cut, after := payload(w.MaxPayload(), 71), payload(w.MaxPayload(), 72)
	frame, err := w.Modulate(cut)
	if err != nil {
		t.Fatal(err)
	}
	later, err := w.Modulate(after)
	if err != nil {
		t.Fatal(err)
	}
	ms := func(n int) int { return n * sampleRate / 1000 }
	const level, carrier, hiss, mute = -30.0, -61.0, -42.0, -92.0
	for _, squelch := range []string{"a closed squelch", "open-squelch hiss"} {
		// What the channel idles at, and so what follows the frame.
		idle := mute
		if squelch == "open-squelch hiss" {
			idle = hiss
		}
		// Reset lands this many samples short of the frame's end: all but
		// the last two symbols heard, the preamble and header alone, and
		// half of it.
		cuts := []int{2 * symLen, len(frame) - 5*symLen, len(frame) / 2}
		for _, short := range cuts[:sweep(len(cuts))] {
			for _, reset := range []bool{false, true} {
				rng := rand.New(rand.NewSource(int64(short)))
				rx := w.NewRx()
				// The interface's own silence first, so the hiss is one
				// region that never settles, as on the air.
				feed(rx, levelAt(rng, 2*sampleRate, mute), 4800)
				before := levelAt(rng, sampleRate, idle)
				before = append(before, levelAt(rng, ms(200), carrier)...)
				on := onCarrier(rng, frame, level, carrier)
				before = append(before, on[:len(on)-short]...)
				rest := append(on[len(on)-short:], levelAt(rng, ms(200), carrier)...)
				rest = append(rest, levelAt(rng, sampleRate, idle)...)

				what := fmt.Sprintf("%s, a frame cut %d samples short of its end", squelch, short)
				if got := feed(rx, before, 4800); len(got) != 0 {
					t.Fatalf("%s: %d frames delivered before the frame had ended", what, len(got))
				}
				if reset {
					rx.Reset()
				}
				got := feed(rx, rest, 4800)
				if !reset {
					if len(got) != 1 || !bytes.Equal(got[0], cut) {
						t.Fatalf("%s, with no Reset: %d frames delivered, want the frame; the scene shows nothing", what, len(got))
					}
					continue
				}
				if len(got) != 0 {
					t.Errorf("%s by Reset: %d frames delivered from audio heard before it", what, len(got))
				}
				// And the receiver is not left deaf, nor holding the old
				// frame for later: the next one is delivered, alone.
				next := levelAt(rng, ms(200), carrier)
				next = append(next, onCarrier(rng, later, level, carrier)...)
				next = append(next, levelAt(rng, ms(200), carrier)...)
				next = append(next, levelAt(rng, sampleRate, idle)...)
				if got := feed(rx, next, 4800); len(got) != 1 || !bytes.Equal(got[0], after) {
					t.Errorf("%s by Reset: the next frame came out as %d frames, want it alone", what, len(got))
				}
			}
		}
	}

	// And Reset cancels an appointment. A header read for a frame still
	// arriving makes an appointment for the frame's stated end, with what
	// the header look measured kept for listening to the body. The frame is
	// part of what Reset drops: the station has keyed since, and what
	// arrives afterwards is not the rest of that frame. An appointment kept
	// would have the next look listen for the old frame's body at the old
	// frame's place in audio that never held it, would hold the floor's
	// all-loud count until the old frame's stated end (trackFloor), and
	// would be offered a retry from a look that began in audio that is gone.
	//
	// Until 2026-12-28 Reset was also the one way out of the wait for a
	// header whose frame never came, which under an open squelch left the
	// receiver deaf until the stated end. That is mended where it arose
	// (TestAHeaderWhoseFrameNeverComesDoesNotDeafenTheScan), so a receiver
	// that kept its appointments across Reset would deliver the next frame
	// here all the same, and the delivery below does not show that Reset
	// did anything. What Reset does is therefore read off the receiver: an
	// appointment stands before it and none after. None of the scenes above
	// has one standing when Reset comes.
	long, err := NewWaveformProfile("BPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	long.SetPayloadBlocks(maxFrameBlocks)
	stalled, err := long.Modulate(payload(maxFrameBytes, 73))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(3))
	rx := w.NewRx()
	feed(rx, make([]int16, 4*sampleRate), 4800)
	// Hiss at -35 dBFS for good, the frames 10 dB over it, as in the
	// stalled-header scene: the cut header 50 ms in, a second of it.
	before := levelAt(rng, 2*sampleRate, -35)
	for i, v := range stalled[:sampleRate] {
		before[ms(50)+i] += v / 2
	}
	if got := feed(rx, before, 4800); len(got) != 0 {
		t.Fatalf("a header for a %.0f s frame cut off after a second: %d frames delivered", long.FrameDuration(maxFrameBytes).Seconds(), len(got))
	}
	if rx.pendingNeed == 0 || len(rx.appts) != 1 {
		t.Fatalf("%d appointments stand after a header whose frame was cut off, the earliest end at %d; the scene shows nothing about Reset", len(rx.appts), rx.pendingNeed)
	}
	rx.Reset()
	if rx.pendingNeed != 0 || len(rx.appts) != 0 || rx.needRel != 0 || rx.needBody != nil {
		t.Errorf("after Reset %d appointments stand, the earliest end at %d (needRel %d, a body kept: %v); want none",
			len(rx.appts), rx.pendingNeed, rx.needRel, rx.needBody != nil)
	}
	next := levelAt(rng, 3*sampleRate, -35)
	for i, v := range later {
		next[sampleRate+i] += v / 2
	}
	if got := feed(rx, next, 4800); len(got) != 1 || !bytes.Equal(got[0], after) {
		t.Errorf("open-squelch hiss, Reset while the scan waited for a frame that never came: the next frame came out as %d frames, want it alone", len(got))
	}
}
