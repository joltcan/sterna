package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A refusal tells the caller nothing about the session the refusing station
// is in (H-1 of the 2026-12-28 security review).
//
// Every CONNACK used to be stamped with the station's current session, the
// refusals too, and so was the identification sent with one. Session frames
// are taken on the identifier alone, and so is a DISC. So a station that had
// heard nothing of a session sent one CONNECT, under any callsign, to either
// end of it, read the identifier out of the "busy" it drew, and could then
// have its own data delivered to that station's host as the peer's, put a
// frame of its own in place of one of the peer's, end the session, or answer
// a call in flight as the station called.
//
// A refusal now cites the identifier of the CONNECT it refuses, which the
// caller chose, and the identification with it cites none. Whatever the
// refusing station is in the middle of, nothing it sends for a stranger's
// call carries the identifier it holds.
func TestARefusalCitesTheCallItRefusesAndNothingOfOurs(t *testing.T) {
	const live, proposed = 0x5ec2e700, 0x0badbad0
	malformed := []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}
	for _, c := range []struct {
		name   string
		listen bool
		set    func(*Session)
		call   wire.Frame
		want   wire.Reason
	}{
		{"in a session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", live) },
			wire.Frame{Session: proposed}, wire.ReasonBusy},
		{"in a session, not listening", false, func(s *Session) { putIn(s, StateConnected, "N0CALL", live) },
			wire.Frame{Session: proposed}, wire.ReasonBusy},
		{"making a call", true, func(s *Session) { putIn(s, StateConnecting, "SM0ABC", live) },
			wire.Frame{Session: proposed}, wire.ReasonBusy},
		{"closing a session", true, func(s *Session) { putIn(s, StateDisconnecting, "N0CALL", live) },
			wire.Frame{Session: proposed}, wire.ReasonBusy},
		{"in a session, a call with a route that cannot be read", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", live) },
			wire.Frame{Session: proposed, Extensions: malformed}, wire.ReasonProtocolError},
		{"making a call, a call with a route that cannot be read", true, func(s *Session) { putIn(s, StateConnecting, "SM0ABC", live) },
			wire.Frame{Session: proposed, Extensions: malformed}, wire.ReasonProtocolError},
		{"idle, not listening", false, nil,
			wire.Frame{Session: proposed}, wire.ReasonNotAccepting},
		{"listening, a call citing no session", true, nil,
			wire.Frame{Session: 0}, wire.ReasonProtocolError},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			tx := &recordingTx{}
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			s.SetListen(c.listen)
			if c.set != nil {
				c.set(s)
			}
			call := c.call
			call.Type, call.Src, call.Dst = wire.TypeConnect, "K9EVIL", "W1AW"
			// Not run: the refusal has gone out when this returns.
			s.handleIncoming(context.Background(), encoded(t, &call))

			tx.mu.Lock()
			sent := append([][]byte(nil), tx.sent...)
			tx.mu.Unlock()
			var refusals, ids int
			for _, raw := range sent {
				f, err := wire.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				if c.set != nil && f.Session == live {
					t.Errorf("the %v sent for a stranger's call cites %#x, the identifier this station holds", f.Type, f.Session)
				}
				switch f.Type {
				case wire.TypeConnAck:
					refusals++
					if f.Reason != c.want {
						t.Errorf("refused %v, want %v", f.Reason, c.want)
					}
					if f.Session != call.Session {
						t.Errorf("the refusal cites %#x, want %#x, the identifier of the call it refuses", f.Session, call.Session)
					}
				case wire.TypeID:
					ids++
					if f.Session != 0 {
						t.Errorf("the identification sent with the refusal cites %#x, want none", f.Session)
					}
				default:
					t.Errorf("a %v went out for a stranger's call", f.Type)
				}
			}
			if refusals != 1 || ids != 1 {
				t.Fatalf("the call drew %d refusal(s) and %d identification(s), want one of each", refusals, ids)
			}
		})
	}
}

// What the leak was for. A station that has heard nothing of a session calls
// one end of it, and then cites whatever the answer cited: in a DATA frame,
// and in a DISC. Neither is acted on. The peer's own next frame, citing the
// session, is delivered and acknowledged, which is what says the two before
// it were dropped and not merely slow.
func TestAStrangerLearnsNoSessionFromBeingRefused(t *testing.T) {
	const live = 0x5ec2e700
	ea, eb, _ := newPair()
	answerer := newStationWindow(t, "W1AW", eb, true, 4)
	hear(t, eb, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: live})
	waitState(t, answerer.sess, StateConnected)
	// The acceptance and the identification that goes with it, which is the
	// session's own and cites it: the stranger was not listening then.
	readFrame(t, ea.inbox, wire.TypeConnAck)
	readFrame(t, ea.inbox, wire.TypeID)

	hear(t, eb, &wire.Frame{Type: wire.TypeConnect, Src: "K9EVIL", Dst: "W1AW", Session: 0x0badbad0})
	// Everything W1AW sends for the call: the refusal and its identification.
	var cited []uint32
	for refused, identified := false, false; !refused || !identified; {
		var f *wire.Frame
		select {
		case raw := <-ea.inbox:
			var err error
			if f, err = wire.Decode(raw); err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("the stranger's call was not answered and identified (refused %v, identified %v)", refused, identified)
		}
		cited = append(cited, f.Session)
		switch f.Type {
		case wire.TypeConnAck:
			refused = true
			if f.Reason != wire.ReasonBusy {
				t.Fatalf("the stranger's call was answered %v, want busy", f.Reason)
			}
		case wire.TypeID:
			identified = true
		}
	}
	for _, sess := range cited {
		if sess == live {
			t.Errorf("a frame sent for the stranger's call cites the live session %#x", sess)
		}
		hear(t, eb, &wire.Frame{Type: wire.TypeData, Session: sess, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("not from N0CALL")})
		hear(t, eb, &wire.Frame{Type: wire.TypeDisc, Src: "K9EVIL", Dst: "W1AW", Session: sess})
	}

	hear(t, eb, &wire.Frame{Type: wire.TypeData, Session: live, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("from N0CALL")})
	if ev := answerer.await(t, EventData, 3*time.Second); string(ev.Data) != "from N0CALL" {
		t.Fatalf("the host was given %q as data from %s: a station that had heard nothing of session %#x "+
			"read it from a refusal", ev.Data, ev.Peer, live)
	}
	if ack := readFrame(t, ea.inbox, wire.TypeAck); ack.Session != live || ack.Ack != 1 {
		t.Fatalf("the peer's frame drew an ACK of %d in session %#x, want 1 in %#x", ack.Ack, ack.Session, live)
	}
	if got := answerer.sess.State(); got != StateConnected {
		t.Fatalf("state is %v: the stranger ended the session", got)
	}
}

// The same from a station that is calling. The call's identifier is the one
// thing an answer has to cite to be taken, and a stranger used to be told it
// for the asking: it called the calling station, was refused busy with the
// identifier of the call in flight, and answered that call as the station
// called.
func TestAStrangerCannotAnswerACallItNeverHeard(t *testing.T) {
	ea, eb, _ := newPair() // SM0ABC never answers
	w := newPatientStation(t, "W1AW", ea, true)
	done := make(chan error, 1)
	go func() { done <- w.sess.Connect("SM0ABC") }()
	call := readFrame(t, eb.inbox, wire.TypeConnect)

	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "K9EVIL", Dst: "W1AW", Session: 0x33})
	refusal := readFrame(t, eb.inbox, wire.TypeConnAck)
	if refusal.Reason != wire.ReasonBusy {
		t.Fatalf("the stranger's call was answered %v, want busy", refusal.Reason)
	}
	if refusal.Session == call.Session {
		t.Errorf("the refusal cites %#x, the identifier of the call in flight", refusal.Session)
	}
	hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "K9EVIL", Dst: "W1AW", Session: refusal.Session})
	// The call goes on to the end of its budget with nobody answering it.
	err := callReturns(t, done, 30*time.Second)
	if err == nil {
		t.Fatalf("Connect(\"SM0ABC\") returned nil, connected to %q: a station that never heard the call "+
			"answered it with what a refusal told it", w.sess.Peer())
	}
	if got := w.sess.State(); got == StateConnected {
		t.Fatalf("the call failed (%v) and the station is connected to %q", err, w.sess.Peer())
	}
}

// An identification that cites no session is not the session's. A connected
// station owes its peer an identification citing the session once an
// interval, and that frame is all an idle session lives on (heard). Two
// things a stranger can draw from a connected station carry an
// identification that cites none: the refusal of a call, and the answer to a
// DISC repeated for the session before this one. Neither may count as the
// interval's: if it did, a station calling a connected one every few
// minutes, or playing an old DISC at it, would keep it from ever sending the
// identification its peer is listening for, and the peer would give the
// session up with both stations in it.
func TestAnIdentificationCitingNoSessionDoesNotStandInForTheSessions(t *testing.T) {
	const live, before = 0x5ec2e700, 0x11111111
	for _, c := range []struct {
		name string
		f    *wire.Frame
		want wire.Type // what the frame draws, beside the identification
	}{
		{"with the refusal of a call",
			&wire.Frame{Type: wire.TypeConnect, Src: "K9EVIL", Dst: "W1AW", Session: 0x33}, wire.TypeConnAck},
		{"with the answer to a DISC repeated for the last session",
			&wire.Frame{Type: wire.TypeDisc, Src: "SM0OLD", Dst: "W1AW", Session: before}, wire.TypeDiscAck},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			tx := &recordingTx{}
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", live)
			// The interval ran out a moment ago; the next tick identifies.
			s.mu.Lock()
			s.lastID = before
			s.lastIDAt = time.Now().Add(-cfg.IDInterval)
			s.mu.Unlock()
			ctx := context.Background()

			s.handleIncoming(ctx, encoded(t, c.f))
			if n := tx.countType(c.want); n != 1 {
				t.Fatalf("the frame drew %d %v, want one", n, c.want)
			}
			tx.mu.Lock()
			sent := append([][]byte(nil), tx.sent...)
			tx.mu.Unlock()
			for _, raw := range sent {
				if f, err := wire.Decode(raw); err != nil || f.Session == live {
					t.Fatalf("a frame drawn by a stranger cites the live session, or does not decode: %+v (%v)", f, err)
				}
			}

			s.maybeIdentify(ctx) // the tick
			tx.mu.Lock()
			after := append([][]byte(nil), tx.sent[len(sent):]...)
			tx.mu.Unlock()
			if len(after) != 1 {
				t.Fatalf("the tick sent %d frame(s), want the session's identification: "+
					"the one sent %s, which cites no session, was taken for it", len(after), c.name)
			}
			if f, err := wire.Decode(after[0]); err != nil || f.Type != wire.TypeID || f.Session != live {
				t.Fatalf("the tick sent %+v (%v), want an identification citing %#x", f, err, live)
			}
		})
	}
}
