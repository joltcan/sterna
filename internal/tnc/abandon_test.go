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
// it sent at all. It used to wait in the link layer's queue, which the link
// layer's AbandonCall could not then reach, and run in full: measured with
// the real link layer, four CONNECT keyups after the client had gone.
func TestACallWaitingBehindACQIsDroppedWhenTheClientLeaves(t *testing.T) {
	for _, verb := range []string{"CONNECT N0CALL W1AW", "PROBE W1AW"} {
		sess := newFakeSession()
		sess.holdCQ(true)
		port, srv := startWithServer(t, sess)
		c, r := dialCmd(t, port)

		send(t, c, "CQFRAME N0CALL NARROW")
		expectReply(t, r, "OK")
		waitForCQs(t, sess, 1)
		send(t, c, verb)
		if got := replyAfter(t, r); got != "OK" {
			t.Fatalf("%s answered %q", verb, got)
		}

		c.Close()
		waitFor(t, func() bool { return callWithdrawn(srv) }, "hostGone to abandon the call")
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
// arrives - an identification, a frame being answered - so the call waits in
// its queue until start is closed and the link layer takes it up. As the real
// one does, it then drops a call already withdrawn without keying, and one
// withdrawn while it runs stops; otherwise it keys after keyAfter. With answer
// set the call becomes a session instead, whatever its context says, as a
// call answered in the moment it is withdrawn does.
type queuedCall struct {
	*fakeSession
	start    chan struct{}
	keyAfter time.Duration
	answer   bool

	qmu       sync.Mutex
	entered   int
	keyed     int
	cancelled int
}

func newQueuedCall() *queuedCall {
	return &queuedCall{fakeSession: newFakeSession(), start: make(chan struct{}), keyAfter: 300 * time.Millisecond}
}

func (q *queuedCall) ConnectContext(ctx context.Context, dst string, _ ...string) error {
	q.qmu.Lock()
	q.entered++
	q.qmu.Unlock()
	<-q.start
	if q.answer {
		q.setState(arq.StateConnected)
		q.emit(arq.Event{Kind: arq.EventConnected, Peer: dst})
		return nil
	}
	select {
	case <-ctx.Done():
		q.qmu.Lock()
		q.cancelled++
		q.qmu.Unlock()
		return ctx.Err()
	case <-time.After(q.keyAfter):
		q.qmu.Lock()
		q.keyed++
		q.qmu.Unlock()
		return errors.New("arq: W1AW did not answer")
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

// A call the link layer takes up only after its client has gone is dropped
// as it starts, not run.
func TestACallTheLinkLayerTakesUpLateIsStillAbandoned(t *testing.T) {
	sess := newQueuedCall()
	port, srv := startWithServer(t, sess)
	c, r := dialCmd(t, port)
	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")

	c.Close()
	waitFor(t, func() bool { return callWithdrawn(srv) }, "hostGone to abandon the call")
	close(sess.start)
	waitFor(t, func() bool { k, x := sess.outcome(); return k+x > 0 }, "the late call to end")
	if keyed, _ := sess.outcome(); keyed != 0 {
		t.Fatal("a call taken up after its client had gone went on to key")
	}
}

// Abandoning a call is for that call alone: the next one is its own.
func TestAnAbandonedCallLeavesTheNextOneAlone(t *testing.T) {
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
// withdrawal lands, is torn down as well, once the call returns.
func TestAnAbandonedCallThatConnectsAnywayIsTornDown(t *testing.T) {
	sess := newQueuedCall()
	sess.answer = true
	port, srv := startWithServer(t, sess)
	c, r := dialCmd(t, port)
	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")

	c.Close()
	waitFor(t, func() bool { return callWithdrawn(srv) }, "hostGone to abandon the call")
	if d, _ := sess.counts(); d != 0 {
		t.Fatalf("%d disconnects before the call had connected", d)
	}
	close(sess.start)
	waitFor(t, func() bool { d, _ := sess.counts(); return d > 0 }, "the orphaned session to be torn down")
}

// A client that leaves while its call is still coming back from the link
// layer keeps its callsign until the call has. Answered in the moment before
// the withdrawal landed, the call became a session called under the client's
// callsign, and the configured one used to be put back at once, so that
// session's DISC and closing identification went out in the name of another
// station. Put back after that teardown, or as soon as a call that came to
// nothing returns.
func TestACallsignOutlastsAWithdrawnCallStillComingBack(t *testing.T) {
	for _, answered := range []bool{true, false} {
		name := "answered anyway"
		if !answered {
			name = "came to nothing"
		}
		t.Run(name, func(t *testing.T) {
			sess := newQueuedCall()
			sess.answer = answered
			hold := make(chan struct{})
			sess.mu.Lock()
			sess.discHold = hold
			sess.mu.Unlock()
			var srv *Server
			port := startServer(t, sess, func(cfg *Config) { cfg.MyCall = "W1AW" }, func(s *Server) { srv = s })
			c, r := dialCmd(t, port)
			send(t, c, "MYCALL SM0ABC")
			expectReply(t, r, "OK")
			send(t, c, "CONNECT SM0ABC K1ABC")
			expectReply(t, r, "OK")
			waitFor(t, func() bool { return sess.handedOver() == 1 }, "the call to be handed over")

			c.Close()
			waitFor(t, func() bool { return callWithdrawn(srv) }, "hostGone to abandon the call")
			if got := sess.callsign(); got != "SM0ABC" {
				t.Fatalf("with the call still coming back the station is %s; want the caller's SM0ABC", got)
			}
			close(sess.start)
			if answered {
				waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "the orphaned session to be torn down")
				if got := sess.callsign(); got != "SM0ABC" {
					t.Fatalf("with the teardown still going out the station is %s; want the session's own SM0ABC", got)
				}
				close(hold)
				waitFor(t, func() bool { return teardownReturned(srv) }, "the teardown to return")
			}
			waitFor(t, func() bool { return sess.callsign() == "W1AW" }, "the configured W1AW to be put back")
		})
	}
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

// And a probe the real link layer has started stops on ABORT, before its next
// PING. It used to run its whole course: a 15 s wait for an answer, a second
// PING, up to 45 s in all, for a client that had asked to stop.
func TestAProbeInFlightStopsOnAbortThroughTheLinkLayer(t *testing.T) {
	tx := &slowTx{frames: make(chan []byte), air: 50 * time.Millisecond}
	cfg := arq.DefaultConfig()
	cfg.MyCall = "N0CALL"
	sess, err := arq.New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(ctx) }()

	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	send(t, c, "PROBE W1AW")
	expectReply(t, r, "OK")
	expectReply(t, r, "PROBE PENDING W1AW")
	waitFor(t, func() bool { return slices.Contains(tx.snapshot(), "PING") }, "the PING to be sent")

	send(t, c, "ABORT")
	expectReply(t, r, "OK")
	expectReply(t, r, "PROBE FAILED W1AW NOANSWER")
	pings := 0
	for _, f := range tx.snapshot() {
		if f == "PING" {
			pings++
		}
	}
	if pings != 1 {
		t.Fatalf("%d PINGs went out; the probe ABORT stopped must not send another", pings)
	}
}
