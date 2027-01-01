package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The peer-gone backstop measures silence from the moment a session opens,
// whichever way it opened (M-1 of the 2026-12-28 security review).
//
// It used to measure from the last frame heard while connected, and opening a
// session was not one. A station started a moment ago had heard none, and the
// backstop does nothing until it has: one CONNECT under any callsign, and
// silence after it, held a listening station connected, refusing every other
// caller busy and identifying every interval, until its host hung up. A
// station with no host attached listens too. And a station that had been in
// a session before kept that session's last frame as its clock, so a session
// opened later than the backstop's limit after it was dropped as gone at the
// next tick, before its peer had been obliged to send anything.
func TestTheBackstopCountsFromWhereASessionOpens(t *testing.T) {
	// longAgo is further back than the backstop waits: the last frame of a
	// session that ended before this one opened.
	longAgo := func(s *Session) time.Time { return time.Now().Add(-2 * s.peerGoneAfter()) }
	setLastHeard := func(s *Session, at time.Time) {
		s.mu.Lock()
		s.lastHeard = at
		s.mu.Unlock()
	}

	cases := []struct {
		name string
		// before is what the station last heard in a session before this
		// one: nothing at all, or a frame long ago.
		before func(*Session) time.Time
		// open brings a session up on the station at ea and returns it.
		open func(t *testing.T, ea, eb *endpoint, before func(*Session) time.Time) *station
	}{
		{"answered, never in a session before", func(*Session) time.Time { return time.Time{} }, answersACall},
		{"answered, long after the last session", longAgo, answersACall},
		{"called, long after the last session", longAgo, func(t *testing.T, ea, eb *endpoint, before func(*Session) time.Time) *station {
			st := newStation(t, "W1AW", ea, false)
			setLastHeard(st.sess, before(st.sess))
			done := make(chan error, 1)
			go func() { done <- st.sess.Connect("N0CALL") }()
			call := readFrame(t, eb.inbox, wire.TypeConnect)
			hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "N0CALL", Dst: "W1AW", Session: call.Session})
			if err := callReturns(t, done, 5*time.Second); err != nil {
				t.Fatalf("connect: %v", err)
			}
			return st
		}},
		{"lost a crossed call, long after the last session", longAgo, func(t *testing.T, ea, eb *endpoint, before func(*Session) time.Time) *station {
			// W1AW sorts after N0CALL, so its own call gives way and it
			// answers the one that crossed it.
			st := newPatientStation(t, "W1AW", ea, false)
			setLastHeard(st.sess, before(st.sess))
			done := make(chan error, 1)
			go func() { done <- st.sess.Connect("N0CALL") }()
			readFrame(t, eb.inbox, wire.TypeConnect)
			hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x22222222})
			if err := callReturns(t, done, 5*time.Second); err != nil {
				t.Fatalf("connect: %v", err)
			}
			return st
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			began := time.Now()
			st := c.open(t, ea, eb, c.before)
			waitState(t, st.sess, StateConnected)

			opened := lastHeardOf(st.sess)
			if opened.Before(began) {
				t.Fatalf("the session opened with the backstop's clock at %v (zero: %v), from before the session: "+
					"a clock at zero is never compared, and an old one belongs to another session",
					opened, opened.IsZero())
			}
			// The first tick of the new session: nothing is owed yet.
			st.sess.dropIfPeerHasGone(context.Background())
			if st.sess.State() != StateConnected {
				t.Fatal("a session opened a moment ago was dropped as a peer gone for three identification intervals")
			}
			// And the tick after the limit has passed with nothing heard.
			setLastHeard(st.sess, opened.Add(-st.sess.peerGoneAfter()))
			st.sess.dropIfPeerHasGone(context.Background())
			if st.sess.State() == StateConnected {
				t.Fatal("still connected after the backstop's whole wait with nothing heard")
			}
		})
	}
}

// answersACall is a listening station that takes one CONNECT and hears
// nothing after it.
func answersACall(t *testing.T, ea, _ *endpoint, before func(*Session) time.Time) *station {
	t.Helper()
	st := newStation(t, "W1AW", ea, true)
	st.sess.mu.Lock()
	st.sess.lastHeard = before(st.sess)
	st.sess.mu.Unlock()
	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x11111111})
	return st
}
