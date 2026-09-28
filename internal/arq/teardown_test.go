package arq

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A station tearing a session down is still in it, and refuses every CONNECT
// it hears before the teardown ends — busy, whoever sent it and whether or
// not it is listening.
//
// A third station's CONNECT used to be accepted: DISCONNECTING is neither of
// the states the busy rule named, so the call fell through to the listening
// accept, and the session came up with the caller. The teardown then finished
// and closed it with no DISC — it closed "the" session, which was now the new
// one. The caller was left connected to a station that had dropped it, and the
// host was told CONNECTED to the caller and then a DISCONNECTED that named the
// old peer. A gateway, called the moment its channel clears, meets this often.
//
// The peer being disconnected is refused too, under either session. Re-sending
// the closing session's CONNECT means it never saw that session open, and a
// re-answer would reopen what this station is closing. A new session is the
// restarted-peer case, whose rule ends a lockout that would otherwise be
// permanent; a teardown ends by itself within its wait for the DISCACK, and
// the caller's next attempt is answered.
func TestATeardownRefusesEveryCallerBusy(t *testing.T) {
	for _, c := range []struct {
		name    string
		listen  bool
		src     string
		session uint32
	}{
		{"a third station", true, "K9XYZ", 0x33},
		{"a third station, not listening", false, "K9XYZ", 0x33},
		{"the peer, calling again under the closing session", true, "N0CALL", 0x11},
		{"the peer, calling under a new session", true, "N0CALL", 0x44},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			w := newStation(t, "W1AW", ea, true)
			hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
			w.await(t, EventConnected, 2*time.Second)
			w.sess.SetListen(c.listen)
			sentSince(eb.inbox)
			eventsSoFar(w)

			done := make(chan error, 1)
			go func() { done <- w.sess.Disconnect() }()
			readFrame(t, eb.inbox, wire.TypeDisc)

			hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: c.src, Dst: "W1AW", Session: c.session})
			answer := readFrame(t, eb.inbox, wire.TypeConnAck)
			if !wire.SameCall(answer.Dst, c.src) || answer.Reason != wire.ReasonBusy {
				t.Errorf("a CONNECT from %s during the teardown was answered %v to %s, want busy",
					c.src, answer.Reason, answer.Dst)
			}
			hear(t, ea, &wire.Frame{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
			if err := callReturns(t, done, 5*time.Second); err != nil {
				t.Fatal(err)
			}

			want := StateIdle
			if c.listen {
				want = StateListening
			}
			if s, id := w.sess.State(), w.sess.SessionID(); s != want || id != 0 {
				t.Errorf("after the teardown the station is %s with session %#x, want %s with none", s, id, want)
			}
			evs := eventsThrough(t, w, EventDisconnected, 2*time.Second)
			for _, ev := range evs[:len(evs)-1] {
				if ev.Kind == EventPending || ev.Kind == EventConnected || ev.Kind == EventDisconnected {
					t.Errorf("the host was told %+v during a teardown", ev)
				}
			}
			if last := evs[len(evs)-1]; !wire.SameCall(last.Peer, "N0CALL") {
				t.Errorf("the host was told %q disconnected, want N0CALL", last.Peer)
			}
		})
	}
}

// eventsThrough collects a station's events up to and including the first of
// kind, so a test can see everything the host was told before it.
func eventsThrough(t *testing.T, st *station, kind EventKind, within time.Duration) []Event {
	t.Helper()
	var out []Event
	deadline := time.After(within)
	for {
		select {
		case ev := <-st.events:
			out = append(out, ev)
			if ev.Kind == kind {
				return out
			}
		case <-deadline:
			t.Fatalf("no event of kind %d within %v; saw %+v", kind, within, out)
		}
	}
}
