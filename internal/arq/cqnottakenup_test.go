package arq

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// heldTransceiver is a counting radio whose first Send does not return until
// it is released: the run loop is inside one transmission for as long as the
// test wants, the way it is inside carrier sense on a channel that does not
// clear.
type heldTransceiver struct {
	countingTransceiver
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (h *heldTransceiver) Send(ctx context.Context, frame []byte) error {
	h.once.Do(func() {
		close(h.entered)
		<-h.release
	})
	return h.countingTransceiver.Send(ctx, frame)
}

// A general call that waited its two minutes without the run loop taking it
// up transmitted nothing, says so, and was never announced: the host
// interface must not start the interval between general calls from it, and
// docs/TNC.md says such a call has no PENDING and CANCELPENDING around it.
//
// Removing the mark from the timeout in do() left every other test passing,
// because nothing could wait the two minutes.
func TestAGeneralCallTheBusyRunLoopNeverTookUpTransmittedNothing(t *testing.T) {
	tx := &heldTransceiver{
		countingTransceiver: countingTransceiver{inbox: make(chan []byte)},
		entered:             make(chan struct{}),
		release:             make(chan struct{}),
	}
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.requestWait = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx) }()

	// The first call holds the run loop inside its transmission.
	first := make(chan error, 1)
	go func() { first <- s.SendCQ("NARROW") }()
	select {
	case <-tx.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the first general call never reached the radio")
	}
	before := tx.Keyups()

	err = s.SendCQ("NARROW")
	if err == nil {
		t.Fatal("a general call made of a run loop that never took it up succeeded")
	}
	if !errors.Is(err, ErrNotKeyed) {
		t.Errorf("SendCQ = %v, want it marked ErrNotKeyed: the request was never handed to the "+
			"run loop, so nothing was transmitted for it", err)
	}
	if want := "arq: cq request timed out"; err.Error() != want {
		t.Errorf("SendCQ = %q, want %q: the mark must not change what the error says", err, want)
	}
	if got := tx.Keyups(); got != before {
		t.Errorf("the radio keyed %d times for a call that was never taken up", got-before)
	}

	close(tx.release)
	if err := <-first; err != nil {
		t.Fatalf("the first general call: %v", err)
	}
	cancel()
	if err := <-ran; err != nil {
		t.Fatalf("Run returned %v on a stop", err)
	}
	// Every event of the run, now that the loop has closed the channel: one
	// bracket, the first call's.
	pending, released := 0, 0
	for ev := range s.Events() {
		switch ev.Kind {
		case EventPending:
			pending++
		case EventCancelPending:
			released++
		}
	}
	if pending != 1 || released != 1 {
		t.Errorf("%d PENDING and %d CANCELPENDING for two general calls of which the run loop "+
			"took up one; want 1 and 1", pending, released)
	}
}

// A request the run loop takes up after the station was told to stop is not
// run, and says that nothing was transmitted for it.
//
// The run loop's select can take a request with the cancellation ready beside
// it. That is a race the scheduler decides, so the answer is tested where it
// is made; the test below this one runs the race itself.
func TestARequestTakenUpAfterTheStopIsNotRunAndSaysSo(t *testing.T) {
	tx := &countingTransceiver{inbox: make(chan []byte)}
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = s.answer(ctx, request{kind: "cq", arg: "NARROW", reply: make(chan error, 1)})
	if !errors.Is(err, ErrNotKeyed) {
		t.Errorf("a general call taken up after the stop = %v, want it marked ErrNotKeyed", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a general call taken up after the stop = %v, which is no longer a cancellation", err)
	}
	if got := tx.Keyups(); got != 0 {
		t.Errorf("the radio keyed %d times for a request taken up after the stop", got)
	}
	select {
	case ev := <-s.Events():
		t.Errorf("event %v for a request that was not run", ev.Kind)
	default:
	}
}

// The same through the run loop, as a race: a general call made as the
// station is told to stop either goes out, or is answered as not keyed by
// whichever of the two places sees the stop. It never fails unmarked with
// nothing transmitted.
func TestAGeneralCallRacingTheStopIsSentOrMarkedNotKeyed(t *testing.T) {
	sent, marked := 0, 0
	for i := 0; i < 300; i++ {
		tx := &countingTransceiver{inbox: make(chan []byte)}
		cfg := DefaultConfig()
		cfg.MyCall = "SM0ABC"
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		ran := make(chan error, 1)
		go func() { ran <- s.Run(ctx) }()
		go func() {
			for range s.Events() {
			}
		}()
		go cancel()
		err = s.SendCQ("NARROW")
		cancel()
		<-ran
		switch {
		case err == nil:
			sent++
		case errors.Is(err, ErrNotKeyed) && tx.Keyups() == 0:
			marked++
		default:
			t.Fatalf("round %d: SendCQ = %v with %d keyups: a call that transmitted nothing "+
				"must be marked ErrNotKeyed", i, err, tx.Keyups())
		}
	}
	t.Logf("of 300 calls racing the stop: %d sent, %d marked as having keyed nothing", sent, marked)
}
