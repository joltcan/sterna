package arq

import (
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// newPatientStation is newStation with a longer wait for each CONNACK, for the
// tests that must fit several exchanges inside one of them: a crossed call
// answered and then torn down before the call's own wait runs out.
func newPatientStation(t *testing.T, call string, tx Transceiver, listen bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = time.Second
	cfg.Retries = 4
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
}

// hear puts a frame on the air for the station at ep.
func hear(t *testing.T, ep *endpoint, f *wire.Frame) {
	t.Helper()
	f.Version = wire.Version
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ep.inbox <- raw
}

// callReturns waits for a Connect running in the background.
func callReturns(t *testing.T, done <-chan error, within time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		t.Fatalf("the request had not returned after %v", within)
		return nil
	}
}

// sentSince drains what a station has transmitted since the last read.
func sentSince(ch chan []byte) []*wire.Frame {
	var out []*wire.Frame
	for {
		select {
		case raw := <-ch:
			if f, err := wire.Decode(raw); err == nil {
				out = append(out, f)
			}
		default:
			return out
		}
	}
}

// eventsSoFar drains the events a station has reported.
func eventsSoFar(st *station) []Event {
	var out []Event
	for {
		select {
		case ev := <-st.events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

// A station with a call of its own in flight is not free to answer somebody
// else's. It used to, when it was listening: the crossed-call tiebreak covers
// only the station being called, so a third station's CONNECT fell through to
// the ordinary accept and the session came up with the third station. The
// call, never answered, then took that session for its own crossed call and
// reported success — Connect("SM0ABC") returned nil with the station connected
// to K9XYZ. It is refused busy instead, as a station in a session refuses a
// third station, listening or not, and the call carries on undisturbed.
func TestACallInFlightRefusesAThirdStationBusy(t *testing.T) {
	for _, listen := range []bool{true, false} {
		t.Run(fmt.Sprintf("listen=%v", listen), func(t *testing.T) {
			ea, eb, _ := newPair() // SM0ABC never answers
			w := newStation(t, "W1AW", ea, listen)

			done := make(chan error, 1)
			go func() { done <- w.sess.Connect("SM0ABC") }()
			ours := readFrame(t, eb.inbox, wire.TypeConnect).Session

			hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33})
			refusal := readFrame(t, eb.inbox, wire.TypeConnAck)
			if !wire.SameCall(refusal.Dst, "K9XYZ") || refusal.Reason != wire.ReasonBusy {
				t.Fatalf("a third station calling during our call was answered %v to %s, want busy to K9XYZ",
					refusal.Reason, refusal.Dst)
			}
			if s, p := w.sess.State(), w.sess.Peer(); s != StateConnecting || p != "SM0ABC" {
				t.Errorf("after refusing K9XYZ the station is %s with %q; the call to SM0ABC is still in flight", s, p)
			}

			if err := callReturns(t, done, 5*time.Second); err == nil {
				t.Fatalf("a call nobody answered reported success; the station is %s with %q",
					w.sess.State(), w.sess.Peer())
			}
			for _, f := range sentSince(eb.inbox) {
				if f.Type == wire.TypeConnect && f.Session != ours {
					t.Errorf("a CONNECT after the refusal cited session %#x, want the call's own %#x", f.Session, ours)
				}
			}
			want := StateIdle
			if listen {
				want = StateListening
			}
			if s := w.sess.State(); s != want {
				t.Errorf("after the unanswered call the station is %s, want %s", s, want)
			}
			for _, ev := range eventsSoFar(w) {
				if ev.Kind == EventPending || ev.Kind == EventConnected {
					t.Errorf("the host was told %+v about a call this station refused", ev)
				}
			}
		})
	}
}

// Whatever brings a session up while a call is in flight, the call reports
// success only when that session is with the station it called. Refusing
// third stations (above) closes the one way this build had to get here; this
// keeps a future one from reporting another station's session as the call's
// own, and from tearing that session down on the way out.
func TestACallReportsSuccessOnlyForTheStationItCalled(t *testing.T) {
	ea, eb, _ := newPair() // SM0ABC never answers
	w := newStation(t, "W1AW", ea, true)

	done := make(chan error, 1)
	go func() { done <- w.sess.Connect("SM0ABC") }()
	readFrame(t, eb.inbox, wire.TypeConnect)

	// A session with K9XYZ comes up while the call waits, by a path nothing
	// here offers any more: put it there by hand.
	w.sess.mu.Lock()
	w.sess.state, w.sess.peer, w.sess.sessID = StateConnected, "K9XYZ", 0x33
	w.sess.mu.Unlock()

	if err := callReturns(t, done, 5*time.Second); err == nil {
		t.Fatal("the call to SM0ABC reported success while the station was connected to K9XYZ")
	}
	if s, p, id := w.sess.State(), w.sess.Peer(), w.sess.SessionID(); s != StateConnected || p != "K9XYZ" || id != 0x33 {
		t.Errorf("the session with K9XYZ became %s with %q, session %#x; the call must leave it alone", s, p, id)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeConnect {
			t.Errorf("the call went on calling SM0ABC (session %#x) from inside a session with K9XYZ", f.Session)
		}
	}
}

// A crossed call can come up inbound and be closed again inside one wait for
// the CONNACK. The call is over at that point — the station answered instead
// of calling — but the old check asked only "connected now?", found the
// station idle, and called again: with the session identifier the teardown had
// just cleared, so every retry went out citing session 0.
//
// And it succeeded: the host had the session it asked for and was told when it
// ended. A failure would reach a client as a second DISCONNECTED, seconds
// later, which it could take for the outcome of its next call.
func TestACallEndsWhenItsCrossedSessionHasComeAndGone(t *testing.T) {
	ez, eb, _ := newPair()
	z := newPatientStation(t, "TESTZ", ez, false) // TESTA < TESTZ: A's call wins

	done := make(chan error, 1)
	go func() { done <- z.sess.Connect("TESTA") }()
	readFrame(t, eb.inbox, wire.TypeConnect)

	hear(t, ez, &wire.Frame{Type: wire.TypeConnect, Src: "TESTA", Dst: "TESTZ", Session: 0x77})
	z.await(t, EventConnected, 2*time.Second)
	hear(t, ez, &wire.Frame{Type: wire.TypeDisc, Src: "TESTA", Dst: "TESTZ", Session: 0x77})
	z.await(t, EventDisconnected, 2*time.Second)

	if err := callReturns(t, done, 10*time.Second); err != nil {
		t.Errorf("the call returned %v; it reached TESTA, whose session has since ended", err)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeConnect {
			t.Errorf("the station called TESTA again (session %#x) after answering it instead", f.Session)
		}
	}
	if s, id := z.sess.State(), z.sess.SessionID(); s != StateIdle || id != 0 {
		t.Errorf("after the call the station is %s with session %#x, want idle with none", s, id)
	}
}

// The host goes while its call is in flight, and the call has already given
// way to the peer's crossed call, answered inbound. That is a session now,
// not a call attempt, and it ends the way a session ends: hostGone's
// Disconnect sends the DISC and tells the host. Abandoning the call used to
// drop it on the spot instead — no DISC, no disconnected event — leaving the
// peer connected to a station that had quietly left.
func TestAbandoningACallLeavesItsCrossedSessionToDisconnect(t *testing.T) {
	ez, eb, _ := newPair()
	z := newPatientStation(t, "TESTZ", ez, true) // TESTA < TESTZ: A's call wins

	done := make(chan error, 1)
	go func() { done <- z.sess.Connect("TESTA") }()
	readFrame(t, eb.inbox, wire.TypeConnect)

	hear(t, ez, &wire.Frame{Type: wire.TypeConnect, Src: "TESTA", Dst: "TESTZ", Session: 0x77})
	z.await(t, EventConnected, 2*time.Second)
	sentSince(eb.inbox) // the answer

	// What tnc's hostGone does, in its order.
	z.sess.SetListen(false)
	z.sess.AbandonCall()
	if z.sess.State() == StateConnected {
		if err := z.sess.Disconnect(); err != nil {
			t.Fatal(err)
		}
	}

	if err := callReturns(t, done, 2*time.Second); err != nil {
		t.Errorf("the call returned %v; its crossed call had come up with the station it called", err)
	}
	var disc bool
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeDisc && f.Session == 0x77 && wire.SameCall(f.Dst, "TESTA") {
			disc = true
		}
	}
	if !disc {
		t.Error("the session with TESTA ended without a DISC; TESTA is left connected to a station that has gone")
	}
	ev := z.await(t, EventDisconnected, 2*time.Second)
	if !wire.SameCall(ev.Peer, "TESTA") {
		t.Errorf("the host was told %q disconnected, want TESTA", ev.Peer)
	}
	if s := z.sess.State(); s != StateIdle {
		t.Errorf("after the host left the station is %s, want idle", s)
	}
}
