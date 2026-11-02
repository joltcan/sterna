package arq

import (
	"context"
	"sync"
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
			w := newClosingStation(t, "W1AW", ea, true)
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

// newClosingStation is newStation with a 2 s acknowledgement timeout, and so a
// 2 s teardown wait, the wait these tests were written against. The wait is
// the acknowledgement timeout now, and newStation's 300 ms would leave a test
// that puts a frame on the air mid-teardown racing the wait's end, and let one
// that says a frame ended the wait pass when the wait had simply run out.
func newClosingStation(t *testing.T, call string, tx Transceiver, listen bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 2 * time.Second
	cfg.Retries = 4
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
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

// lastIDOf reads the identifier a station keeps for the session it last
// closed, which it needs to answer a repeated DISC for it.
func lastIDOf(s *Session) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastID
}

// A DISC from the peer that crosses ours — its host hung up at the same moment
// as ours — is the peer closing the very session we are closing. It is
// answered, as any DISC citing the session is (§30.10.1), and it ends the wait
// for the DISCACK as a DISCACK would: the peer has closed its side, and nothing
// else is coming. It used to go unanswered, because only a connected station
// answered a DISC, and both stations sat out their full wait with the channel
// refused to every caller meanwhile.
//
// The session is closed once: the host hears one disconnection, and the
// station keeps the session's identifier to answer a repeat of that DISC.
func TestACrossingDiscIsAnsweredAndEndsTheWait(t *testing.T) {
	ea, eb, _ := newPair()
	w := newClosingStation(t, "W1AW", ea, true)
	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
	w.await(t, EventConnected, 2*time.Second)
	sentSince(eb.inbox)
	eventsSoFar(w)

	done := make(chan error, 1)
	go func() { done <- w.sess.Disconnect() }()
	readFrame(t, eb.inbox, wire.TypeDisc)

	hear(t, ea, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
	ack := readFrame(t, eb.inbox, wire.TypeDiscAck)
	if !wire.SameCall(ack.Dst, "N0CALL") || ack.Session != 0x11 {
		t.Errorf("the crossing DISC was answered to %s citing %#x, want N0CALL and the session 0x11", ack.Dst, ack.Session)
	}
	// Well inside the 2 s the wait would otherwise run.
	if err := callReturns(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	evs := eventsThrough(t, w, EventDisconnected, time.Second)
	if last := evs[len(evs)-1]; !wire.SameCall(last.Peer, "N0CALL") {
		t.Errorf("the host was told %q disconnected, want N0CALL", last.Peer)
	}
	for _, ev := range eventsSoFar(w) {
		if ev.Kind == EventDisconnected {
			t.Errorf("the session was closed twice: %+v", ev)
		}
	}
	if s, id, last := w.sess.State(), w.sess.SessionID(), lastIDOf(w.sess); s != StateListening || id != 0 || last != 0x11 {
		t.Errorf("after the teardown: %s, session %#x, last closed %#x; want listening, none, 0x11", s, id, last)
	}
}

// Only a DISC for the session being closed ends the wait. One citing anything
// else is handled as it always was — here, ignored — and the station is still
// closing its session when the next frame arrives.
func TestADiscForAnotherSessionDoesNotEndTheWait(t *testing.T) {
	ea, eb, _ := newPair()
	w := newClosingStation(t, "W1AW", ea, true)
	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
	w.await(t, EventConnected, 2*time.Second)
	sentSince(eb.inbox)

	done := make(chan error, 1)
	go func() { done <- w.sess.Disconnect() }()
	readFrame(t, eb.inbox, wire.TypeDisc)

	hear(t, ea, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x99})
	// Heard after it, so answered after it: busy if the teardown is still
	// under way, accepted if that DISC wrongly ended it.
	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33})
	if a := readFrame(t, eb.inbox, wire.TypeConnAck); a.Reason != wire.ReasonBusy {
		t.Errorf("a caller after a DISC for session 0x99 was answered %v; the teardown of 0x11 had ended", a.Reason)
	}
	hear(t, ea, &wire.Frame{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
	if err := callReturns(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeDiscAck {
			t.Errorf("a DISC for a session this station never held was answered: %+v", f)
		}
	}
}

// discCrossing holds the first DISC each of two stations sends until both have
// sent one, then puts both on the air: two hosts hanging up at the same moment,
// each station already waiting for its DISCACK when the other's DISC arrives.
type discCrossing struct {
	mu   sync.Mutex
	held []func()
	done bool
}

type crossingEndpoint struct {
	*endpoint
	x *discCrossing
}

func (c *crossingEndpoint) Send(ctx context.Context, frame []byte) error {
	if f, err := wire.Decode(frame); err == nil && f.Type == wire.TypeDisc {
		c.x.mu.Lock()
		if !c.x.done {
			cp, ep := append([]byte(nil), frame...), c.endpoint
			c.x.held = append(c.x.held, func() { _ = ep.Send(ctx, cp) })
			var release []func()
			if len(c.x.held) == 2 {
				release, c.x.held, c.x.done = c.x.held, nil, true
			}
			c.x.mu.Unlock()
			for _, r := range release {
				r()
			}
			return nil
		}
		c.x.mu.Unlock()
	}
	return c.endpoint.Send(ctx, frame)
}

// The whole case: both ends disconnect at once, and both are done at once.
func TestTwoStationsDisconnectingAtOnceBothFinishAtOnce(t *testing.T) {
	ea, eb, _ := newPair()
	x := &discCrossing{}
	a := newClosingStation(t, "N0CALL", &crossingEndpoint{ea, x}, false)
	b := newClosingStation(t, "W1AW", &crossingEndpoint{eb, x}, true)
	if err := a.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	b.await(t, EventConnected, 2*time.Second)
	sess := a.sess.SessionID()
	eventsSoFar(a)
	eventsSoFar(b)

	aDone, bDone := make(chan error, 1), make(chan error, 1)
	go func() { aDone <- a.sess.Disconnect() }()
	go func() { bDone <- b.sess.Disconnect() }()
	for _, st := range []struct {
		name string
		s    *station
		done chan error
		peer string
	}{{"N0CALL", a, aDone, "W1AW"}, {"W1AW", b, bDone, "N0CALL"}} {
		if err := callReturns(t, st.done, time.Second); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		ev := eventsThrough(t, st.s, EventDisconnected, time.Second)
		if last := ev[len(ev)-1]; !wire.SameCall(last.Peer, st.peer) {
			t.Errorf("%s told its host %q disconnected, want %s", st.name, last.Peer, st.peer)
		}
		if id, last := st.s.sess.SessionID(), lastIDOf(st.s.sess); id != 0 || last != sess {
			t.Errorf("%s holds session %#x and last closed %#x, want none and %#x", st.name, id, last, sess)
		}
	}
}
