package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A frame that bears the peer's callsign and does not cite the session is
// not the peer being there (L-5 of the 2026-12-28 security review).
//
// The backstop that gives a vanished peer up used to be put off by any frame
// whose source was the peer's callsign. A callsign is public and anybody can
// send under it, so a station that had never heard the session could hold a
// dead one open for as long as it liked, with one identification in the
// peer's name every few minutes: the station stayed connected to nobody,
// refusing every other caller busy. The session identifier is the one thing
// such a station does not have.
//
// Each frame here is one the station takes in every other respect, so only
// the session field can be what keeps it from counting; the same
// identification citing the session, last, shows that it is.
func TestOnlyAFrameCitingTheSessionSaysThePeerIsThere(t *testing.T) {
	const ours = 0x5ec2e700
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	tx := &recordingTx{}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", ours)
	// As a peer heard a while ago, so a frame that counts shows as a change.
	s.mu.Lock()
	s.lastHeard = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	before := lastHeardOf(s)
	ctx := context.Background()

	for _, c := range []struct {
		name string
		f    *wire.Frame
	}{
		{"an identification citing no session",
			&wire.Frame{Type: wire.TypeID, Src: "N0CALL", Payload: []byte("N0CALL")}},
		{"an identification citing another session",
			&wire.Frame{Type: wire.TypeID, Src: "N0CALL", Session: ours + 1, Payload: []byte("N0CALL")}},
		{"an identification addressed to this station",
			&wire.Frame{Type: wire.TypeID, Src: "N0CALL", Dst: "W1AW", Payload: []byte("N0CALL")}},
		{"a general call",
			&wire.Frame{Type: wire.TypeCQ, Src: "N0CALL", Dst: "CQ", Payload: []byte("NARROW")}},
		{"a DISC citing another session",
			&wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: ours + 1}},
		{"a CONNACK citing no session",
			&wire.Frame{Type: wire.TypeConnAck, Src: "N0CALL", Dst: "W1AW"}},
	} {
		s.handleIncoming(ctx, encoded(t, c.f))
		if after := lastHeardOf(s); !after.Equal(before) {
			t.Errorf("%s, bearing the peer's callsign, counted as hearing the peer: "+
				"a station that never heard the session can hold it open with the callsign alone", c.name)
		}
		if got := s.State(); got != StateConnected {
			t.Fatalf("%s ended the session (state %v)", c.name, got)
		}
	}

	// What an idle peer does send: its identification, citing the session.
	s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeID, Src: "N0CALL", Session: ours, Payload: []byte("N0CALL")}))
	if after := lastHeardOf(s); !after.After(before) {
		t.Fatal("the peer's identification citing the session did not count as hearing it; " +
			"an idle session would be dropped with both stations there")
	}
}

// A station in a session that makes a general call identifies with it, and
// that identification takes the place of the one its interval would have
// brought. It has to cite the session as that one does: an identification is
// all an idle station sends, and one citing no session tells the peer
// nothing, so a station calling CQ every few minutes would be given up as
// gone by a peer that hears every call.
func TestAGeneralCallInASessionIdentifiesCitingTheSession(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &recorder{Transceiver: ea}
	caller := newStation(t, "SM0ABC", tx, false)
	answerer := newStation(t, "W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	sess := caller.sess.SessionID()
	sent := len(tx.frames(t))
	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}
	var ids int
	for _, f := range tx.frames(t)[sent:] {
		switch f.Type {
		case wire.TypeID:
			ids++
			if f.Session != sess {
				t.Errorf("the identification sent with a general call in session %#x cited %#x", sess, f.Session)
			}
		case wire.TypeCQ:
			if f.Session != 0 {
				t.Errorf("the general call cited session %#x; it belongs to none", f.Session)
			}
		}
	}
	if ids != 1 {
		t.Fatalf("%d identifications went out with the general call, want 1", ids)
	}

	// Outside a session it cites none.
	if err := caller.sess.Disconnect(); err != nil {
		t.Fatal(err)
	}
	waitState(t, caller.sess, StateIdle)
	sent = len(tx.frames(t))
	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}
	for _, f := range tx.frames(t)[sent:] {
		if f.Session != 0 {
			t.Errorf("a %v sent with a general call outside any session cited %#x", f.Type, f.Session)
		}
	}
}
