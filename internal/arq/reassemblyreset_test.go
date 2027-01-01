package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// The reassembly buffer must not survive the sequence space it is keyed by.
//
// This is the same trap as TestAnAcknowledgementFromTheLastSessionCannotConfirmThisOne,
// one field over, and with a worse ending. Sequence numbers restart at zero
// every session. pending is keyed by them, and sendAckOrSREJ sizes its
// selective-reject bitmap from the highest key it holds against the current
// rxSeq. One entry left over from a session that had got as far as 60000 asks
// the next session for a bitmap of 60002 bits: seven and a half kilobytes,
// which either fails to encode or sails past what the modem will carry -- and
// the modem's limit is 448 bytes on the profile this ships for.
//
// Either way NO acknowledgement is transmitted, nothing removes the offending
// entry, and it does this to every polled frame for the life of the session.
// The station decodes everything perfectly and answers nothing, which is
// indistinguishable from a dead transmitter and was invisible in a log until
// the error at the call site stopped being discarded.
func TestAStaleReassemblyEntryCannotSilenceTheNextSession(t *testing.T) {
	// Far enough into a session for the bitmap arithmetic to be ruinous, which
	// is the whole point: a long transfer is what earns a high rxSeq.
	const wasAt = 60000

	t.Run("a fresh inbound session answers a poll", func(t *testing.T) {
		ea, eb, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)
		s.SetListen(true)

		s.mu.Lock()
		s.state, s.peer, s.sessID, s.rxSeq = StateConnected, "W1AW", 1, wasAt
		s.mu.Unlock()

		// One frame out of order leaves a hole, which is what pending is for.
		s.dispatch(context.Background(), &wire.Frame{
			Type: wire.TypeData, Session: 1, Seq: wasAt + 2, Payload: []byte("x")})
		s.mu.Lock()
		staged := len(s.pending)
		s.mu.Unlock()
		if staged == 0 {
			t.Fatal("nothing was staged out of order, so this test is not measuring what it claims")
		}

		// The session restarts because the peer has, and calls us.
		peerSilent(s)
		s.dispatch(context.Background(), &wire.Frame{
			Type: wire.TypeConnect, Src: "W1AW", Dst: "N0CALL", Session: 7})
		transmitted(eb)

		s.dispatch(context.Background(), &wire.Frame{
			Type: wire.TypeData, Session: 7, Seq: 0, Flags: wire.FlagPoll, Payload: []byte("y")})

		sent := transmitted(eb)
		if len(sent) == 0 {
			t.Fatal("a polled frame in a brand-new session drew no acknowledgement at all: " +
				"the reply was sized against the previous session's sequence numbers")
		}
		f, err := wire.Decode(sent[0])
		if err != nil {
			t.Fatalf("decoding the reply: %v", err)
		}
		if f.Type != wire.TypeAck {
			t.Errorf("the first acknowledgement of a new session was %v carrying a "+
				"%d-byte bitmap, not a plain acknowledgement: it is describing holes "+
				"in a sequence space that no longer exists", f.Type, len(f.Payload))
		}
		if f.Ack != 0 {
			t.Errorf("acknowledged frame %d in a session whose first frame is 0", f.Ack)
		}
	})

	t.Run("ending a session clears it", func(t *testing.T) {
		ea, _, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)

		s.mu.Lock()
		s.state, s.peer, s.sessID, s.rxSeq = StateConnected, "W1AW", 1, wasAt
		s.mu.Unlock()

		s.dispatch(context.Background(), &wire.Frame{
			Type: wire.TypeData, Session: 1, Seq: wasAt + 2, Payload: []byte("x")})
		s.finishSession("W1AW")

		s.mu.Lock()
		left := len(s.pending)
		s.mu.Unlock()
		if left != 0 {
			t.Errorf("%d frame(s) of a finished session's reassembly buffer outlived it; "+
				"the next session's acknowledgements are sized against those keys", left)
		}
	})
}

// transmitted takes everything the session has put on the air so far. An
// endpoint's Send delivers into its peer's inbox, so this reads the far side.
func transmitted(e *endpoint) [][]byte {
	var out [][]byte
	for {
		select {
		case raw := <-e.inbox:
			out = append(out, raw)
		default:
			return out
		}
	}
}
