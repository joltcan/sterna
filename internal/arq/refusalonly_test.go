package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// A CONNECT whose route cannot be read is refused as a protocol error, direct,
// and that is all that happens to it. TestARefusalCarriesTheCallersRouteNotOurs
// reads the refusal off the air and stops reading, so with the return after it
// taken out, and the handler carrying on into the ordinary answer, everything
// passed: a listening station would refuse the call and then accept it, and
// tell its host a session was up with a caller it had just turned away.
//
// The station is not run, so everything the call caused is there to be read
// when handleIncoming returns.
func TestACallWithAnUnreadableRouteIsRefusedAndNothingMore(t *testing.T) {
	for _, c := range []struct {
		name   string
		listen bool
		set    func(*Session)
		state  State
		sess   uint32
	}{
		{"listening", true, nil, StateListening, 0},
		{"idle", false, nil, StateIdle, 0},
		{"in a session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11) }, StateConnected, 0x11},
		{"calling", true, func(s *Session) { putIn(s, StateConnecting, "N0CALL", 0x22) }, StateConnecting, 0x22},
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
			s.handleIncoming(context.Background(), encoded(t, &wire.Frame{
				Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33,
				Extensions: []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}}))

			tx.mu.Lock()
			sent := append([][]byte(nil), tx.sent...)
			tx.mu.Unlock()
			var acks, ids int
			for _, raw := range sent {
				f, err := wire.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				switch f.Type {
				case wire.TypeConnAck:
					acks++
					if f.Reason != wire.ReasonProtocolError || !wire.SameCall(f.Dst, "K9XYZ") {
						t.Errorf("answered with a CONNACK to %q, reason %v; want a protocol error to K9XYZ", f.Dst, f.Reason)
					}
					if _, routed, _ := wire.PathOf(f); routed {
						t.Error("the refusal carries a route; there was none to turn around")
					}
				case wire.TypeID:
					ids++
				}
			}
			if acks != 1 || ids != 1 || len(sent) != 2 {
				t.Fatalf("transmitted %v; want the one refusal and its identification", decodeAll(t, sent))
			}
			if got := s.State(); got != c.state {
				t.Errorf("state is %v; a refused call leaves the station %v, as it was", got, c.state)
			}
			if got := s.SessionID(); got != c.sess {
				t.Errorf("session %#x; the refused call cited 0x33 and the station held %#x", got, c.sess)
			}
			if evs := drainEvents(s); len(evs) != 0 {
				t.Errorf("the host was told %+v about a call that was refused", evs)
			}
		})
	}
}

// hostGone calls AbandonCall on every host disconnect, whether or not a call
// is in flight, and the test of that only shows it does not panic. What it
// must also not do is reach forward: the next call belongs to the next host,
// and an abandonment made before it was asked for is not an abandonment of
// it. So also for a station that has made a call before, which is the one
// holding something for a stray AbandonCall to cancel.
func TestAnAbandonmentWithNoCallInFlightDoesNotAbandonTheNextCall(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	_ = newStation(t, "W1AW", eb, true)

	// live reads what the next call will run under. A call finds out that it
	// was abandoned from another goroutine, a moment later, so a call that
	// gets through says less than this does.
	live := func(when string) {
		t.Helper()
		caller.sess.mu.Lock()
		next := caller.sess.abandon
		caller.sess.mu.Unlock()
		if next != nil && next.Err() != nil {
			t.Fatalf("%s, the next call is already abandoned: %v", when, next.Err())
		}
	}
	caller.sess.AbandonCall()
	caller.sess.AbandonCall()
	live("after two abandonments with no call ever made")
	for round := 1; round <= 3; round++ {
		if err := caller.sess.Connect("W1AW"); err != nil {
			t.Fatalf("call %d, made after an AbandonCall with nothing in flight: %v", round, err)
		}
		if err := caller.sess.Disconnect(); err != nil {
			t.Fatalf("disconnect %d: %v", round, err)
		}
		caller.sess.AbandonCall()
		live("after an abandonment that followed a finished call")
	}
}
