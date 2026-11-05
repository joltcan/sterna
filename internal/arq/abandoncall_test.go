package arq

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A call still waiting for the run loop when AbandonCall comes is dropped
// without transmitting at all. AbandonCall used to reach only a call the run
// loop had started, so one queued behind anything else it was doing (here,
// nothing yet: the loop has not started) went on to run in full once its turn
// came, for a client that had gone.
func TestAbandonCallDropsACallStillWaitingForTheRunLoop(t *testing.T) {
	ea, _, ch := newPair() // nobody answers
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 300 * time.Millisecond
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Connect("W1AW") }()
	// The call has taken the abandonment context once one exists: it is made
	// on the first request, in the same locked step that hands it over. An
	// AbandonCall before that would be one the call came after, which is
	// TestAbandonCallLeavesALaterCallAlone.
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.abandon != nil
	}, "the call to be requested")

	s.AbandonCall()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the abandoned call returned %v, want an abandonment", err)
		}
	case <-time.After(time.Second):
		runFor(t, s)
		<-done
		t.Fatal("a call abandoned while it waited for the run loop was not dropped")
	}
	runFor(t, s)
	time.Sleep(50 * time.Millisecond)
	ch.mu.Lock()
	sent := ch.sent
	ch.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d frames went out for a call abandoned before it started", sent)
	}
}

// The run loop may take a call up in the same moment it is abandoned. Then it
// is the run loop that drops it, still without transmitting.
func TestACallAbandonedAsTheRunLoopTakesItUpIsNotMade(t *testing.T) {
	ea, _, ch := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	stop, cancel := context.WithCancel(context.Background())
	cancel()
	err = s.handleRequest(context.Background(), request{kind: "connect", arg: "W1AW", stop: stop})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the call returned %v, want an abandonment", err)
	}
	if st := s.State(); st != StateIdle {
		t.Errorf("the dropped call left the station %s", st)
	}
	ch.mu.Lock()
	sent := ch.sent
	ch.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d frames went out for a call abandoned before it started", sent)
	}
}

// AbandonCall stops what was asked for before it, and nothing asked for
// after: the next client's call is its own.
func TestAbandonCallLeavesALaterCallAlone(t *testing.T) {
	ea, _, ch := newPair()
	st := newStation(t, "N0CALL", ea, false)
	st.sess.AbandonCall()
	if err := st.sess.Connect("W1AW"); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("a call nobody answered, made after AbandonCall, ended with %v; want it made and unanswered", err)
	}
	ch.mu.Lock()
	sent := ch.sent
	ch.mu.Unlock()
	if want := st.sess.cfg.Retries + 1; sent < want {
		t.Fatalf("%d frames went out; a call made after AbandonCall must run, %d attempts", sent, want)
	}
}

// ConnectContext's context withdraws a call as AbandonCall does, and one
// already done never transmits.
func TestACallWhoseContextIsDoneIsNotMade(t *testing.T) {
	ea, _, ch := newPair()
	st := newStation(t, "N0CALL", ea, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.sess.ConnectContext(ctx, "W1AW"); !errors.Is(err, context.Canceled) {
		t.Errorf("a call on a done context returned %v, want an abandonment", err)
	}
	time.Sleep(50 * time.Millisecond)
	ch.mu.Lock()
	sent := ch.sent
	ch.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d frames went out for a call whose context was done", sent)
	}
}

// AbandonCall stops a probe in flight before its next PING, as it stops a
// call. It used to have no way into a probe at all, so a client that left
// mid-probe left the station probing for up to 45 s on its behalf.
func TestAbandonCallStopsAProbeInFlight(t *testing.T) {
	ea, _, _ := newPair()
	tx := newProbeStation(ea) // nothing at the far end
	st := newStation(t, "SM0ABC", tx, false)
	st.sess.probeWait = 2 * time.Second
	st.sess.probeDeadline = 10 * time.Second

	done := make(chan error, 1)
	go func() { _, err := st.sess.Probe("W1AW"); done <- err }()
	waitFor(t, func() bool { return countType(t, tx, wire.TypePing) == 1 }, "the first PING")
	st.sess.AbandonCall()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the abandoned probe returned %v, want an abandonment", err)
		}
	case <-time.After(time.Second):
		t.Fatal("AbandonCall did not stop the probe; it went on waiting for its answer")
	}
	if n := countType(t, tx, wire.TypePing); n != 1 {
		t.Errorf("%d PINGs went out; the abandoned probe must not send another", n)
	}
}

// A CONNECT retransmits for its whole retry budget. If the client that asked
// for it goes away mid-call, the transmitter must stop at once, not keep
// keying the radio for a station that has vanished — the orphaned session in
// its connecting phase. AbandonCall is how the host interface stops it.
func TestAbandonCallStopsAConnectInFlight(t *testing.T) {
	ea, _, _ := newPair() // no answerer: the call is never acknowledged
	caller := newStation(t, "N0CALL", ea, false)

	done := make(chan error, 1)
	go func() { done <- caller.sess.Connect("W1AW") }()

	waitState(t, caller.sess, StateConnecting)
	caller.sess.AbandonCall()

	// With AckTimeout 300 ms and Retries 4 the un-abandoned budget is ~1.5 s;
	// a cancelled call returns in milliseconds. The gap is the test.
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an abandoned Connect returned success")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("AbandonCall did not stop the connect; it kept transmitting for its full retry budget")
	}
	if st := caller.sess.State(); st != StateIdle {
		t.Errorf("after abandonment the session is %s, not idle", st)
	}
}

// AbandonCall with no call in flight is a no-op, not a panic — hostGone calls
// it unconditionally on every host disconnect.
func TestAbandonCallWithNoCallIsHarmless(t *testing.T) {
	ea, _, _ := newPair()
	s := newStation(t, "N0CALL", ea, false)
	s.sess.AbandonCall()
	s.sess.AbandonCall()
}

// A path that routes through one of this station's own aliases is a loop
// through this station, exactly as one through its primary callsign is. The
// self-hop check used to compare only the primary callsign, so an alias-named
// hop escaped both it and Connect's self-check and a looping route went out.
func TestConnectRefusesAPathThroughOwnAlias(t *testing.T) {
	ea, _, ch := newPair()
	// Primary N0CALL, alias N0CALL-2. A call naming the alias as a relay.
	caller := newStation(t, "N0CALL", ea, false, "N0CALL-2")

	err := caller.sess.Connect("W1AW", "N0CALL-2")
	if err == nil {
		t.Fatal("a path routing through this station's own alias was accepted")
	}
	// The refusal must be the self-hop check firing before anything is sent,
	// not a call that went out through the loop and merely failed to connect.
	if !strings.Contains(err.Error(), "hop in its own path") {
		t.Errorf("refused for the wrong reason: %v", err)
	}
	ch.mu.Lock()
	sent := ch.sent
	ch.mu.Unlock()
	if sent != 0 {
		t.Errorf("a looping route was transmitted: %d frame(s) went out before it was refused", sent)
	}
	if st := caller.sess.State(); st != StateIdle {
		t.Errorf("the looping call left the session in %s, not idle", st)
	}
}
