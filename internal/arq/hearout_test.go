package arq

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// sensingEndpoint is an endpoint that also says whether the channel is busy,
// as internal/radio does, and is told so by the test.
type sensingEndpoint struct {
	*endpoint
	busy atomic.Bool
}

func (e *sensingEndpoint) Busy() bool { return e.busy.Load() }

// answeredBy starts a station on tx and has it answer a call from W1AW made by
// the test itself, which is the far end from here on: it reads what the
// station transmits from far and puts its own frames in near. Bit 1 of the
// session identifier is clear, so the station that answered draws its backoff
// late before its first retransmission (retryBackoff): with the 800 ms
// timeout here, 300 to 400 ms after the timeout, which is the window these
// tests work in.
func answeredBy(t *testing.T, tx Transceiver, near, far chan []byte) (*station, uint32) {
	t.Helper()
	const session = 0x5EBA0001
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 800 * time.Millisecond
	cfg.Retries = 4
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(true)
	st := runStation(t, sess)
	call, err := (&wire.Frame{Type: wire.TypeConnect, Session: session, Src: "W1AW", Dst: "N0CALL"}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	near <- call
	st.await(t, EventConnected, 2*time.Second)
	if !sess.backsOffLate(1) {
		t.Fatal("the station that answered this session should draw late before its first retransmission")
	}
	// The identification and the CONNACK: not what these tests read.
	for drained := false; !drained; {
		select {
		case <-far:
		case <-time.After(50 * time.Millisecond):
			drained = true
		}
	}
	return st, session
}

// nextOf reads what the station transmits until a frame of one of the wanted
// types, or returns nil when none came within the time given.
func nextOf(far chan []byte, within time.Duration, want ...wire.Type) *wire.Frame {
	deadline := time.After(within)
	for {
		select {
		case raw := <-far:
			f, err := wire.Decode(raw)
			if err != nil {
				continue
			}
			for _, w := range want {
				if f.Type == w {
					return f
				}
			}
		case <-deadline:
			return nil
		}
	}
}

// A reply that arrives during the backoff ends the group. The backoff used to
// be slept through, so an acknowledgement that was only late (the far end's
// carrier sense held it) sat in the queue while the group it answered was
// transmitted again.
func TestAReplyDuringTheBackoffEndsTheGroup(t *testing.T) {
	ea, eb, _ := newPair()
	st, session := answeredBy(t, ea, ea.inbox, eb.inbox)

	sent := make(chan error, 1)
	go func() { sent <- st.sess.Send([]byte("one frame")) }()
	first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if first == nil {
		t.Fatal("no data")
	}
	// The timeout runs out 800 ms after the frame; the backoff then lasts
	// another 300 to 400 ms. 900 ms is inside it.
	time.Sleep(900 * time.Millisecond)
	ack, err := (&wire.Frame{Type: wire.TypeAck, Session: session, Ack: first.Seq}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ea.inbox <- ack

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("send: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the send never finished")
	}
	if again := nextOf(eb.inbox, 100*time.Millisecond, wire.TypeData); again != nil {
		t.Errorf("frame %d was transmitted again with its acknowledgement already received, "+
			"during the backoff before the retransmission", again.Seq)
	}
}

// A retransmission waits for the transmission the station can hear, and says
// what that transmission delivered.
//
// The far end's own data, arriving while this station's retransmission is due,
// used to be found in the queue only after the retransmission had gone out:
// the radio held the transmission until the channel cleared and then sent a
// frame built before it, acknowledging nothing. Both ends then acknowledged
// each other at the same moment, which is the exchange that fails after a
// collision (internal/link TestCollisionAtShippedDefaults).
func TestARetransmissionHearsOutABusyChannel(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &sensingEndpoint{endpoint: ea}
	st, session := answeredBy(t, tx, ea.inbox, eb.inbox)

	go func() { _ = st.sess.Send([]byte("one frame")) }()
	first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if first == nil {
		t.Fatal("no data")
	}
	// The far end starts transmitting. The retransmission is due 1.1 to
	// 1.2 s after the first attempt; half a second past that it has still
	// not gone out.
	tx.busy.Store(true)
	if early := nextOf(eb.inbox, 1700*time.Millisecond, wire.TypeData); early != nil {
		t.Fatalf("frame %d was retransmitted while the channel was busy", early.Seq)
	}
	// Its transmission ends: the frame is delivered, then the channel clears,
	// in the order the radio reports them.
	theirs, err := (&wire.Frame{Type: wire.TypeData, Session: session, Seq: 1,
		Flags: wire.FlagPoll, Payload: []byte("theirs")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ea.inbox <- theirs
	tx.busy.Store(false)

	reply := nextOf(eb.inbox, 2*time.Second, wire.TypeAck, wire.TypeData)
	if reply == nil || reply.Type != wire.TypeAck || reply.Ack != 1 {
		t.Fatalf("the far end's polled frame was not acknowledged before the retransmission: got %+v", reply)
	}
	again := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if again == nil {
		t.Fatal("the retransmission never went out once the channel was clear")
	}
	if again.Seq != first.Seq || again.Ack != 1 {
		t.Errorf("the retransmission is frame %d acknowledging %d; want frame %d acknowledging 1, "+
			"the frame that arrived while it waited", again.Seq, again.Ack, first.Seq)
	}
}
