package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// waitKeyups waits until tx has made n transmissions.
func waitKeyups(t *testing.T, tx *keyupEndpoint, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(tx.transmissions()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %v had gone out after 5 s, want %d transmissions", tx.transmissions(), n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A call nobody answers ends on an identified transmission: its last CONNECT
// goes out as its first does, the identification ahead of it in the same
// keyup, and the CONNECTs between go alone.
//
// Only the first attempt identified. A call that drew no answer then ended on
// a run of CONNECTs, which name the caller in a header and identify nobody,
// and nothing followed them: the station went back to idle, where no timer
// identifies. With the ID in the last attempt's own keyup the exchange ends
// identified and no transmission is added.
func TestAnUnansweredCallIdentifiesWithItsLastConnect(t *testing.T) {
	ea, _, _ := newPair() // nobody answers: every attempt goes out
	tx := newKeyupEndpoint(t, ea)
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.Connect("W1AW"); err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	id, connect := wire.TypeID, wire.TypeConnect
	want := [][]wire.Type{{id, connect}, {connect}, {connect}, {connect}, {id, connect}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the unanswered call went out as %v, want %v: the last attempt identifies as the first does", got, want)
	}
}

// A call that ends before its last attempt, with a CONNECT gone out since it
// identified, identifies once on the way out; one that has sent nothing since
// its identification adds nothing.
//
// The host that asked for the call can leave, and the called station can
// refuse, after any attempt. Either ended the exchange on a bare CONNECT.
func TestACallThatEndsOnABareConnectIdentifiesOnTheWayOut(t *testing.T) {
	id, connect := wire.TypeID, wire.TypeConnect
	refusal := func(t *testing.T, ea *endpoint, _ *Session) {
		hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "SM0ABC", Reason: wire.ReasonBusy})
	}
	abandon := func(_ *testing.T, _ *endpoint, s *Session) { s.AbandonCall() }
	for _, c := range []struct {
		name  string
		after int // transmissions made before the call is ended
		end   func(*testing.T, *endpoint, *Session)
		want  [][]wire.Type
	}{
		{"abandoned after a retry", 2, abandon, [][]wire.Type{{id, connect}, {connect}, {id}}},
		{"refused after a retry", 2, refusal, [][]wire.Type{{id, connect}, {connect}, {id}}},
		{"abandoned after the first attempt", 1, abandon, [][]wire.Type{{id, connect}}},
		{"refused after the first attempt", 1, refusal, [][]wire.Type{{id, connect}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx := newKeyupEndpoint(t, ea)
			tx.refuseDone = true // as the radio: nothing is keyed on a context already done
			cfg := DefaultConfig()
			cfg.MyCall = "SM0ABC"
			cfg.AckTimeout = 400 * time.Millisecond
			cfg.Retries = 4
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { _ = s.Run(ctx) }()

			done := make(chan error, 1)
			go func() { done <- s.Connect("W1AW") }()
			waitKeyups(t, tx, c.after)
			c.end(t, ea, s)
			if err := callReturns(t, done, 3*time.Second); err == nil {
				t.Fatal("a call that was abandoned or refused succeeded")
			}
			if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("the call went out as %v, want %v", got, c.want)
			}
			if st := s.State(); st != StateIdle {
				t.Errorf("the station was left %s, not idle", st)
			}
		})
	}
}

// The DISCACK that answers a repeated DISC for the session just closed
// identifies as the first one did: the identification ahead of it, in the
// same keyup.
//
// The first answer carried the identification that ended the communication.
// The repeat is one more transmission after it, from a station that is idle
// by then and identifies on no timer, so sent bare it was the station's last
// word and named nobody.
func TestARepeatedDiscIsAnsweredWithAnIdentification(t *testing.T) {
	ea, eb, _ := newPair()
	tx := newKeyupEndpoint(t, ea)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	disc := func() *wire.Frame {
		return &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11}
	}
	s.dispatch(context.Background(), disc())
	s.dispatch(context.Background(), disc())

	id, discack := wire.TypeID, wire.TypeDiscAck
	want := [][]wire.Type{{id, discack}, {id, discack}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the DISC and its repeat were answered %v, want %v", got, want)
	}
	heard := sentSince(eb.inbox)
	if len(heard) != 4 {
		t.Fatalf("the peer heard %d frames, want 4", len(heard))
	}
	if again := heard[2]; again.Src != "W1AW" || string(again.Payload) != "W1AW" || again.Dst != "" {
		t.Errorf("the repeat's identification came from %q naming %q to %q, want W1AW to nobody",
			again.Src, again.Payload, again.Dst)
	}
	if again := heard[3]; again.Session != 0 {
		t.Errorf("the repeated DISCACK cites session %#x, want 0 (SPEC 30.10.1)", again.Session)
	}
	s.mu.Lock()
	owed := s.txSinceID
	s.mu.Unlock()
	if owed {
		t.Error("the station still owes an identification after its last transmission")
	}
}
