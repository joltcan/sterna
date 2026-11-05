package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A station stopped with work waiting ends its session with one transmission,
// the identification and the DISC, under the callsign the session ran under,
// and acts on nothing else.
//
// A select with several cases ready picks one at random. Run used to take the
// peer's frame or the host's request as readily as the cancellation, and the
// radio refuses every transmission on a cancelled context: the peer's DISC
// was "answered" with an ID and DISCACK that never went out and the session
// closed in silence, or the Disconnect a TNC queues as shutdown closes its
// client sent a DISC that never went out and closed the session behind an
// identification alone. Either way the far end was never told. Repeated,
// because the old code got it right whenever the draw went its way.
func TestAStopWithWorkWaitingEndsTheSessionWithOneIDAndDISC(t *testing.T) {
	for i := range 30 {
		ea, eb, _ := newPair()
		k := newKeyupEndpoint(t, ea)
		k.refuseDone = true
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		s, err := New(cfg, k)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, "N0CALL", 0x11)
		s.markIdentified()

		// A Disconnect waiting to be handed over, as do() hands one, and a
		// DISC from the peer citing the session, both ready before the stop.
		stopRequest := make(chan struct{})
		go func() {
			select {
			case s.requests <- request{kind: "disconnect", reply: make(chan error, 1)}:
			case <-stopRequest:
			}
		}()
		hear(t, ea, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
		time.Sleep(5 * time.Millisecond) // the request's sender parked on the channel

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.Run(ctx); err != nil {
			t.Fatalf("Run returned %v on a stop", err)
		}
		close(stopRequest)

		got := k.transmissions()
		want := [][]wire.Type{{wire.TypeID, wire.TypeDisc}}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("run %d: transmitted %v, want %v: the session ends with one identification and DISC",
				i, got, want)
		}
		heard := sentSince(eb.inbox)
		if len(heard) != 2 {
			t.Fatalf("run %d: the peer heard %d frames, want 2", i, len(heard))
		}
		id, disc := heard[0], heard[1]
		if id.Src != "W1AW" || string(id.Payload) != "W1AW" {
			t.Errorf("run %d: the identification came from %q naming %q, want W1AW", i, id.Src, id.Payload)
		}
		if disc.Src != "W1AW" || disc.Dst != "N0CALL" || disc.Session != 0x11 {
			t.Errorf("run %d: the DISC went %s -> %s citing %#x, want W1AW -> N0CALL citing 0x11",
				i, disc.Src, disc.Dst, disc.Session)
		}
	}
}

// A stop in the middle of a data transfer ends the session with the
// identification and the DISC too. The failed send used to close the session
// itself, as a lost link, with an identification and no DISC, and the
// shutdown then found no session to end: the far end waited out its own
// timers on a station that had told it nothing.
func TestAStopMidSendEndsTheSessionWithADISC(t *testing.T) {
	ea, _, _ := newPair()
	k := newKeyupEndpoint(t, ea)
	k.refuseDone = true
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.AckTimeout = 5 * time.Second // the stop lands inside the first wait
	s, err := New(cfg, k)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	s.markIdentified()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx) }()
	sent := make(chan error, 1)
	go func() { sent <- s.Send([]byte("a transfer the station is stopped in the middle of")) }()

	deadline := time.Now().Add(5 * time.Second)
	for len(k.transmissions()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the data group never went out")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-ran:
	case <-time.After(10 * time.Second):
		t.Fatal("Run had not returned 10 s after being stopped")
	}
	if err := <-sent; err == nil {
		t.Error("a send cut short by a stop reported success")
	}

	got := k.transmissions()
	want := [][]wire.Type{{wire.TypeData}, {wire.TypeID, wire.TypeDisc}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("transmitted %v, want %v: the data, then the identification and the DISC", got, want)
	}
}
