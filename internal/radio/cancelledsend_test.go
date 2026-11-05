package radio

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
)

// A send on a context that is already done keys nothing, even on a clear
// channel. Carrier sense looked at the context only after a draw it lost, so
// with the first slot clear such a send went out anyway: a caller that had
// been told to stop transmitted or not by chance.
func TestASendOnACancelledContextKeysNothing(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.SlotTime = 10 * time.Millisecond
	cfg.Persistence = 1.0 // a clear slot always transmits, so only the context can hold it
	r := New(cfg, dev, key, fsk.New(), nil)
	r.sq.mu.Lock()
	r.sq.floor, r.sq.threshold, r.sq.ready = 0.001, 0.002, true
	r.sq.mu.Unlock()
	if r.Busy() {
		t.Fatal("the channel should read clear, or this test proves nothing")
	}

	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Send(done, []byte("told to stop")); !errors.Is(err, context.Canceled) {
		t.Errorf("Send on a cancelled context = %v, want context.Canceled", err)
	}
	if n := key.keys.Load(); n != 0 {
		t.Errorf("the transmitter was keyed %d times for a send whose context was done", n)
	}

	// The same send on a live context goes out, so the refusal above was the
	// context's and not the channel's.
	if err := r.Send(context.Background(), []byte("still wanted")); err != nil {
		t.Fatalf("Send on a live context over a clear channel = %v", err)
	}
	if n := key.keys.Load(); n != 1 {
		t.Errorf("the transmitter was keyed %d times for one live send, want 1", n)
	}
}
