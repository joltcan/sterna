package radio

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/ptt"
	"github.com/joltcan/sterna/phy/fsk"
)

// lostAckKeyer asserts the line and then, while keyFails is set, reports that
// keying failed: rigctld obeying "T 1" with its reply lost. stuck makes that
// many releases fail first.
type lostAckKeyer struct {
	up       atomic.Bool
	keyFails atomic.Bool
	stuck    atomic.Int32
	unkeys   atomic.Int32
}

func (k *lostAckKeyer) Key() error {
	k.up.Store(true)
	if k.keyFails.Load() {
		return errors.New("rig: reading reply to \"T 1\": i/o timeout")
	}
	return nil
}

func (k *lostAckKeyer) Unkey() error {
	k.unkeys.Add(1)
	if k.stuck.Load() > 0 {
		k.stuck.Add(-1)
		return errors.New("the port cannot be reopened")
	}
	k.up.Store(false)
	return nil
}

func (k *lostAckKeyer) Close() error   { return nil }
func (k *lostAckKeyer) String() string { return "lost ack" }

// deafDevice is a sound card whose playback fails.
type deafDevice struct{ recordingDevice }

func (d *deafDevice) Play([]int16) error { return errors.New("audio: the device is gone") }

func failedKeyRadio(dev interface {
	Capture(context.Context) (<-chan []int16, error)
	Play([]int16) error
	Close() error
	String() string
}, key ptt.Keyer) (*Radio, *syncBuffer) {
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: nothing captures
	cfg.Persistence = 1.0
	r := New(cfg, dev, key, fsk.New(), nil)
	log := &syncBuffer{}
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	return r, log
}

func (r *Radio) isTransmitting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.transmitting
}

// A transmission whose key fails ends unkeyed, says so to its caller and
// leaves the receiver listening again. With a bare keyer this held before
// 2026-12-27, since the release is deferred whatever happens; it is pinned
// here because the next test is the same send through the guard, where it did
// not hold.
func TestASendWhoseKeyFailsEndsUnkeyed(t *testing.T) {
	key := &lostAckKeyer{}
	key.keyFails.Store(true)
	r, _ := failedKeyRadio(&recordingDevice{}, key)
	err := r.Send(context.Background(), []byte("a frame"))
	if err == nil || !strings.Contains(err.Error(), "keying transmitter") {
		t.Fatalf("send returned %v; want the keying error", err)
	}
	if key.up.Load() {
		t.Error("the transmitter was left keyed")
	}
	if r.isTransmitting() {
		t.Error("the radio still believes it is transmitting, so it hears nothing")
	}
}

// The same through the guard cmd/sterna wraps every keyer in. Found by audit
// on 2026-12-27: the guard took a failed key to mean an unkeyed transmitter,
// so the release this send defers stopped at the guard and the rig stayed
// keyed.
func TestASendWhoseKeyFailsEndsUnkeyedThroughTheGuard(t *testing.T) {
	key := &lostAckKeyer{}
	key.keyFails.Store(true)
	dev := &recordingDevice{}
	r, _ := failedKeyRadio(dev, ptt.NewGuarded(key, time.Hour, nil))
	if err := r.Send(context.Background(), []byte("a frame")); err == nil {
		t.Fatal("send reported success although keying failed")
	}
	if key.up.Load() {
		t.Fatal("the transmitter was left keyed")
	}
	if r.isTransmitting() {
		t.Error("the radio still believes it is transmitting")
	}
	if n := dev.plays.Load(); n != 0 {
		t.Errorf("audio was played %d times into a transmitter that did not key", n)
	}
	// And the station is not latched: the next send goes out.
	key.keyFails.Store(false)
	if err := r.Send(context.Background(), []byte("a frame")); err != nil {
		t.Fatalf("the send after a failed key that was released: %v", err)
	}
	if key.up.Load() || dev.plays.Load() != 1 {
		t.Errorf("after the next send: keyed=%v, plays=%d", key.up.Load(), dev.plays.Load())
	}
}

// A transmission whose audio fails ends unkeyed too.
func TestASendWhosePlaybackFailsEndsUnkeyed(t *testing.T) {
	key := &lostAckKeyer{}
	r, _ := failedKeyRadio(&deafDevice{}, ptt.NewGuarded(key, time.Hour, nil))
	err := r.Send(context.Background(), []byte("a frame"))
	if err == nil || !strings.Contains(err.Error(), "the device is gone") {
		t.Fatalf("send returned %v; want the playback error", err)
	}
	if key.up.Load() {
		t.Error("the transmitter was left keyed")
	}
	if r.isTransmitting() {
		t.Error("the radio still believes it is transmitting")
	}
}

// A release that fails is reported. It used to be discarded: the send
// returned nil and the log showed an ordinary transmission for a radio that
// may still have been keyed.
func TestAReleaseThatFailsIsReported(t *testing.T) {
	const line = "the transmitter could not be released"
	key := &lostAckKeyer{}
	key.stuck.Store(1)
	r, log := failedKeyRadio(&recordingDevice{}, key)
	err := r.Send(context.Background(), []byte("a frame"))
	if err == nil || !strings.Contains(err.Error(), "releasing transmitter") {
		t.Errorf("send returned %v; want the release error", err)
	}
	if !strings.Contains(log.String(), "level=ERROR") || !strings.Contains(log.String(), line) {
		t.Errorf("the failed release is not in the log:\n%s", log.String())
	}
	if r.isTransmitting() {
		t.Error("the radio still believes it is transmitting")
	}

	// A release that goes through says nothing.
	before := strings.Count(log.String(), line)
	if err := r.Send(context.Background(), []byte("a frame")); err != nil {
		t.Fatalf("the next send: %v", err)
	}
	if strings.Count(log.String(), line) != before {
		t.Errorf("a release that went through was logged as failed:\n%s", log.String())
	}
}

// Through the guard, a key that fails and cannot be released reports the
// latch once, not once for each layer that saw it.
func TestAFailedKeyThatCannotBeReleasedIsReportedOnce(t *testing.T) {
	key := &lostAckKeyer{}
	key.keyFails.Store(true)
	key.stuck.Store(100)
	g := ptt.NewGuarded(key, time.Hour, nil)
	r, log := failedKeyRadio(&recordingDevice{}, g)
	err := r.Send(context.Background(), []byte("a frame"))
	if !errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("send returned %v; want the latch", err)
	}
	if n := strings.Count(err.Error(), "will not key again"); n != 1 {
		t.Errorf("the latch is named %d times in: %v", n, err)
	}
	if !strings.Contains(log.String(), "level=ERROR") {
		t.Errorf("nothing at error level in the log:\n%s", log.String())
	}
	if r.isTransmitting() {
		t.Error("the radio still believes it is transmitting")
	}
	// Four spaced attempts by the guard, and the one this send defers.
	if n := key.unkeys.Load(); n != 5 {
		t.Errorf("%d release attempts reached the keyer, want 5", n)
	}
}
