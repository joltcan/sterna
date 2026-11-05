package tnc

import (
	"bufio"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// holdCalls makes every CONNECT the fake link layer is given stay in flight
// until it is withdrawn, as a call does for its whole retry budget.
func (f *fakeSession) holdCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdCall = true
}

func (f *fakeSession) connectCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.connects)
}

func (f *fakeSession) counts() (disconnects, aborts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disconnects, f.aborts
}

// nextReply reads the next line that is not one of the periodic
// notifications. A test that waits for anything can find the first BUFFER
// report, sent within half a second of connecting, between a command and its
// reply. It skips the reply to a BUFFER query as well, which looks the same;
// awaitLine is for those.
func nextReply(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	for {
		line := readLine(t, r)
		if strings.HasPrefix(line, "BUFFER ") || line == "IAMALIVE" {
			continue
		}
		return line
	}
}

func expectReply(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()
	if got := nextReply(t, r); got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
}

// One call at a time. The link layer serves requests one at a time, so a
// second CONNECT used to wait behind the first and then run in full: three
// CONNECTs sent eighteen frames where one sent six. The case that matters
// most is the client that sends two and leaves. hostGone abandons the call in
// flight, and the queued one then ran a whole new call for nobody, keying the
// transmitter after the client had gone.
func TestASecondCallWhileOneIsInFlightIsRefused(t *testing.T) {
	sess := newFakeSession()
	sess.holdCalls()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)

	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.connectCount() == 1 }, "the call to reach the link layer")

	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "WRONG")
	// A probe would queue behind the call the same way.
	send(t, c, "PROBE W1AW")
	expectReply(t, r, "WRONG")

	// The client leaves with its call in flight.
	c.Close()
	waitFor(t, func() bool { return sess.withdrawnCount() > 0 }, "hostGone to abandon the call")
	time.Sleep(100 * time.Millisecond)
	if n := sess.connectCount(); n != 1 {
		t.Fatalf("%d calls reached the link layer; after the client left, only the abandoned one may have", n)
	}
	if probes, _, _ := sess.probeSnapshot(); len(probes) != 0 {
		t.Fatalf("a refused probe reached the link layer: %v", probes)
	}
}

// The slot is released when the call ends, or every later CONNECT would be
// refused for the life of the process.
func TestTheCallSlotIsReleasedWhenTheCallEnds(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for accepted := 0; accepted < 3; {
		// The slot is released on the call's own goroutine after Connect
		// returns, so the next CONNECT may still find it taken: retry,
		// rather than race it.
		send(t, c, "CONNECT N0CALL W1AW")
		if nextReply(t, r) == "OK" {
			accepted++
			continue
		}
		if time.Now().After(deadline) {
			t.Fatalf("the call slot was never released: %d calls accepted", accepted)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ABORT stops a call in flight. It used to be queued behind it like any other
// request, so the operator's stop waited out the call's whole retry budget:
// measured, the call went on from two frames to six.
func TestAbortStopsACallInFlight(t *testing.T) {
	sess := newFakeSession()
	sess.holdCalls()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.connectCount() == 1 }, "the call to reach the link layer")

	send(t, c, "ABORT")
	expectReply(t, r, "OK")
	waitFor(t, func() bool { return sess.withdrawnCount() > 0 }, "ABORT to abandon the call in flight")
	waitFor(t, func() bool { _, a := sess.counts(); return a == 1 }, "the abort to reach the link layer")
	// The abandoned call reports its end.
	expectReply(t, r, "DISCONNECTED")
}

// ABORT stops a probe in flight too, and so does the client's going. A probe
// the link layer had started used to be out of reach of both: it ran on for
// up to 45 s, a PING keyed every 15 s, for a client that had asked to stop or
// was no longer there.
func TestAbortAndHostLossStopAProbeInFlight(t *testing.T) {
	for _, leave := range []bool{false, true} {
		sess := newFakeSession()
		hold := make(chan struct{})
		defer close(hold)
		sess.mu.Lock()
		sess.probeHold = hold
		sess.mu.Unlock()
		port := start(t, sess, false)
		c, r := dialCmd(t, port)

		send(t, c, "PROBE W1AW")
		expectReply(t, r, "OK")
		expectReply(t, r, "PROBE PENDING W1AW")
		if leave {
			c.Close()
		} else {
			send(t, c, "ABORT")
			expectReply(t, r, "OK")
		}
		waitFor(t, func() bool { return sess.withdrawnCount() == 1 }, "the probe in flight to be stopped")
		if !leave {
			expectReply(t, r, "PROBE FAILED W1AW NOANSWER")
			c.Close()
		}
	}
}

// At most one DISCONNECT waits for the link layer. Each used to start a
// goroutine that waited up to two minutes for a busy run loop, so a burst of
// command lines was a burst of goroutines.
func TestRepeatedDisconnectsQueueOne(t *testing.T) {
	sess := newFakeSession()
	hold := make(chan struct{})
	sess.mu.Lock()
	sess.discHold = hold
	sess.mu.Unlock()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	for range 5 {
		send(t, c, "DISCONNECT")
		expectReply(t, r, "OK")
	}
	waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "the disconnect to reach the link layer")
	time.Sleep(50 * time.Millisecond)
	if d, _ := sess.counts(); d != 1 {
		t.Fatalf("%d disconnects reached the link layer while one was waiting", d)
	}

	// Once it has been served, the next one is queued as normal.
	sess.mu.Lock()
	sess.discHold = nil
	sess.mu.Unlock()
	close(hold)
	deadline := time.Now().Add(3 * time.Second)
	for {
		send(t, c, "DISCONNECT")
		expectReply(t, r, "OK")
		if d, _ := sess.counts(); d >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a DISCONNECT after the first was served never reached the link layer")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// failedCall is a link layer whose every call fails at once.
type failedCall struct{ *fakeSession }

func (failedCall) ConnectContext(context.Context, string, ...string) error {
	return errors.New("arq: W1AW did not answer")
}

// answeredCall is a link layer whose call becomes a session, and returns a
// moment after it has said so, as the real one does.
type answeredCall struct{ *fakeSession }

func (f answeredCall) ConnectContext(_ context.Context, dst string, _ ...string) error {
	f.emit(arq.Event{Kind: arq.EventConnected, Peer: dst})
	time.Sleep(20 * time.Millisecond)
	return nil
}

// answeredProbe is a link layer whose probe is answered, and returns a moment
// after its result event, as the real one does.
type answeredProbe struct{ *fakeSession }

func (f answeredProbe) ProbeContext(_ context.Context, call string) (arq.ProbeOutcome, error) {
	f.emit(probeResult(call))
	time.Sleep(20 * time.Millisecond)
	return arq.ProbeOutcome{Peer: call, Attempts: 1}, nil
}

// A client that retries a failed call the moment it reads DISCONNECTED must
// not be told a call is still in flight. The slot used to be released after
// DISCONNECTED was written, and about one CONNECT in 7000 sent straight
// after it was answered WRONG.
func TestACallSentOnDisconnectedIsTaken(t *testing.T) {
	port := start(t, failedCall{newFakeSession()}, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	for i := range 20000 {
		send(t, c, "CONNECT N0CALL W1AW")
		if got := nextReply(t, r); got != "OK" {
			t.Fatalf("CONNECT %d, sent on reading DISCONNECTED, was answered %q", i, got)
		}
		expectReply(t, r, "DISCONNECTED")
	}
}

// The same for the two outcomes that arrive through the event stream, which
// is written before the request that claimed the slot has returned: a client
// probing a list of stations sends the next PROBE on reading PROBE DONE, and
// a CONNECT sent on reading CONNECTED is answered as TNC.md's CONNECT row
// says (OK, then DISCONNECTED for a different station), not WRONG.
func TestAProbeSentOnProbeDoneIsTaken(t *testing.T) {
	port := start(t, answeredProbe{newFakeSession()}, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	for i := range 20 {
		send(t, c, "PROBE W1AW")
		if got := nextReply(t, r); got != "OK" {
			t.Fatalf("PROBE %d, sent on reading PROBE DONE, was answered %q", i, got)
		}
		expectReply(t, r, "PROBE PENDING W1AW")
		if got := nextReply(t, r); !strings.HasPrefix(got, "PROBE RESULT W1AW ") {
			t.Fatalf("after PROBE PENDING: %q", got)
		}
		expectReply(t, r, "PROBE DONE W1AW")
	}
}

func TestACallSentOnConnectedIsTaken(t *testing.T) {
	port := startWithMyCall(t, answeredCall{newFakeSession()}, "N0CALL")
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "CONNECT N0CALL W1AW")
	expectReply(t, r, "OK")
	if got := nextReply(t, r); !strings.HasPrefix(got, "CONNECTED N0CALL W1AW ") {
		t.Fatalf("after OK: %q", got)
	}
	send(t, c, "CONNECT N0CALL N0PEER")
	if got := nextReply(t, r); got != "OK" {
		t.Fatalf("a CONNECT sent on reading CONNECTED was answered %q", got)
	}
}
