package tnc

import (
	"bufio"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/wire"
)

// replyAfter reads the next reply that is not one of the general call's own
// PENDING and CANCELPENDING lines, which arrive whenever the CQ gets to them.
func replyAfter(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	for {
		if line := nextReply(t, r); line != "PENDING" && line != "CANCELPENDING" {
			return line
		}
	}
}

// A CONNECT or PROBE sent while a general call is on the air waits behind
// it, and a client that leaves, or sends ABORT, while it waits must not have
// it sent at all. It used to wait in the link layer's queue, which
// AbandonCall cannot reach, and then run in full: measured with the real
// link layer, four CONNECT keyups after the client had gone.
func TestACallWaitingBehindACQIsDroppedWhenTheClientLeaves(t *testing.T) {
	for _, verb := range []string{"CONNECT N0CALL W1AW", "PROBE W1AW"} {
		sess := newFakeSession()
		sess.holdCQ(true)
		port := start(t, sess, false)
		c, r := dialCmd(t, port)

		send(t, c, "CQFRAME N0CALL NARROW")
		expectReply(t, r, "OK")
		waitForCQs(t, sess, 1)
		send(t, c, verb)
		if got := replyAfter(t, r); got != "OK" {
			t.Fatalf("%s answered %q", verb, got)
		}

		c.Close()
		waitFor(t, func() bool { return sess.abandonCount() > 0 }, "hostGone to abandon the call")
		sess.holdCQ(false)
		time.Sleep(100 * time.Millisecond)
		probes, _, _ := sess.probeSnapshot()
		if n := sess.connectCount(); n != 0 || len(probes) != 0 {
			t.Errorf("%s: after the client left, %d calls and %d probes reached the link layer",
				verb, n, len(probes))
		}
	}
}

func TestACallWaitingBehindACQIsDroppedOnAbort(t *testing.T) {
	sess := newFakeSession()
	sess.holdCQ(true)
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	// A reply that never comes fails the test rather than hanging it.
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))

	send(t, c, "CQFRAME N0CALL NARROW")
	expectReply(t, r, "OK")
	waitForCQs(t, sess, 1)
	send(t, c, "CONNECT N0CALL W1AW")
	if got := replyAfter(t, r); got != "OK" {
		t.Fatalf("CONNECT answered %q", got)
	}
	send(t, c, "ABORT")
	if got := replyAfter(t, r); got != "OK" {
		t.Fatalf("ABORT answered %q", got)
	}
	sess.holdCQ(false)
	// The call that never went out still reports its end, as an abandoned
	// one does.
	if got := replyAfter(t, r); got != "DISCONNECTED" {
		t.Fatalf("after ABORT: %q, want DISCONNECTED", got)
	}
	if n := sess.connectCount(); n != 0 {
		t.Fatalf("%d calls reached the link layer after ABORT", n)
	}
}

// queuedCall is a link layer busy with something of its own when a CONNECT
// arrives - an identification, a frame being answered - so the call cannot
// be abandoned until start is closed and the link layer takes it up. Once
// started, it keys after keyAfter unless abandoned first; with answer set it
// becomes a session instead, whatever AbandonCall says.
type queuedCall struct {
	*fakeSession
	start    chan struct{}
	keyAfter time.Duration
	answer   bool

	qmu       sync.Mutex
	running   chan struct{}
	entered   int
	keyed     int
	cancelled int
}

func newQueuedCall() *queuedCall {
	return &queuedCall{fakeSession: newFakeSession(), start: make(chan struct{}), keyAfter: 300 * time.Millisecond}
}

func (q *queuedCall) Connect(dst string, _ ...string) error {
	q.qmu.Lock()
	q.entered++
	q.qmu.Unlock()
	<-q.start
	if q.answer {
		q.setState(arq.StateConnected)
		q.emit(arq.Event{Kind: arq.EventConnected, Peer: dst})
		return nil
	}
	stop := make(chan struct{})
	q.qmu.Lock()
	q.running = stop
	q.qmu.Unlock()
	select {
	case <-stop:
		q.qmu.Lock()
		q.cancelled++
		q.qmu.Unlock()
		return context.Canceled
	case <-time.After(q.keyAfter):
		q.qmu.Lock()
		q.keyed++
		q.running = nil
		q.qmu.Unlock()
		return errors.New("arq: W1AW did not answer")
	}
}

// AbandonCall cancels only a call that has started, as the link layer's does.
func (q *queuedCall) AbandonCall() {
	q.fakeSession.AbandonCall()
	q.qmu.Lock()
	defer q.qmu.Unlock()
	if q.running != nil {
		close(q.running)
		q.running = nil
	}
}

func (q *queuedCall) handedOver() int {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	return q.entered
}

func (q *queuedCall) outcome() (keyed, cancelled int) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	return q.keyed, q.cancelled
}

// A call the link layer takes up only after its client has gone is
// cancelled as it starts, not run.
func TestACallTheLinkLayerTakesUpLateIsStillAbandoned(t *testing.T) {
	sess := newQueuedCall()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")

	c.Close()
	waitFor(t, func() bool { return sess.abandonCount() > 0 }, "hostGone to abandon the call")
	close(sess.start)
	waitFor(t, func() bool { k, x := sess.outcome(); return k+x > 0 }, "the late call to end")
	if keyed, _ := sess.outcome(); keyed != 0 {
		t.Fatal("a call taken up after its client had gone went on to key")
	}
}

// Chasing an abandoned call stops with it: the next client's call is its own.
func TestChasingAnAbandonedCallLeavesTheNextOneAlone(t *testing.T) {
	sess := newQueuedCall()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))

	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")
	send(t, c, "ABORT")
	expectReply(t, r, "OK")
	close(sess.start)
	expectReply(t, r, "DISCONNECTED")

	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	expectReply(t, r, "DISCONNECTED")
	if keyed, cancelled := sess.outcome(); keyed != 1 || cancelled != 1 {
		t.Fatalf("keyed %d and cancelled %d; want the abandoned call cancelled and the next one run",
			keyed, cancelled)
	}
}

// hostGone tears down a call that has already become a session. One that
// becomes a session after hostGone has looked, in the moment before the
// cancel lands, is torn down as well.
func TestAnAbandonedCallThatConnectsAnywayIsTornDown(t *testing.T) {
	sess := newQueuedCall()
	sess.answer = true
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")

	c.Close()
	waitFor(t, func() bool { return sess.abandonCount() > 0 }, "hostGone to abandon the call")
	if d, _ := sess.counts(); d != 0 {
		t.Fatalf("%d disconnects before the call had connected", d)
	}
	close(sess.start)
	waitFor(t, func() bool { d, _ := sess.counts(); return d > 0 }, "the orphaned session to be torn down")
}

// slowTx is a transceiver whose every transmission takes airtime, and which
// records the type of each frame it sent. Nobody answers.
type slowTx struct {
	mu     sync.Mutex
	sent   []string
	frames chan []byte
	air    time.Duration
}

func (s *slowTx) Send(ctx context.Context, frame []byte) error {
	select {
	case <-time.After(s.air):
	case <-ctx.Done():
		return ctx.Err()
	}
	name := "?"
	if f, err := wire.Decode(frame); err == nil {
		name = f.Type.String()
	}
	s.mu.Lock()
	s.sent = append(s.sent, name)
	s.mu.Unlock()
	return nil
}
func (s *slowTx) Frames() <-chan []byte { return s.frames }
func (s *slowTx) Busy() bool            { return false }

func (s *slowTx) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// The same through the real link layer: CQFRAME, then CONNECT, then the
// client leaves while the CQ is still on the air.
func TestACallBehindACQIsNotSentForAClientThatLeftThroughTheLinkLayer(t *testing.T) {
	tx := &slowTx{frames: make(chan []byte), air: 400 * time.Millisecond}
	cfg := arq.DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 4
	sess, err := arq.New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(ctx) }()

	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "CQFRAME N0CALL NARROW")
	expectReply(t, r, "OK")
	// PENDING comes from the link layer as it starts on the CQ, so the call
	// sent now is one that waits behind it.
	expectReply(t, r, "PENDING")
	send(t, c, "CONNECT N0CALL W1AW")
	if got := replyAfter(t, r); got != "OK" {
		t.Fatalf("CONNECT answered %q", got)
	}
	c.Close()

	waitFor(t, func() bool { return slices.Contains(tx.snapshot(), "CQ") }, "the CQ to be sent")
	// Long enough for the identification and the first CONNECT of a call
	// that was not dropped to have gone out.
	time.Sleep(1200 * time.Millisecond)
	if sent := tx.snapshot(); slices.Contains(sent, "CONNECT") {
		t.Fatalf("sent %v: the call went out after its client had gone", sent)
	}
}
