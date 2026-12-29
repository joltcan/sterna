package arq

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Data handed over in one session is never transmitted in another.
//
// A send that is waiting to retransmit dispatches what it hears, and what it
// hears can end the session and begin a new one before the wait is over. The
// station is then connected, and the retransmission, which is encoded again
// at each attempt for its acknowledgement, went out under the new session's
// identifier with the old session's sequence number and payload. A fresh
// session expects frame 1, so the far host was handed the old data as the
// first data of the new session. Both ways a session can be replaced inside
// one wait are here: the same station calling again under a new identifier,
// and the peer disconnecting with another station's call right behind it.
func TestDataOfOneSessionIsNeverSentInAnother(t *testing.T) {
	const fresh = 0x77770002
	for _, c := range []struct {
		name string
		// replaced puts the frames that replace the session in the station's
		// receiver, and names the station it is connected to afterwards.
		replaced func(t *testing.T, s *Session, near, far chan []byte, old uint32) string
	}{
		{"the peer calls again under a new identifier", func(t *testing.T, s *Session, near, far chan []byte, _ uint32) string {
			// As a restarted station calls: once, and again when it has been
			// told to and has waited (peerIsBack). What went out up to the
			// answer went out in a session that was still up.
			call := encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: fresh, Src: "W1AW", Dst: "N0CALL"})
			near <- call
			if q := nextOf(far, time.Second, wire.TypeConnAck); q == nil || q.Reason != wire.ReasonRetryLater {
				t.Fatalf("the first call drew %+v, want `retry later`", q)
			}
			waitUntil(t, "the question to be out", func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.peerCall.id == fresh
			})
			peerHadItsTime(s)
			near <- call
			if a := nextOf(far, time.Second, wire.TypeConnAck); a == nil || a.Reason != wire.ReasonNormal {
				t.Fatalf("the second call drew %+v, want it accepted", a)
			}
			return "W1AW"
		}},
		{"the peer disconnects and another station calls", func(t *testing.T, _ *Session, near, _ chan []byte, old uint32) string {
			near <- encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: old, Src: "W1AW", Dst: "N0CALL"})
			near <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: fresh, Src: "K1ABC", Dst: "N0CALL"})
			return "K1ABC"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			st, old := answeredBy(t, ea, ea.inbox, eb.inbox)

			sent := make(chan error, 1)
			go func() { sent <- st.sess.Send([]byte("data of the OLD session")) }()
			first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
			if first == nil {
				t.Fatal("no data")
			}
			if first.Session != old {
				t.Fatalf("the first attempt went out in session %#x, want %#x", first.Session, old)
			}
			// Inside the wait for the acknowledgement, which is 800 ms.
			time.Sleep(200 * time.Millisecond)
			peer := c.replaced(t, st.sess, ea.inbox, eb.inbox, old)

			// The send ends refused, as data with no session is, and well
			// before its retry budget would have.
			select {
			case err := <-sent:
				if !errors.Is(err, ErrNotConnected) {
					t.Errorf("the send returned %v, want ErrNotConnected", err)
				}
			case <-time.After(3 * time.Second):
				t.Error("the send was still going three seconds after its session was replaced")
			}
			// Nothing of it goes out again, under either identifier.
			for {
				f := nextOf(eb.inbox, 1500*time.Millisecond, wire.TypeData)
				if f == nil {
					break
				}
				t.Errorf("data went out after the session was replaced: session %#x seq %d payload %q",
					f.Session, f.Seq, f.Payload)
				if f.Session == fresh {
					t.Errorf("and it claims the new session: the far host is handed, as that session's "+
						"frame %d, data sent in session %#x", f.Seq, old)
					break
				}
			}
			// And the session that replaced it is not closed for the old
			// one's failure.
			if got := st.sess.State(); got != StateConnected {
				t.Fatalf("the new session did not survive the old session's send: state %v", got)
			}
			if got := st.sess.Peer(); got != peer {
				t.Errorf("connected to %q, want %q", got, peer)
			}
			if got := st.sess.SessionID(); got != fresh {
				t.Errorf("in session %#x, want %#x", got, fresh)
			}
			go func() { _ = st.sess.Send([]byte("data of the NEW session")) }()
			f := nextOf(eb.inbox, 3*time.Second, wire.TypeData)
			if f == nil {
				t.Fatal("a send in the new session produced no data")
			}
			if f.Session != fresh || f.Seq != 1 || string(f.Payload) != "data of the NEW session" {
				t.Errorf("the new session's first data is session %#x seq %d payload %q; "+
					"want session %#x seq 1 and the new payload", f.Session, f.Seq, f.Payload, uint32(fresh))
			}
		})
	}
}

// Nor in the next session under the same identifier. The calling station
// chooses the identifier, so a caller, or a recording of one, can close a
// session and open another under the number it had, inside one wait for an
// acknowledgement. Told apart by the number alone, the two were one session:
// the group went out again, as the first frames of a session that had never
// been handed it.
func TestDataIsNotSentInASessionThatReusesTheIdentifier(t *testing.T) {
	ea, eb, _ := newPair()
	st, id := answeredBy(t, ea, ea.inbox, eb.inbox)
	sent := make(chan error, 1)
	go func() { sent <- st.sess.Send([]byte("data of the OLD session")) }()
	if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
		t.Fatal("no data")
	}
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: id, Src: "W1AW", Dst: "N0CALL"})
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: id, Src: "W1AW", Dst: "N0CALL"})
	if err := callReturns(t, sent, 5*time.Second); !errors.Is(err, ErrNotConnected) {
		t.Errorf("the send returned %v, want ErrNotConnected", err)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeData {
			t.Errorf("data of the old session went out in the new one: seq %d payload %q", f.Seq, f.Payload)
		}
	}
	// The send ends with its session, which can be before the call behind the
	// DISC has been taken up.
	waitState(t, st.sess, StateConnected)
	if st.sess.State() != StateConnected || st.sess.SessionID() != id {
		t.Errorf("the new session did not survive the old one's send: %s in %#x", st.sess.State(), st.sess.SessionID())
	}
}

// The run of frames that say this station's replies go unheard belongs to the
// session it was counted in. Carried over, one repeated frame at the end of a
// session and one in the next stepped the ladder down for a peer that had
// heard every reply but one.
func TestTheCountOfUnheardRepliesEndsWithItsSession(t *testing.T) {
	ctx := context.Background()
	for _, next := range []string{"called", "calling"} {
		tx := newDGRadio()
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		cfg.AckTimeout, cfg.Retries = time.Millisecond, 0
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(true)
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeData, Session: 7, Seq: 0, Payload: []byte("x")}))
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
		if next == "called" {
			s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 8, Src: "SM0ABC", Dst: "W1AW"}))
		} else {
			_ = s.connect(ctx, "SM0ABC", nil, ctx)
		}
		if s.stale != 0 {
			t.Errorf("%s next: the new session starts with %d replies counted unheard", next, s.stale)
		}
	}
}

// Each of the three things that hold a send to its session, by itself: any one
// of them hides the lack of another in the tests above.
func TestASessionIsKnownByMoreThanItsIdentifier(t *testing.T) {
	const id = 0x1234
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	tx := newDGRadio()
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	ctx := context.Background()
	call := encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: id, Src: "N0CALL", Dst: "W1AW"})
	hangUp := encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: id, Src: "N0CALL", Dst: "W1AW"})
	s.handleIncoming(ctx, call)
	first := sessionRef{s.sessID, s.sessNo}
	if _, err := s.encodeIn(first, &wire.Frame{Type: wire.TypeData}); err != nil || !s.inSession(first) {
		t.Fatalf("the session just opened is not the one the station is in (%v)", err)
	}

	// A wait for a reply ends with the session it began in, and not at its
	// own deadline, which is an hour away here.
	waited := make(chan error, 1)
	go func() {
		_, err := s.awaitAny(ctx, time.Hour, wire.TypeAck)
		waited <- err
	}()
	tx.inbox <- hangUp
	tx.inbox <- call
	if err := callReturns(t, waited, 5*time.Second); !errors.Is(err, errSessionOver) {
		t.Errorf("the wait ended with %v, want that its session is over", err)
	}

	if s.State() != StateConnected {
		s.handleIncoming(ctx, <-tx.inbox) // the call, which the wait did not stay for
	}
	if s.State() != StateConnected || s.SessionID() != id {
		t.Fatalf("not in a second session under the same identifier: %s in %#x", s.State(), s.SessionID())
	}
	if s.inSession(first) {
		t.Error("the second session is taken for the first: they have the same identifier")
	}
	if _, err := s.encodeIn(first, &wire.Frame{Type: wire.TypeData}); !errors.Is(err, ErrNotConnected) {
		t.Errorf("a frame of the first session was encoded in the second (%v)", err)
	}
}
