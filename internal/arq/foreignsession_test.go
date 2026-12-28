package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A session frame names nobody. DATA, ACK and SREJ carry no callsigns, so the
// session identifier is the whole of their address, and a station acts on one
// only when it cites the session it is in (SPEC §30.3: "Session frames citing
// any other identifier — including 0 — MUST be ignored"). Two pairs
// working the same frequency is an ordinary evening, and nothing else stands
// between one pair's data and the other pair's host: with the comparison gone
// a connected station files a stranger's DATA into its own receive stream,
// delivers it, and acknowledges it, and "a delivered frame is one that was
// actually sent" is false at the receiving end.
//
// Every frame here is one the station would take in every other respect: the
// next sequence number in order, an Ack of nothing, no route. So the session
// is the only thing that can refuse it, and the same frame citing the right
// one, last, shows that it is.
func TestADataFrameCitingAnotherSessionIsIgnored(t *testing.T) {
	const ours = 0x11
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	tx := &recordingTx{}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", ours)
	// As a peer heard a moment ago, so a frame that moved the liveness clock
	// shows as a change and not as the first setting of it.
	s.mu.Lock()
	s.lastHeard = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	before := lastHeardOf(s)

	data := func(sess uint32) []byte {
		return encoded(t, &wire.Frame{Type: wire.TypeData, Version: wire.Version,
			Session: sess, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("another pair's traffic")})
	}
	// Not run: handleIncoming returns when everything it would transmit has
	// been, so "nothing went out" is read, not waited for.
	ctx := context.Background()
	// The last three agree with ours in the low octets and differ above
	// them: the identifier is 32 bits and all of them are the address, so a
	// comparison of part of it lets the other pair in once in 256, or once
	// in 65536, of the evenings two pairs share a frequency.
	for _, foreign := range []uint32{ours + 1, 0, ours << 8, ^uint32(ours),
		ours | 0x100, ours | 1<<16, ours | 1<<31} {
		s.handleIncoming(ctx, data(foreign))

		if evs := drainEvents(s); len(evs) != 0 {
			t.Fatalf("a DATA frame citing session %#x reached the host of a station in session %#x: %+v",
				foreign, ours, evs)
		}
		tx.mu.Lock()
		sent := len(tx.sent)
		tx.mu.Unlock()
		if sent != 0 {
			t.Fatalf("a station in session %#x keyed %d frame(s) for a poll citing session %#x; "+
				"it acknowledged another pair's data", ours, sent, foreign)
		}
		s.mu.Lock()
		rx, held := s.rxSeq, len(s.pending)
		s.mu.Unlock()
		if rx != 0 || held != 0 {
			t.Fatalf("a DATA frame citing session %#x moved the receive window of session %#x: "+
				"delivery point %d, %d held", foreign, ours, rx, held)
		}
		if after := lastHeardOf(s); !after.Equal(before) {
			t.Fatalf("a DATA frame citing session %#x counted as hearing the peer of session %#x; "+
				"another pair's traffic would hold a dead session open", foreign, ours)
		}
	}

	// The same frame in our session is delivered and acknowledged: nothing
	// but the identifier refused the ones above.
	s.handleIncoming(ctx, data(ours))
	evs := drainEvents(s)
	if len(evs) != 1 || evs[0].Kind != EventData || string(evs[0].Data) != "another pair's traffic" {
		t.Fatalf("the frame citing our own session gave the host %+v; want its payload, once", evs)
	}
	if n := tx.countType(wire.TypeAck); n != 1 {
		t.Fatalf("the poll citing our own session drew %d ACK(s); want 1", n)
	}
}

// The sending end of the same rule. An ACK or a SREJ from the other pair,
// numbered as this station's own receiver would number it, must not be taken
// as the answer to a poll: Send would return with the host told its data had
// arrived, on the word of a station that never heard it.
//
// The far end here answers the first poll only as another session's receiver
// would, and with the form citing no session at all, and holds its own reply
// back. So the poll is unanswered, and the frame goes out again; a station
// that believed any of these replies would have finished after one poll.
func TestAnAcknowledgementCitingAnotherSessionConfirmsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func(honest *wire.Frame) *wire.Frame
	}{
		{"an ACK of another session", func(h *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeAck, Version: 1, Session: h.Session + 1, Ack: h.Ack}
		}},
		{"an ACK citing no session", func(h *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeAck, Version: 1, Session: 0, Ack: h.Ack}
		}},
		// The same in every bit but the top one: the whole identifier is
		// compared, not its low end.
		{"an ACK of a session one high bit away", func(h *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeAck, Version: 1, Session: h.Session ^ 1<<31, Ack: h.Ack}
		}},
		{"a SREJ of another session", func(h *wire.Frame) *wire.Frame {
			// Nothing missing below the frame it confirms: the delivery
			// point is the poll itself and the bitmap names no hole.
			return &wire.Frame{Type: wire.TypeSREJ, Version: 1, Session: h.Session + 1, Ack: h.Ack, Payload: []byte{0}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			caller, peer := callScripted(t, ea, eb, 1, 0)
			peer.onPoll = func(n int, _, honest *wire.Frame) []*wire.Frame {
				if n != 1 {
					return nil // honestly from here on
				}
				return []*wire.Frame{tc.reply(honest)}
			}
			if err := sendWithin(t, caller.sess, []byte("one frame"), 20*time.Second); err != nil {
				t.Fatalf("Send: %v; the far end answered the second poll honestly", err)
			}
			peer.mu.Lock()
			polls := peer.polls
			peer.mu.Unlock()
			// At least twice, and not exactly: on a loaded machine the
			// honest answer to the second poll can come after its timeout,
			// and a third poll is then the protocol working.
			if polls < 2 {
				t.Fatalf("the frame was polled %d time(s); want it sent again: the first poll was answered "+
					"only by %s, which confirms nothing in this session", polls, tc.name)
			}
			if got := caller.sess.State(); got != StateConnected {
				t.Fatalf("state is %v after a reply meant for another pair; it must cost a retransmission, not the session", got)
			}
		})
	}
}
