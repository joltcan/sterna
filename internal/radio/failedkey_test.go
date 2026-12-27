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

// droppedIdleKeyer is a serial or CM108 keyer whose device fell off USB
// while nothing was keyed and is back under its name. While dead is set the
// key fails on the dead handle, and the release that follows a failed key
// reopens the device and counts itself recovered, as the real keyers do.
type droppedIdleKeyer struct {
	dead      atomic.Bool
	up        atomic.Bool
	recovered atomic.Int32
}

func (k *droppedIdleKeyer) Key() error {
	if k.dead.Load() {
		return errors.New("input/output error")
	}
	k.up.Store(true)
	return nil
}

func (k *droppedIdleKeyer) Unkey() error {
	if k.dead.Swap(false) {
		k.recovered.Add(1)
	}
	k.up.Store(false)
	return nil
}

func (k *droppedIdleKeyer) Close() error   { return nil }
func (k *droppedIdleKeyer) String() string { return "dropped while idle" }
func (k *droppedIdleKeyer) Recovered() int { return int(k.recovered.Load()) }

// An interface that dropped while idle is not reported as one that dropped
// while keyed.
//
// Since 2026-12-27 a failed key is released, and on a device that had gone
// away that release reopens it and is counted as recovered. The station log
// read the rise the only way it could arise before: "dropped while the
// transmitter was keyed ... this transmission was released only after its
// device was reopened", for a transmission that keyed nothing and played
// nothing (found in review of that change). Bare and through the guard,
// which is where the release after a failed key comes from in a station.
func TestAKeyThatFailsOnADroppedInterfaceIsNotLoggedAsDroppedWhileKeyed(t *testing.T) {
	const whileKeyed = "dropped while the transmitter was keyed"
	const whileIdle = "had dropped before this transmission was keyed"
	for _, guarded := range []bool{false, true} {
		inner := &droppedIdleKeyer{}
		inner.dead.Store(true)
		var key ptt.Keyer = inner
		if guarded {
			key = ptt.NewGuarded(inner, time.Hour, nil)
		}
		dev := &recordingDevice{}
		r, log := failedKeyRadio(dev, key)
		err := r.Send(context.Background(), []byte("a frame"))
		if err == nil || !strings.Contains(err.Error(), "keying transmitter") {
			t.Fatalf("guarded=%v: send returned %v; want the keying error", guarded, err)
		}
		if n := dev.plays.Load(); n != 0 {
			t.Errorf("guarded=%v: audio was played %d times after a key that failed", guarded, n)
		}
		if strings.Contains(log.String(), whileKeyed) {
			t.Errorf("guarded=%v: a drop while idle is logged as a drop while keyed:\n%s", guarded, log.String())
		}
		if got := strings.Count(log.String(), whileIdle); got != 1 {
			t.Errorf("guarded=%v: the drop while idle is in the log %d times, want 1:\n%s", guarded, got, log.String())
		}
		if !strings.Contains(log.String(), "level=WARN") || !strings.Contains(log.String(), "recovered_releases=1") {
			t.Errorf("guarded=%v: want a warning carrying the keyer's count:\n%s", guarded, log.String())
		}

		// The device is back: the next transmission is an ordinary one and
		// says nothing of either kind.
		before := log.String()
		if err := r.Send(context.Background(), []byte("a frame")); err != nil {
			t.Fatalf("guarded=%v: the send after the reopen: %v", guarded, err)
		}
		if dev.plays.Load() != 1 || inner.up.Load() {
			t.Errorf("guarded=%v: after the next send: plays=%d, keyed=%v", guarded, dev.plays.Load(), inner.up.Load())
		}
		if log.String() != before {
			t.Errorf("guarded=%v: an ordinary transmission added to the log:\n%s", guarded, log.String()[len(before):])
		}
	}
}

// returningKeyer keys every time. While gone is set its releases fail, the
// device having dropped while keyed; the first release after it is cleared
// goes through on a reopened device and is counted, as the real keyers do.
type returningKeyer struct {
	up        atomic.Bool
	gone      atomic.Bool
	wasGone   atomic.Bool
	recovered atomic.Int32
}

func (k *returningKeyer) Key() error { k.up.Store(true); return nil }

func (k *returningKeyer) Unkey() error {
	if k.gone.Load() {
		k.wasGone.Store(true)
		return errors.New("the port cannot be reopened")
	}
	if k.wasGone.Swap(false) {
		k.recovered.Add(1)
	}
	k.up.Store(false)
	return nil
}

func (k *returningKeyer) Close() error   { return nil }
func (k *returningKeyer) String() string { return "returning" }
func (k *returningKeyer) Recovered() int { return int(k.recovered.Load()) }

// The other way a release can need a reopen after a key that failed: the
// guard had latched on a transmitter it could not release, the key failed
// because of the latch, and the one attempt each later release makes found
// the device back. That transmitter may have been keyed all the while, so
// "nothing was sent" would be the wrong thing to say about it.
func TestALatchedTransmitterReleasedLaterIsNotLoggedAsADropWhileIdle(t *testing.T) {
	const whileIdle = "had dropped before this transmission was keyed"
	const late = "could not be released earlier has now been released"
	inner := &returningKeyer{}
	r, log := failedKeyRadio(&recordingDevice{}, ptt.NewGuarded(inner, time.Hour, nil))

	inner.gone.Store(true)
	if err := r.Send(context.Background(), []byte("a frame")); !errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("the send whose release failed returned %v; want the latch", err)
	}
	if !inner.up.Load() {
		t.Fatal("the stand-in released although its device was gone")
	}

	inner.gone.Store(false)
	if err := r.Send(context.Background(), []byte("a frame")); !errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("the send after the latch returned %v; want the latch", err)
	}
	if inner.up.Load() {
		t.Fatal("the release after the latch did not reach the device that came back")
	}
	if strings.Contains(log.String(), whileIdle) {
		t.Errorf("a transmitter left keyed is logged as an interface that dropped while idle:\n%s", log.String())
	}
	if got := strings.Count(log.String(), late); got != 1 {
		t.Errorf("the late release is in the log %d times, want 1:\n%s", got, log.String())
	}

	// Released now, and still latched: later sends are refused and have
	// nothing more to say about the release.
	before := strings.Count(log.String(), late)
	if err := r.Send(context.Background(), []byte("a frame")); !errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("a later send returned %v; want the latch", err)
	}
	if strings.Count(log.String(), late) != before {
		t.Errorf("the late release was logged again:\n%s", log.String())
	}
}
