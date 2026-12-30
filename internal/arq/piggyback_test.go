package arq

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Every session frame has always carried a cumulative acknowledgement, and
// until now only the frames whose whole job was acknowledging were read. On a
// link with traffic in both directions that threw away a free answer: a
// station sending its own data is, on every frame, stating what it has
// received.
//
// These tests cover the case where it pays and the two ways it could be made
// to lie.

// silenceAcks is an endpoint that transmits everything except acknowledgements
// — the far end hears the data and never hears an ACK or a SREJ. That is a real
// failure on a half-duplex link, where the reply is squeezed into a turnaround
// and is the frame most likely to be clipped, and it isolates the piggyback by
// leaving it as the only way the sender can learn anything.
type silenceAcks struct {
	*endpoint
	mu      sync.Mutex
	dropped int
}

func (s *silenceAcks) Send(ctx context.Context, frame []byte) error {
	if f, err := wire.Decode(frame); err == nil &&
		(f.Type == wire.TypeAck || f.Type == wire.TypeSREJ) {
		s.mu.Lock()
		s.dropped++
		s.mu.Unlock()
		return nil // keyed the transmitter, and nobody heard it
	}
	return s.endpoint.Send(ctx, frame)
}

func (s *silenceAcks) SendBatch(ctx context.Context, frames [][]byte) error {
	for _, f := range frames {
		if err := s.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (s *silenceAcks) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// The payoff: a transfer that survives losing every acknowledgement, because
// the far end is talking back and says the same thing on its own frames.
//
// Before the piggyback was read this could not work at all — the sender
// retried its group until the retry limit and tore the session down as a lost
// link, with the far end holding the complete message the whole time.
func TestATransferSurvivesLosingEveryAcknowledgementWhenTheFarEndIsTalkingBack(t *testing.T) {
	ea, eb, _ := newPair()
	deaf := &silenceAcks{endpoint: eb}
	caller := newStationPiggyback(t, "N0CALL", ea, false)
	answerer := newStationPiggyback(t, "W1AW", deaf, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("piggyback"), 56) // 504 B: one window of four
	sent := make(chan error, 1)
	go func() { sent <- caller.sess.Send(msg) }()

	// Collect what arrives, and once the answerer has it all, give it a
	// reason to transmit. Its data frame is the only thing that can tell the
	// caller its group landed.
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 10*time.Second)
		got = append(got, ev.Data...)
	}
	go func() { _ = answerer.sess.Send([]byte("roger")) }()

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("the transfer failed with the far end holding every byte "+
				"and announcing so on its own frames: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the transfer never finished")
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d of %d bytes, and not intact", len(got), len(msg))
	}
	if n := deaf.count(); n == 0 {
		t.Fatal("no acknowledgement was ever dropped, so this proved nothing")
	} else {
		t.Logf("completed with %d acknowledgements silenced", n)
	}
}

// The trap, and the reason peerAck is cleared with the sequence numbers it
// describes: sequence numbers restart at zero every session, so an
// acknowledgement kept across one describes frames the new session has not
// sent. It would confirm them on sight and the transfer would report success
// having delivered nothing.
func TestAnAcknowledgementFromTheLastSessionCannotConfirmThisOne(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	s.SetListen(true)

	s.mu.Lock()
	s.state, s.peer = StateConnected, "W1AW"
	s.mu.Unlock()

	// Both ways a session's numbering is established: the caller minting one,
	// and the answerer adopting the caller's.
	for _, restart := range []struct {
		name string
		do   func()
	}{
		{"calling out", func() {
			s.mu.Lock()
			s.sessID, s.txSeq, s.rxSeq = 1, 0, 0
			s.peerAck, s.peerAckSet = 0, false
			s.mu.Unlock()
		}},
		{"being called", func() {
			peerSilent(s)
			s.dispatch(context.Background(), &wire.Frame{
				Type: wire.TypeConnect, Src: "W1AW", Dst: "N0CALL", Session: 7})
		}},
	} {
		t.Run(restart.name, func(t *testing.T) {
			s.notePeerAck(9)
			restart.do()

			confirmed := make([]bool, 4) // seqs 0..3, none of them sent yet
			if s.foldPeerAck(0, []int{0, 1, 2, 3}, confirmed) {
				t.Error("a new session's frames were confirmed by an " +
					"acknowledgement belonging to the previous one")
			}
			for i, c := range confirmed {
				if c {
					t.Errorf("frame %d was confirmed before it was ever sent", i)
				}
			}
		})
	}
}

// A conforming station's cumulative acknowledgements only ever go stale, never
// wrong, so the highest one heard is the truth (one that is ahead of what was
// sent never gets this far: ackahead_test.go). Frames can be reordered by a retransmission arriving
// after the frame that replaced it, and taking the last one heard rather than
// the highest would walk the sender's knowledge backwards and resend what is
// known to have arrived.
func TestKnowledgeOfWhatArrivedNeverGoesBackwards(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)

	s.noteSent(7)
	for _, ack := range []uint16{3, 7, 5, 6, 2} {
		s.notePeerAck(ack)
	}
	confirmed := make([]bool, 8)
	if !s.foldPeerAck(0, seqRange(8), confirmed) {
		t.Error("frames 0-7 were acknowledged and then unacknowledged by a stale frame")
	}
}

// A piggyback that covers only part of the group must not end the group. The
// rest is still missing and still has to go out again; reporting the whole
// thing delivered would drop it silently, which is the one failure this
// project refuses to have.
func TestAPartialAcknowledgementDoesNotFinishTheGroup(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)

	s.noteSent(3)
	s.notePeerAck(1) // frames 0 and 1 of 0..3
	confirmed := make([]bool, 4)
	if s.foldPeerAck(0, seqRange(4), confirmed) {
		t.Error("a group was called complete with half of it unacknowledged")
	}
	for i, want := range []bool{true, true, false, false} {
		if confirmed[i] != want {
			t.Errorf("frame %d: confirmed=%v, want %v", i, confirmed[i], want)
		}
	}
}

// A group is answered when the group is complete, not when the whole message
// is. The sender holds one confirmed[] for every chunk it was given and works
// through it a window at a time, so the chunks after the current group have
// not been transmitted yet and never will be confirmed while it is running.
// Judging on all of them makes the answer false for every group but the last,
// which is how the first version of this shipped: present, and doing nothing
// on any transfer long enough to want it.
func TestAGroupIsAnsweredWhenTheGroupIsDoneNotTheWholeMessage(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)

	// Twelve chunks, a window of four: the first group is 0-3 and chunks
	// 4-11 are still waiting their turn.
	confirmed := make([]bool, 12)
	group := []int{0, 1, 2, 3}
	s.noteSent(3)
	s.notePeerAck(3)

	if !s.foldPeerAck(0, group, confirmed) {
		t.Error("a fully acknowledged first group was not treated as answered, " +
			"so it would be transmitted again with the far end already holding it")
	}
	for _, i := range group {
		if !confirmed[i] {
			t.Errorf("chunk %d was acknowledged but not marked", i)
		}
	}
	for i := 4; i < len(confirmed); i++ {
		if confirmed[i] {
			t.Errorf("chunk %d was marked delivered and it has never been sent", i)
		}
	}

	// And the group after it is not answered by the same acknowledgement.
	s.noteSent(7)
	if s.foldPeerAck(0, []int{4, 5, 6, 7}, confirmed) {
		t.Error("the next group was answered by an acknowledgement that predates it")
	}
}

// A peer that has said nothing confirms nothing. The zero value of a sequence
// number is a valid sequence number, so "no acknowledgement yet" cannot be
// spelled as zero — frame 0 would confirm itself.
func TestSilenceIsNotAnAcknowledgementOfFrameZero(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)

	s.noteSent(3)
	confirmed := make([]bool, 4)
	if s.foldPeerAck(0, seqRange(4), confirmed) || confirmed[0] {
		t.Error("frame 0 was confirmed by a peer that has not acknowledged anything")
	}
}

// seqRange is the whole of a short message as one group.
func seqRange(n int) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	return idx
}

func newSessionPiggyback(t *testing.T, call string, tx Transceiver) *Session {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func newStationPiggyback(t *testing.T, call string, tx Transceiver, listen bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 150 * time.Millisecond
	cfg.Retries = 3
	cfg.Window = 4
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
}

// A retransmission says what this station holds now, not what it held when
// the group was first sent.
//
// The group was encoded once and the same bytes repeated, so a frame of the
// far end's that arrived between two attempts was acknowledged by a reply
// only. After a collision that reply is the frame that does not arrive (the
// two ends acknowledge at the same moment, and the acknowledgement that is
// heard equals the one just sent and is discarded as an echo), and each end
// went on repeating an acknowledgement from before the collision until its
// retry budget ran out with both payloads delivered: internal/link
// TestCollisionAtShippedDefaults.
func TestARetransmissionCarriesTheCurrentAcknowledgement(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStationPiggyback(t, "N0CALL", ea, false)
	// Nobody runs the far end: it is this test, reading what the caller
	// transmits and answering by hand.
	go func() { _ = caller.sess.Connect("W1AW") }()
	var session uint32
	for session == 0 {
		select {
		case raw := <-eb.inbox:
			if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeConnect {
				session = f.Session
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no CONNECT")
		}
	}
	ack, err := (&wire.Frame{Type: wire.TypeConnAck, Session: session, Src: "W1AW", Dst: "N0CALL"}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ea.inbox <- ack
	caller.await(t, EventConnected, 2*time.Second)

	go func() { _ = caller.sess.Send([]byte("one frame")) }()
	data := func() *wire.Frame {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case raw := <-eb.inbox:
				if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeData {
					return f
				}
			case <-deadline:
				t.Fatal("the caller stopped sending its data")
			}
		}
	}
	first := data()
	if first.Ack != 0 {
		t.Fatalf("the first attempt acknowledges %d before anything was received", first.Ack)
	}
	// The far end's own data arrives while the caller waits for its
	// acknowledgement, which never comes.
	// Marked as the answering end's, which the far end is here.
	theirs, err := (&wire.Frame{Type: wire.TypeData, Session: session, Seq: 1,
		Flags: wire.FlagPoll | wire.FlagAnswerer, Payload: []byte("theirs")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ea.inbox <- theirs
	caller.await(t, EventData, 2*time.Second)

	again := data()
	if again.Seq != first.Seq {
		t.Fatalf("the retransmission is numbered %d, the first attempt %d", again.Seq, first.Seq)
	}
	if again.Ack != 1 {
		t.Errorf("the retransmission acknowledges %d with frame 1 received and delivered: "+
			"it repeats what the first attempt said", again.Ack)
	}
}
