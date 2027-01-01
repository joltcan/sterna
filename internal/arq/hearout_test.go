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
	st := answeredIn(t, session, tx, near, far)
	if !st.sess.backsOffLate(1) {
		t.Fatal("the station that answered this session should draw late before its first retransmission")
	}
	return st, session
}

// answeredIn is answeredBy in a session of the caller's choosing, and with
// nothing assumed about which end of the backoff span the station draws from.
func answeredIn(t *testing.T, session uint32, tx Transceiver, near, far chan []byte) *station {
	t.Helper()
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
	// The identification and the CONNACK: not what these tests read.
	for drained := false; !drained; {
		select {
		case <-far:
		case <-time.After(50 * time.Millisecond):
			drained = true
		}
	}
	return st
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

// The far end's own data, arriving during the backoff with an acknowledgement
// of the group on it, ends the group: the frame is answered and nothing is
// retransmitted.
//
// This is the exchange after a collision as the station that draws late sees
// it. The other end's retransmission arrives while it waits, and since that
// retransmission states what its sender holds by then, it acknowledges this
// station's frame. Retransmitting it anyway is a transmission the far end has
// said it does not need, at the moment it is listening for its own reply.
func TestTheFarEndsDataDuringTheBackoffEndsTheGroup(t *testing.T) {
	ea, eb, _ := newPair()
	st, session := answeredBy(t, ea, ea.inbox, eb.inbox)

	sent := make(chan error, 1)
	go func() { sent <- st.sess.Send([]byte("one frame")) }()
	first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if first == nil {
		t.Fatal("no data")
	}
	// Inside the backoff, as in TestAReplyDuringTheBackoffEndsTheGroup.
	time.Sleep(900 * time.Millisecond)
	theirs, err := (&wire.Frame{Type: wire.TypeData, Session: session, Seq: 1, Ack: first.Seq,
		Flags: wire.FlagPoll, Payload: []byte("theirs")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ea.inbox <- theirs

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("send: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the send never finished")
	}
	var acked bool
	for {
		f := nextOf(eb.inbox, 300*time.Millisecond, wire.TypeAck, wire.TypeData)
		if f == nil {
			break
		}
		if f.Type == wire.TypeData {
			t.Errorf("frame %d was transmitted again after the far end's own data had acknowledged it", f.Seq)
			continue
		}
		acked = acked || f.Ack == 1
	}
	if !acked {
		t.Error("the far end's polled frame was never acknowledged")
	}
}

// clearingEndpoint is a busy channel that clears as the radio's does: the
// frames of the transmission that ends are in the receive queue before the
// channel is reported clear. Once a frame has been left in last, the next
// question delivers it and is answered "clear".
type clearingEndpoint struct {
	*endpoint
	busy atomic.Bool
	last atomic.Pointer[[]byte]
}

func (e *clearingEndpoint) Busy() bool {
	if raw := e.last.Swap(nil); raw != nil {
		e.inbox <- *raw
		e.busy.Store(false)
	}
	return e.busy.Load()
}

// An acknowledgement that arrives as the channel clears is taken before the
// retransmission is sent. The radio publishes a transmission's frames and
// then reports the channel clear, so the reply that ended the busy channel is
// queued at the moment the station stops waiting for the channel; without one
// more look it went out over the reply it had in hand.
func TestAnAcknowledgementThatArrivesAsTheChannelClearsIsTaken(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &clearingEndpoint{endpoint: ea}
	st, session := answeredBy(t, tx, ea.inbox, eb.inbox)

	sent := make(chan error, 1)
	go func() { sent <- st.sess.Send([]byte("one frame")) }()
	first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if first == nil {
		t.Fatal("no data")
	}
	ack, err := (&wire.Frame{Type: wire.TypeAck, Session: session, Ack: first.Seq}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	// The channel is busy from before the timeout until well into the wait
	// for it (the retransmission is due 1.1 to 1.2 s after the first
	// attempt), and then clears with the acknowledgement already delivered.
	tx.busy.Store(true)
	time.Sleep(1500 * time.Millisecond)
	tx.last.Store(&ack)

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("send: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the send never finished")
	}
	if again := nextOf(eb.inbox, 100*time.Millisecond, wire.TypeData); again != nil {
		t.Errorf("frame %d was transmitted again with its acknowledgement delivered as the channel cleared",
			again.Seq)
	}
}

// With the receiver gone the backoff is still waited out, and the channel is
// not waited for.
//
// The wait for a reply returns at once when the transceiver's frame channel
// has closed (the capture stream ended, a sound card unplugged) and the
// listening backoff is built on that wait: it was skipped altogether, and
// with carrier sense left saying "busy" the station then asked it in a tight
// loop for as long as it would wait for a full window's reply.
func TestWithNoReceiverTheBackoffIsStillWaitedOut(t *testing.T) {
	for _, c := range []struct {
		name string
		busy bool
	}{
		{"channel reads clear", false},
		{"channel reads busy for good", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			tx := &sensingEndpoint{endpoint: ea}
			st, _ := answeredBy(t, tx, ea.inbox, eb.inbox)

			go func() { _ = st.sess.Send([]byte("one frame")) }()
			if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
				t.Fatal("no data")
			}
			tx.busy.Store(c.busy)
			close(ea.inbox)
			began := time.Now()
			if nextOf(eb.inbox, 5*time.Second, wire.TypeData) == nil {
				t.Fatal("no retransmission")
			}
			// The wait for the reply is over at once, so what is left is
			// the backoff: 300 to 400 ms for this station (answeredBy).
			gap := time.Since(began)
			if gap < 250*time.Millisecond {
				t.Errorf("the retransmission followed after %v: the backoff was skipped",
					gap.Round(time.Millisecond))
			}
			if gap > 1500*time.Millisecond {
				t.Errorf("the retransmission followed after %v: the station waited on a channel "+
					"it has no receiver to hear clear", gap.Round(time.Millisecond))
			}
		})
	}
}

// Which end of the backoff span a station draws from follows how many data
// transmissions it has made since it last heard the far end, not how many
// times it has sent the group in hand.
//
// The two counts part when a frame of the far end's arrives between two
// retransmissions, and the far end's count parts from this station's attempt
// number at the same moment: it has been answered and starts again. From then
// on the two ends read different bits of the session identifier and are in
// opposite quarters only if those bits happen to differ. Here the station
// answered session 0x5EBA0005, bits 1 and 2 of which are 0 and 1, so it draws
// late (300 to 400 ms at this timeout) in round 1 and early (under 100 ms) in
// round 2. Its second retransmission is attempt 2 of the group and, with the
// far end heard after the first, round 1.
func TestTheBackoffRoundIsCountedFromTheLastFrameHeard(t *testing.T) {
	const session = 0x5EBA0005
	ea, eb, _ := newPair()
	st := answeredIn(t, session, ea, ea.inbox, eb.inbox)
	if !st.sess.backsOffLate(1) || st.sess.backsOffLate(2) {
		t.Fatal("this session should have its answerer draw late in round 1 and early in round 2")
	}

	go func() { _ = st.sess.Send([]byte("one frame")) }()
	if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
		t.Fatal("no data")
	}
	// Into the first backoff (the timeout is 800 ms, the wait after it 300 to
	// 400 ms) comes a frame of the far end's own, acknowledging nothing.
	time.Sleep(900 * time.Millisecond)
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeData, Session: session, Seq: 1,
		Flags: wire.FlagPoll, Payload: []byte("theirs")})
	if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
		t.Fatal("no first retransmission")
	}
	sent := time.Now()
	if nextOf(eb.inbox, 3*time.Second, wire.TypeData) == nil {
		t.Fatal("no second retransmission")
	}
	// 800 ms of timeout, then the late quarter: 1.1 to 1.2 s. The early one
	// would be 0.8 to 0.9 s.
	if gap := time.Since(sent); gap < time.Second {
		t.Errorf("the second retransmission followed the first after %v: the station drew from the "+
			"early quarter, as for a second round with nothing heard, with the far end heard one "+
			"transmission ago", gap.Round(time.Millisecond))
	}
}

// A station that has just asked for frames with a selective reject does not
// retransmit data of its own onto the answer.
//
// The answer to a selective reject is keyed at once and cannot be heard until
// the far end's lead has passed, so a station whose own timeout runs out in
// that time, and which draws from the early quarter, transmitted over the
// frames it had asked for. Here the station answered session 0x5EBA0001, bit
// 0 of which is 1, so with the far end just heard (round 0) it draws early:
// under 100 ms after its 800 ms timeout. Its lead is 600 ms, so the frames it
// asked for cannot be heard before 200 + 600 ms after the reject.
func TestARetransmissionWaitsForTheFramesItAskedFor(t *testing.T) {
	const session = 0x5EBA0001
	for _, c := range []struct {
		name string
		// answered has the far end's answer arrive, which ends the wait.
		answered bool
	}{
		{"nothing heard since the reject", false},
		{"the frames asked for have arrived", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			st := answeredIn(t, session, newLeadEndpoint(ea, 600*time.Millisecond), ea.inbox, eb.inbox)
			if st.sess.backsOffLate(0) {
				t.Fatal("this session should have its answerer draw early with the far end just heard")
			}

			go func() { _ = st.sess.Send([]byte("one frame")) }()
			if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
				t.Fatal("no data")
			}
			// The end of a group whose first frame was lost, 150 ms before
			// this station's own timeout.
			time.Sleep(650 * time.Millisecond)
			ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeData, Session: session, Seq: 2,
				Flags: wire.FlagPoll, Payload: []byte("their second")})
			if f := nextOf(eb.inbox, time.Second, wire.TypeSREJ); f == nil {
				t.Fatal("the missing frame was not asked for")
			}
			asked := time.Now()
			if c.answered {
				ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeData, Session: session, Seq: 1,
					Flags: wire.FlagPoll, Payload: []byte("their first")})
			}
			if nextOf(eb.inbox, 3*time.Second, wire.TypeData) == nil {
				t.Fatal("no retransmission")
			}
			gap := time.Since(asked)
			switch {
			case !c.answered && gap < 750*time.Millisecond:
				t.Errorf("the retransmission was keyed %v after the selective reject, before the frames "+
					"it asked for could be heard arriving (800 ms)", gap.Round(time.Millisecond))
			case !c.answered && gap > 1500*time.Millisecond:
				t.Errorf("the retransmission waited %v after the selective reject", gap.Round(time.Millisecond))
			case c.answered && gap > 600*time.Millisecond:
				t.Errorf("the retransmission waited %v after the selective reject with the frames "+
					"it asked for already received", gap.Round(time.Millisecond))
			}
		})
	}
}

// The far end's identification does not restart the count the backoff is
// picked by: only a frame that cites the session does.
//
// The two ends of a session draw from opposite quarters for as long as they
// count alike, and what moves the count is an exchange both take part in: a
// frame received is answered, or was itself the answer. An identification is
// neither. Heard between two collisions it would set this station's count
// back and leave the far end's where it was. Same session and timings as
// TestTheBackoffRoundIsCountedFromTheLastFrameHeard, with an identification
// where that test has a data frame: the second retransmission is round 2 and
// goes out early.
func TestAnIdentificationDoesNotRestartTheBackoffRound(t *testing.T) {
	const session = 0x5EBA0005
	ea, eb, _ := newPair()
	st := answeredIn(t, session, ea, ea.inbox, eb.inbox)

	go func() { _ = st.sess.Send([]byte("one frame")) }()
	if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
		t.Fatal("no data")
	}
	time.Sleep(900 * time.Millisecond)
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeID, Src: "W1AW", Payload: []byte("W1AW")})
	if nextOf(eb.inbox, 2*time.Second, wire.TypeData) == nil {
		t.Fatal("no first retransmission")
	}
	sent := time.Now()
	if nextOf(eb.inbox, 3*time.Second, wire.TypeData) == nil {
		t.Fatal("no second retransmission")
	}
	// 800 ms of timeout and the early quarter: under 0.9 s. The late one
	// would be 1.1 to 1.2 s.
	if gap := time.Since(sent); gap >= time.Second {
		t.Errorf("the second retransmission followed the first after %v: the far end's identification "+
			"restarted the count, and this station drew as for a first round", gap.Round(time.Millisecond))
	}
}
