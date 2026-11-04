package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A host that has stopped reading cannot hold the station past its shutdown.
//
// Received payload waits for the host however long it takes, which is right
// while the station runs and wrong once it is stopping: with the event buffer
// full, the run loop sat on the next chunk forever — no acknowledgement, no
// identification, no teardown — and a stop ended only in SIGKILL.
func TestAStationStopsWhileItsHostIsNotReading(t *testing.T) {
	ea, _, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	// One chunk more than the event buffer holds, and nobody reading Events.
	n := cap(s.events) + 1
	for seq := 1; seq <= n; seq++ {
		hear(t, ea, &wire.Frame{Type: wire.TypeData, Session: 0x11, Seq: uint16(seq), Payload: []byte{byte(seq)}}) //nolint:gosec // bounded by n
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(s.events) < cap(s.events) {
		if time.Now().After(deadline) {
			t.Fatalf("the event buffer holds %d of %d after %d chunks; the test never reached a full buffer",
				len(s.events), cap(s.events), n)
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v on a stop, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run had not returned 3 s after being stopped: the host's full event buffer holds the station")
	}
}
