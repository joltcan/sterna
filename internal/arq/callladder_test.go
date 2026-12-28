package arq

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// ladderCaller is a calling station at the shipped settings that bear on a
// call and on the ladder: a QAM16-3/4 ceiling, adapting, Retries 5. Only the
// wait for an answer is shortened.
func ladderCaller(t *testing.T, e *openEndpoint) *station {
	t.Helper()
	cfg := DefaultConfig()
	if cfg.Retries != 5 {
		t.Fatalf("the default is %d retries: this test is written for the shipped 5", cfg.Retries)
	}
	cfg.MyCall = "SM0ABC"
	cfg.AckTimeout = 40 * time.Millisecond
	cfg.Adapt = true
	cfg.MaxPayload = e.maximum
	sess, err := New(cfg, e)
	if err != nil {
		t.Fatal(err)
	}
	return runStation(t, sess)
}

// transmissions is how many transmissions e has made.
func transmissions(e *openEndpoint) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.txs
}

// keyupsOf waits until e has made n transmissions.
func keyupsOf(t *testing.T, e *openEndpoint, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for transmissions(e) < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %d transmissions after 5 s, want %d", transmissions(e), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A call that opens no session leaves the ladder on the rung it found it on.
//
// Each unanswered CONNECT steps the ladder down, so that a call answered late
// opens its session low. A call nobody answered left it there: four silences
// take a QAM16-3/4 ceiling to BPSK-1/2, nothing at that ceiling moves the
// ladder between sessions, and the next session, with any station, opened at
// the bottom and had to climb (rater.giveBack has what that cost).
func TestACallThatOpensNoSessionGivesTheLadderBack(t *testing.T) {
	refusal := &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "SM0ABC", Reason: wire.ReasonBusy}
	for _, c := range []struct {
		name string
		end  func(t *testing.T, ea *endpoint, tx *openEndpoint, s *Session)
	}{
		{"nobody answered", func(*testing.T, *endpoint, *openEndpoint, *Session) {}},
		{"refused after two attempts drew nothing", func(t *testing.T, ea *endpoint, tx *openEndpoint, _ *Session) {
			keyupsOf(t, tx, 3)
			hear(t, ea, refusal)
		}},
		{"withdrawn after two attempts drew nothing", func(t *testing.T, _ *endpoint, tx *openEndpoint, s *Session) {
			keyupsOf(t, tx, 3)
			s.AbandonCall()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx := newOpen(ea, "QAM16-3/4", nil)
			caller := ladderCaller(t, tx)

			done := make(chan error, 1)
			go func() { done <- caller.sess.Connect("W1AW") }()
			c.end(t, ea, tx, caller.sess)
			if err := callReturns(t, done, 10*time.Second); err == nil {
				t.Fatal("a call that was not answered succeeded")
			}
			if at := tx.TxMode(); at != "QAM16-3/4" {
				t.Errorf("the call left the ladder at %s after %d transmissions, want the QAM16-3/4 it found it on",
					at, transmissions(tx))
			}
		})
	}
}

// A call answered after attempts that drew nothing still opens its session
// lower: those silences are about the station now in session.
func TestACallAnsweredLateStillOpensItsSessionLower(t *testing.T) {
	ea, eb, ch := newPair()
	tx := newOpen(ea, "QAM16-3/4", nil)
	caller := ladderCaller(t, tx)
	answerer := openStation(t, "W1AW", newOpen(eb, "QAM16-3/4", nil), 4, true)

	ch.drop(3) // the first attempt's ID and CONNECT, and the second's CONNECT
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("the call failed: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	if n := transmissions(tx); n != 3 {
		t.Fatalf("the call took %d attempts, want 3", n)
	}
	if at := tx.TxMode(); at != "QPSK-3/4" {
		t.Errorf("the session opened with the ladder at %s, want QPSK-3/4: "+
			"two rungs under the ceiling, one for each attempt that drew nothing", at)
	}
}
