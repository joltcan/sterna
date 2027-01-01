package radio

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
)

// Keyups counts the transmissions that reached the key and no others. The
// link layer reads it around a general call to say whether a call that failed
// transmitted anything, and the host interface starts the interval between
// general calls on that answer: a refusal counted as a keyup would hold a
// client off a channel it never touched, and a keyup not counted would let it
// call again at once.
func TestKeyupsCountsWhatReachedTheKeyAndNothingElse(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.SlotTime = 10 * time.Millisecond
	cfg.Persistence = 1.0
	cfg.TXDelay, cfg.TXTail = time.Millisecond, time.Millisecond
	r := New(cfg, dev, key, fsk.New(), nil)

	// A channel never listened to counts as occupied: carrier sense holds the
	// frame until the context ends, and nothing is keyed.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err := r.Send(ctx, cqFrame(t))
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send into a busy channel = %v, want the carrier-sense wait to hold it", err)
	}
	if got := r.Keyups(); got != 0 {
		t.Fatalf("Keyups = %d after a send carrier sense refused, want 0", got)
	}

	r.sq.mu.Lock()
	r.sq.floor, r.sq.threshold, r.sq.ready = 0.001, 0.002, true
	r.sq.mu.Unlock()

	// Told to stop before it started.
	done, stop := context.WithCancel(context.Background())
	stop()
	if err := r.Send(done, cqFrame(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send on a cancelled context = %v, want context.Canceled", err)
	}
	// Over the transmit-time limit: refused after carrier sense, before the key.
	limit := r.cfg.MaxTransmit
	r.cfg.MaxTransmit = 1
	if err := r.Send(context.Background(), cqFrame(t)); err == nil {
		t.Fatal("a frame over the transmit-time limit was sent")
	}
	r.cfg.MaxTransmit = limit
	if got, keyed := r.Keyups(), key.keys.Load(); got != 0 || keyed != 0 {
		t.Fatalf("Keyups = %d and the keyer was keyed %d times after three refusals, want 0 and 0", got, keyed)
	}

	// One that goes out is one keyup, and a batch is one keyup.
	if err := r.Send(context.Background(), cqFrame(t)); err != nil {
		t.Fatalf("Send on a clear channel: %v", err)
	}
	if err := r.SendBatch(context.Background(), [][]byte{cqFrame(t), cqFrame(t)}); err != nil {
		t.Fatalf("SendBatch on a clear channel: %v", err)
	}
	if got, keyed := r.Keyups(), key.keys.Load(); got != 2 || keyed != 2 {
		t.Fatalf("Keyups = %d and the keyer was keyed %d times after two transmissions, want 2 and 2", got, keyed)
	}
}

// A keyer that fails is counted: by then the transmitter may be on the air,
// and the count backs the claim that nothing went out.
func TestKeyupsCountsAKeyThatFailed(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SlotTime = 10 * time.Millisecond
	cfg.Persistence = 1.0
	cfg.TXDelay, cfg.TXTail = time.Millisecond, time.Millisecond
	r := New(cfg, &recordingDevice{}, failingKeyer{}, fsk.New(), nil)
	r.sq.mu.Lock()
	r.sq.floor, r.sq.threshold, r.sq.ready = 0.001, 0.002, true
	r.sq.mu.Unlock()

	if err := r.Send(context.Background(), cqFrame(t)); err == nil {
		t.Fatal("Send succeeded on a keyer that fails")
	}
	if got := r.Keyups(); got != 1 {
		t.Fatalf("Keyups = %d after a key that failed, want 1", got)
	}
}

type failingKeyer struct{}

func (failingKeyer) Key() error     { return errors.New("the PTT device has gone") }
func (failingKeyer) Unkey() error   { return nil }
func (failingKeyer) Close() error   { return nil }
func (failingKeyer) String() string { return "failing" }
