package arq

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// ladderCaller is a calling station at the shipped settings that bear on a
// call and on the ladder: a QAM16-3/4 ceiling, adapting, Retries 5. Only the
// wait for an answer is shortened.
func ladderCaller(t *testing.T, e Transceiver, maximum int) *station {
	t.Helper()
	cfg := DefaultConfig()
	if cfg.Retries != 5 {
		t.Fatalf("the default is %d retries: this test is written for the shipped 5", cfg.Retries)
	}
	cfg.MyCall = "SM0ABC"
	cfg.AckTimeout = 40 * time.Millisecond
	cfg.Adapt = true
	cfg.MaxPayload = maximum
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

// refusingOpen is an openEndpoint whose nth transmission the radio refuses,
// nothing keyed: carrier sense giving up on a channel that never cleared.
type refusingOpen struct {
	*openEndpoint
	mu   sync.Mutex
	made int
	nth  int
}

func (f *refusingOpen) refused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made++
	return f.made == f.nth
}

func (f *refusingOpen) Send(ctx context.Context, frame []byte) error {
	if f.refused() {
		return errChannelBusy
	}
	return f.openEndpoint.Send(ctx, frame)
}

func (f *refusingOpen) SendBatch(ctx context.Context, frames [][]byte) error {
	if f.refused() {
		return errChannelBusy
	}
	return f.openEndpoint.SendBatch(ctx, frames)
}

func (f *refusingOpen) SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error {
	if f.refused() {
		return errChannelBusy
	}
	return f.openEndpoint.SendBatchAt(ctx, frames, modes)
}

// A call that opens no session leaves the ladder on the rung it found it on,
// and the rate controller counting what it was counting.
//
// Each unanswered CONNECT steps the ladder down, so that a call answered late
// opens its session low. A call nobody answered left it there: four silences
// take a QAM16-3/4 ceiling to BPSK-1/2, nothing at that ceiling moves the
// ladder between sessions, and the next session, with any station, opened at
// the bottom and had to climb (rater.giveBack has what that cost).
//
// The counters matter as the rung does: a silence that steps the ladder also
// shortens the clean run the next probe upward needs (rater.silence), and a
// ladder put back with that still shortened would let the next session probe
// above the rung it was given back on half the evidence.
func TestACallThatOpensNoSessionGivesTheLadderBack(t *testing.T) {
	for _, c := range []struct {
		name string
		// refuse is the transmission the radio turns away, 0 for none.
		refuse int
		end    func(t *testing.T, ea *endpoint, tx *openEndpoint, s *Session)
	}{
		{"nobody answered", 0, func(*testing.T, *endpoint, *openEndpoint, *Session) {}},
		{"refused after two attempts drew nothing", 0, func(t *testing.T, ea *endpoint, tx *openEndpoint, s *Session) {
			keyupsOf(t, tx, 3)
			// Citing the call, or the call does not take it for its refusal.
			hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "SM0ABC", Session: s.SessionID(), Reason: wire.ReasonBusy})
		}},
		{"withdrawn after two attempts drew nothing", 0, func(t *testing.T, _ *endpoint, tx *openEndpoint, s *Session) {
			keyupsOf(t, tx, 3)
			s.AbandonCall()
		}},
		{"a transmission the radio refused after two attempts drew nothing", 3,
			func(*testing.T, *endpoint, *openEndpoint, *Session) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx := newOpen(ea, "QAM16-3/4", nil)
			var radio Transceiver = tx
			if c.refuse > 0 {
				radio = &refusingOpen{openEndpoint: tx, nth: c.refuse}
			}
			caller := ladderCaller(t, radio, tx.maximum)
			// Read before the call and after it has returned, never during:
			// the controller belongs to the run loop while a call is made.
			before := *caller.sess.rate

			done := make(chan error, 1)
			go func() { done <- caller.sess.Connect("W1AW") }()
			c.end(t, ea, tx, caller.sess)
			err := callReturns(t, done, 10*time.Second)
			if err == nil {
				t.Fatal("a call that was not answered succeeded")
			}
			if c.refuse > 0 && !errors.Is(err, errChannelBusy) {
				t.Fatalf("the call returned %v, want the radio's refusal", err)
			}
			if n := transmissions(tx); n < 2 {
				t.Fatalf("the call ended after %d transmissions: no CONNECT went unanswered, "+
					"so nothing stepped the ladder and the test shows nothing", n)
			}
			if at := tx.TxMode(); at != "QAM16-3/4" {
				t.Errorf("the call left the ladder at %s after %d transmissions, want the QAM16-3/4 it found it on",
					at, transmissions(tx))
			}
			after := *caller.sess.rate
			if after.need != before.need || after.quiet != before.quiet || after.sent != before.sent ||
				after.ok != before.ok || after.clean != before.clean {
				t.Errorf("the call left the controller needing a clean run of %d (quiet %d, sent %d, ok %d, clean %d), "+
					"want what it found: %d (quiet %d, sent %d, ok %d, clean %d)",
					after.need, after.quiet, after.sent, after.ok, after.clean,
					before.need, before.quiet, before.sent, before.ok, before.clean)
			}
			if after.probing != before.probing || after.opening != before.opening ||
				after.trial != before.trial || after.from != before.from {
				t.Errorf("the call left the controller probing=%v opening=%v trial=%v from=%q, want %v %v %v %q",
					after.probing, after.opening, after.trial, after.from,
					before.probing, before.opening, before.trial, before.from)
			}
		})
	}
}

// A call answered after attempts that drew nothing still opens its session
// lower: those silences are about the station now in session.
func TestACallAnsweredLateStillOpensItsSessionLower(t *testing.T) {
	ea, eb, ch := newPair()
	tx := newOpen(ea, "QAM16-3/4", nil)
	caller := ladderCaller(t, tx, tx.maximum)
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

// Above a QAM16-3/4 ceiling what a failed call gives back is the opening
// rung, not the rung the station held before it.
//
// There a session opens at QAM16-3/4 whatever the ladder held (rater.begin),
// and the call has moved the ladder to it before its first CONNECT. That is
// the rung the unanswered CONNECTs stepped down from, so that is where their
// steps are undone to: the next call would begin there anyway.
func TestAboveTheOpeningCeilingAFailedCallGivesBackTheOpeningRung(t *testing.T) {
	ea, _, _ := newPair()
	tx := newOpen(ea, "QAM64-3/4", nil)
	for tx.TxMode() != "QPSK-3/4" {
		if !tx.StepDown() {
			t.Fatal("no QPSK-3/4 under a QAM64-3/4 ceiling")
		}
	}
	caller := ladderCaller(t, tx, tx.maximum)
	if err := caller.sess.Connect("W1AW"); err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	if n := transmissions(tx); n != 6 {
		t.Fatalf("the call made %d transmissions, want the 6 of the shipped retries", n)
	}
	if at := tx.TxMode(); at != "QAM16-3/4" {
		t.Errorf("the call left the ladder at %s, want QAM16-3/4, the rung its data would have opened at", at)
	}
}
