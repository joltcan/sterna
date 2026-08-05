package arq

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"
)

// budgetEndpoint is a countingEndpoint that also enforces a transmit budget,
// the way internal/radio does: MaxBatch says how many frames fit one
// transmission, and SendBatch refuses a group that ignores the answer — which
// is exactly what the real radio does to a group over its transmit-time
// limit, and exactly the mid-session failure the budget exists to prevent.
type budgetEndpoint struct {
	*countingEndpoint
	fit int // frames per transmission the "radio" accepts

	mu       sync.Mutex
	biggest  int // largest group SendBatch was handed
	refusals int
}

func (b *budgetEndpoint) MaxBatch(sizes []int) int {
	if b.fit < 1 {
		return len(sizes)
	}
	if len(sizes) < b.fit {
		return len(sizes)
	}
	return b.fit
}

func (b *budgetEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	b.mu.Lock()
	if len(frames) > b.biggest {
		b.biggest = len(frames)
	}
	over := b.fit >= 1 && len(frames) > b.fit
	if over {
		b.refusals++
	}
	b.mu.Unlock()
	if over {
		return context.DeadlineExceeded // any error: the radio would refuse
	}
	return b.countingEndpoint.SendBatch(ctx, frames)
}

// A window of frames each inside the transmit-time limit can add up to a
// transmission that is not. Measured on the bench: four QAM16-1/2 frames of
// 32 blocks came to 10.35 s against what was then a 10 s limit, so
// `-blocks 32` at the default window could never move a byte — the radio
// refused every group and the refusal read as a dead link. The session has
// to ask the radio how many frames fit and trim the group, and the transfer
// has to complete.
func TestGroupIsTrimmedToTheTransmitBudget(t *testing.T) {
	ea, eb, _ := newPair()
	be := &budgetEndpoint{countingEndpoint: &countingEndpoint{endpoint: ea}, fit: 2}
	caller := newStationWindow(t, "N0CALL", be, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("0123456789abcdef"), 8*128/16)
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send with a budget of 2 against a window of 4: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 5*time.Second)
		got = append(got, ev.Data...)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d bytes, not what was sent", len(got))
	}

	be.mu.Lock()
	biggest, refusals := be.biggest, be.refusals
	be.mu.Unlock()
	if refusals > 0 {
		t.Errorf("the radio refused %d groups; the session built transmissions "+
			"over the budget it was told about", refusals)
	}
	if biggest > 2 {
		t.Errorf("largest group was %d frames against a budget of 2", biggest)
	}
	if biggest < 2 {
		t.Errorf("largest group was %d frames; the session is not using the "+
			"budget it has", biggest)
	}
}

// The knob has to be able to fail: without the budget capability the same
// transfer must still group by the full window, or the test above passes
// because nothing groups at all.
func TestWithoutABudgetTheWindowRules(t *testing.T) {
	ea, eb, _ := newPair()
	ca := &countingEndpoint{endpoint: ea}
	caller := newStationWindow(t, "N0CALL", ca, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("0123456789abcdef"), 8*128/16)
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 5*time.Second)
		got = append(got, ev.Data...)
	}

	tx, frames := ca.counts()
	if tx >= frames {
		t.Errorf("%d transmissions for %d frames; without a budget the window "+
			"should still group several frames per transmission", tx, frames)
	}
}
