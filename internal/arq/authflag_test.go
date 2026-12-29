package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// FlagAuth says an authentication trailer follows the payload, and only the
// suite selected for the session can tell where the payload ends. This
// version selects none, so a frame bearing the flag is dropped whole (L-3 of
// the 2026-12-28 security review; SPEC §10.5.2).
//
// It used to be acted on with the flag ignored, and the trailer came through
// as payload: a station handed its host octets nobody had sent as data. That
// is also what every released version 1 station would have gone on doing to
// the frames of a later version that does authenticate.
//
// Each frame is tried twice in the same state, once bearing the flag and once
// not, so the flag is the only thing that can have made the difference.
func TestAFrameBearingFlagAuthIsDroppedWhole(t *testing.T) {
	const ours = 0x5ec2e700
	trailer := "TRAILER-MAC-0123"
	// station is a connected, listening W1AW that is not running: what a
	// frame causes has happened by the time handleIncoming returns.
	station := func(t *testing.T, state State) (*Session, *recordingTx) {
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		tx := &recordingTx{}
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(true)
		if state == StateConnected {
			putIn(s, StateConnected, "N0CALL", ours)
			s.mu.Lock()
			s.lastHeard = time.Now().Add(-time.Minute)
			s.mu.Unlock()
		}
		return s, tx
	}
	sent := func(tx *recordingTx) int {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return len(tx.sent)
	}

	for _, c := range []struct {
		name  string
		state State
		f     wire.Frame
		// acted says the frame was acted on: something reached the host,
		// went on the air, or changed the session.
		acted func(s *Session, tx *recordingTx, evs []Event, before time.Time) bool
	}{
		{"DATA, polled", StateConnected,
			wire.Frame{Type: wire.TypeData, Session: ours, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("payload" + trailer)},
			func(s *Session, tx *recordingTx, evs []Event, _ time.Time) bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return len(evs) > 0 || sent(tx) > 0 || s.rxSeq != 0 || len(s.pending) != 0
			}},
		{"DISC", StateConnected,
			wire.Frame{Type: wire.TypeDisc, Session: ours, Src: "N0CALL", Dst: "W1AW", Payload: []byte(trailer)},
			func(s *Session, tx *recordingTx, _ []Event, _ time.Time) bool {
				return s.State() != StateConnected || sent(tx) > 0
			}},
		{"the peer's identification", StateConnected,
			wire.Frame{Type: wire.TypeID, Session: ours, Src: "N0CALL", Payload: []byte("N0CALL" + trailer)},
			func(s *Session, _ *recordingTx, _ []Event, before time.Time) bool {
				return !lastHeardOf(s).Equal(before)
			}},
		{"CONNECT", StateListening,
			wire.Frame{Type: wire.TypeConnect, Session: ours, Src: "N0CALL", Dst: "W1AW", Payload: []byte(trailer)},
			func(s *Session, tx *recordingTx, evs []Event, _ time.Time) bool {
				return s.State() == StateConnected || sent(tx) > 0 || len(evs) > 0
			}},
		{"a general call", StateListening,
			wire.Frame{Type: wire.TypeCQ, Src: "N0CALL", Dst: "CQ", Payload: []byte("NARROW")},
			func(_ *Session, _ *recordingTx, evs []Event, _ time.Time) bool { return len(evs) > 0 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()

			s, tx := station(t, c.state)
			before := lastHeardOf(s)
			marked := c.f
			marked.Flags |= wire.FlagAuth
			s.handleIncoming(ctx, encoded(t, &marked))
			if evs := drainEvents(s); c.acted(s, tx, evs, before) {
				t.Errorf("the frame bearing FlagAuth was acted on with no suite to read its trailer: "+
					"host events %+v, %d frame(s) transmitted, state %v", evs, sent(tx), s.State())
			}

			// The control: the same frame without the flag, in the same state.
			s, tx = station(t, c.state)
			before = lastHeardOf(s)
			plain := c.f
			s.handleIncoming(ctx, encoded(t, &plain))
			if evs := drainEvents(s); !c.acted(s, tx, evs, before) {
				t.Fatalf("the same frame without FlagAuth was not acted on either; the row shows nothing")
			}
		})
	}
}

// The other receive path. An acknowledgement goes straight from the wait for
// it to the sender and never through the dispatcher, so the rule has to hold
// there as well: an ACK bearing FlagAuth is not the answer to a poll. The far
// end answers the first poll with one and nothing else, and honestly from
// then on, so the frame has to go out a second time.
func TestAnAcknowledgementBearingFlagAuthConfirmsNothing(t *testing.T) {
	ea, eb, _ := newPair()
	caller, peer := callScripted(t, ea, eb, 1, 0)
	peer.onPoll = func(n int, _, honest *wire.Frame) []*wire.Frame {
		if n != 1 {
			return nil
		}
		marked := *honest
		marked.Flags |= wire.FlagAuth
		marked.Payload = []byte("TRAILER-MAC-0123")
		return []*wire.Frame{&marked}
	}
	if err := sendWithin(t, caller.sess, []byte("one frame"), 20*time.Second); err != nil {
		t.Fatalf("Send: %v; the far end answered the second poll honestly", err)
	}
	peer.mu.Lock()
	polls := peer.polls
	peer.mu.Unlock()
	if polls < 2 {
		t.Fatalf("the frame was polled %d time(s); want it sent again: the first poll was answered "+
			"only by an ACK bearing FlagAuth, which a station with no suite cannot read", polls)
	}
}
