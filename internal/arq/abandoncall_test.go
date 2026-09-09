package arq

import (
	"testing"
	"time"
)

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
