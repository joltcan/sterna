package ofdm

import (
	"bytes"
	"math/rand"
	"testing"
)

// A frame that arrives shortly after Reset, inside a burst that never settles,
// must still be scanned.
//
// With the radio's squelch open the channel is one endless loud region: the
// streaming scan walks its markers forward through it rather than rescanning,
// and a station resets its receiver after every transmission of its own. The
// markers used to survive that reset. pendingTried still held the old
// buffer's length, so the new audio was not scanned until as much of it had
// arrived as the old buffer had held, and pendingFrom then started the scan
// that far in — past the acknowledgement the transfer was waiting for. On the
// air every data frame was delivered, every acknowledgement sat clean at
// 25 dB in the sender's own recording and decoded offline, and the transfer
// stalled one window in.
//
// The hiss before the reset is kept under floorDeafAfter chunks, so the floor
// stays where the boot silence put it and the region stays endless — which is
// the condition on the air, and the only one in which the markers are read.
func TestAFrameSoonAfterResetInEndlessHissIsFound(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0xa5}, 13) // an acknowledgement's size
	frame, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}

	rx := w.NewRx()
	rng := rand.New(rand.NewSource(11))
	noise := func(n, span int) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(rng.Intn(span) - span/2)
		}
		return out
	}

	feed(rx, noise(2*48000, 8), 4800) // interface boot silence: a low floor
	if got := feed(rx, noise(4*48000, 12000), 4800); len(got) != 0 {
		t.Fatalf("hiss decoded as %d frames", len(got))
	}
	if !rx.pendingScanAfterHiss() {
		t.Fatal("the hiss did not leave a pending scan behind, so this test is not exercising the markers it exists for")
	}

	rx.Reset() // our own transmission has just ended

	// A second of hiss, the far station's carrier quietening it, the
	// acknowledgement, and hiss again: still one region that never settles.
	var air []int16
	air = append(air, noise(48000, 12000)...)
	air = append(air, noise(14400, 64)...)
	air = append(air, frame...)
	air = append(air, noise(14400, 64)...)
	air = append(air, noise(2*48000, 12000)...)

	got := feed(rx, air, 4800)
	if len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("after Reset inside endless hiss the receiver delivered %d frames, want the one acknowledgement: stale scan markers aimed the scan past it", len(got))
	}
}

// pendingScanAfterHiss reports whether the streaming scan is holding markers
// into the current buffer — the state Reset must discard.
func (r *Rx) pendingScanAfterHiss() bool {
	return r.pendingTried > 0 || r.pendingFrom > r.base
}
