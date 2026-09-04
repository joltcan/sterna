package radio

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/wire"
)

// cqFrame is a general call as it actually goes on the air.
func cqFrame(t *testing.T) []byte {
	t.Helper()
	raw, err := (&wire.Frame{Type: wire.TypeCQ, Src: "SM0ABC", Dst: "CQ",
		Payload: []byte("NARROW")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A CQ is a transmission, so the monitor interlock refuses it exactly as it
// refuses everything else. The link layer decides nothing here: Send is the one
// point every frame passes through, and it is where the refusal lives, so no
// later code path can invent a way to key the radio with a general call.
func TestMonitorOnlyRefusesACQ(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.Monitor = true
	var pttEvents atomic.Int32
	r := New(cfg, dev, key, fsk.New(), func(bool) { pttEvents.Add(1) })

	if err := r.Send(context.Background(), cqFrame(t)); !errors.Is(err, ErrMonitorOnly) {
		t.Fatalf("Send(CQ) = %v; want ErrMonitorOnly", err)
	}
	if n := key.keys.Load(); n != 0 {
		t.Errorf("transmitter was keyed %d times to send a CQ on a monitor-only station", n)
	}
	if n := dev.plays.Load(); n != 0 {
		t.Errorf("CQ audio was played %d times on a monitor-only station", n)
	}
	if n := pttEvents.Load(); n != 0 {
		t.Errorf("%d PTT notifications were emitted for a CQ on a monitor-only station", n)
	}
}

// Carrier sense is not waived for a general call either. A CQ is the frame most
// likely to be sent into a channel somebody else is already using — it is what
// an idle station transmits when it wants a contact, with no session in
// progress to tell it the frequency is occupied.
//
// The squelch has heard nothing here, and a channel this station has never
// listened to counts as occupied, so the call waits rather than transmitting
// over whoever is there. The context expiring is what ends the wait; nothing
// reaches the keyer.
func TestCQWaitsForAClearChannel(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.SlotTime = 10 * time.Millisecond
	cfg.Persistence = 1.0 // transmit on the first clear slot, so only busy can hold it
	r := New(cfg, dev, key, fsk.New(), nil)

	if !r.Busy() {
		t.Fatal("a channel this station has never listened to must count as occupied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := r.Send(ctx, cqFrame(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send(CQ) into a busy channel = %v; want the carrier-sense wait to hold it", err)
	}
	if n := key.keys.Load(); n != 0 {
		t.Errorf("transmitter was keyed %d times for a CQ on a busy channel", n)
	}
	if n := dev.plays.Load(); n != 0 {
		t.Errorf("CQ audio was played %d times on a busy channel", n)
	}
}
