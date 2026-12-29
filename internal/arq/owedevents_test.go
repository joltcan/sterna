package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// A host too slow to take events loses the advisory ones and never the end or
// the beginning of a session: it goes by those to know whose data it is
// writing. Both used to be dropped like the rest.
func TestAFullEventQueueDoesNotLoseASession(t *testing.T) {
	ctx := context.Background()
	frame := func(typ wire.Type, id uint32, src string) []byte {
		return encoded(t, &wire.Frame{Type: typ, Session: id, Src: src, Dst: "W1AW"})
	}
	open := func(t *testing.T) *Session {
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		s, err := New(cfg, newDGRadio())
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(true)
		s.handleIncoming(ctx, frame(wire.TypeConnect, 7, "K1AAA"))
		for len(s.events) < cap(s.events) {
			s.emit(Event{Kind: EventCQ, Peer: "N0ISE"})
		}
		return s
	}
	// taken is what of a session's life the host reads, the backlog first,
	// while the station gives it the data of the session it is in.
	taken := func(s *Session, data *wire.Frame) (got []string) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.handleIncoming(ctx, encoded(t, data))
		}()
		for {
			switch ev := <-s.events; ev.Kind {
			case EventConnected:
				got = append(got, "connected "+ev.Peer)
			case EventDisconnected:
				got = append(got, "disconnected "+ev.Peer)
			case EventData:
				<-done
				return append(got, "data "+ev.Peer)
			}
		}
	}
	want := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("the host was told %q, want %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("the host was told %q, want %q", got, want)
			}
		}
	}

	t.Run("replaced", func(t *testing.T) {
		s := open(t)
		s.handleIncoming(ctx, frame(wire.TypeDisc, 7, "K1AAA"))
		s.handleIncoming(ctx, frame(wire.TypeConnect, 8, "K1BBB"))
		want(t, taken(s, &wire.Frame{Type: wire.TypeData, Session: 8, Seq: 1, Payload: []byte("x")}),
			"connected K1AAA", "disconnected K1AAA", "connected K1BBB", "data K1BBB")
	})
	t.Run("many times over", func(t *testing.T) {
		s := open(t)
		s.handleIncoming(ctx, frame(wire.TypeDisc, 7, "K1AAA"))
		for id := uint32(100); id < 150; id++ {
			s.handleIncoming(ctx, frame(wire.TypeConnect, id, "K9EVIL"))
			s.handleIncoming(ctx, frame(wire.TypeDisc, id, "K9EVIL"))
			if n := len(s.eventsOwed); n > 2 {
				t.Fatalf("%d events kept for a host that takes none", n)
			}
		}
		s.handleIncoming(ctx, frame(wire.TypeConnect, 8, "K1BBB"))
		want(t, taken(s, &wire.Frame{Type: wire.TypeData, Session: 8, Seq: 1, Payload: []byte("x")}),
			"connected K1AAA", "disconnected K1AAA", "connected K1BBB", "data K1BBB")
	})
}

// What waited goes out as soon as there is room, with nothing else happening.
func TestAnOwedEventGoesOutWhenTheHostReads(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	tx := newDGRadio()
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	for len(s.events) < cap(s.events) {
		s.emit(Event{Kind: EventCQ, Peer: "N0ISE"})
	}
	tx.inbox <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 7, Src: "K1AAA", Dst: "W1AW"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Run(ctx) }()
	waitState(t, s, StateConnected)
	got := make(chan Event, 1)
	go func() {
		for ev := range s.events {
			if ev.Kind == EventConnected {
				got <- ev
				return
			}
		}
	}()
	waitUntil(t, "the host to be told of the session", func() bool { return len(got) == 1 })
}
