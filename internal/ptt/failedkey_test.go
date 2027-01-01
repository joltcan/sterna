package ptt

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// halfKeyer is a keyer whose Key asserts the line and then reports failure,
// which is what rigctld looks like when it obeys "T 1" and its reply is lost,
// and what a USB control transfer looks like when the device acted on it and
// the acknowledgement never arrived. up is what the radio sees.
type halfKeyer struct {
	up     bool
	keys   int
	unkeys int
	keyErr error
	stuck  int // this many releases fail before one works; negative means every one
}

var errReplyLost = errors.New("rig: reading reply to \"T 1\": i/o timeout")

func (h *halfKeyer) Key() error {
	h.keys++
	h.up = true
	return h.keyErr
}

func (h *halfKeyer) Unkey() error {
	h.unkeys++
	if h.stuck != 0 {
		if h.stuck > 0 {
			h.stuck--
		}
		return errors.New("the release did not go through")
	}
	h.up = false
	return nil
}

func (h *halfKeyer) Close() error   { return nil }
func (h *halfKeyer) String() string { return "half" }

// A Key that fails is not a Key that did nothing. Found by audit on
// 2026-12-27: the guard took the error to mean "not keyed", armed no timer
// and remembered nothing, so the Unkey that every caller sends afterwards
// returned early without reaching the keyer, and a rig keyed by a "T 1" whose
// reply was lost stayed keyed until the next full transmission or Close.
func TestAKeyThatFailsIsReleasedAtOnce(t *testing.T) {
	h := &halfKeyer{keyErr: errReplyLost}
	g := NewGuarded(h, time.Hour, nil)

	err := g.Key()
	if !errors.Is(err, errReplyLost) {
		t.Fatalf("key returned %v; want the keyer's own error", err)
	}
	if h.up {
		t.Fatal("the key failed and the transmitter was left keyed")
	}
	if errors.Is(err, ErrTransmitterLost) || g.Lost() {
		t.Errorf("the release went through and the station latched anyway: %v", err)
	}

	// The keyer works again: nothing about a failed key that was released
	// stops the next transmission.
	h.keyErr = nil
	if err := g.Key(); err != nil {
		t.Fatalf("key after a failed key that was released: %v", err)
	}
	if !h.up {
		t.Fatal("the next key did not reach the keyer")
	}
	if err := g.Unkey(); err != nil || h.up {
		t.Fatalf("unkey returned %v, keyed=%v", err, h.up)
	}
}

// The Unkey a caller sends after a failed Key is safe, and where the guard's
// own release already went through it has nothing left to do.
func TestUnkeyAfterAFailedKeyIsSafe(t *testing.T) {
	h := &halfKeyer{keyErr: errReplyLost}
	g := NewGuarded(h, time.Hour, nil)
	_ = g.Key()
	if err := g.Unkey(); err != nil {
		t.Errorf("unkey after a failed key returned %v", err)
	}
	if h.up {
		t.Error("the transmitter is keyed after key failed and unkey returned")
	}
}

// Where the release after a failed Key fails too, the station is in exactly
// the state a failed Unkey leaves it in: it reports both errors and does not
// key again.
func TestAFailedKeyThatCannotBeReleasedLatches(t *testing.T) {
	h := &halfKeyer{keyErr: errReplyLost, stuck: -1}
	g := NewGuarded(h, time.Hour, nil)

	err := g.Key()
	if !errors.Is(err, errReplyLost) {
		t.Errorf("the key error is missing from %v", err)
	}
	if !errors.Is(err, ErrTransmitterLost) {
		t.Errorf("the failed release is missing from %v", err)
	}
	if !strings.Contains(err.Error(), "the release did not go through") {
		t.Errorf("the release's own error is missing from %v", err)
	}
	if !g.Lost() {
		t.Fatal("a failed key that could not be released did not latch")
	}
	keys := h.keys
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) || h.keys != keys {
		t.Errorf("keyed again after the latch: %v, %d keys reached the keyer", err, h.keys-keys)
	}
}

// Once latched, an Unkey still reaches the keyer: the release has not
// succeeded, and the device may have come back since. It used to return
// early, so nothing short of Close's inner call ever tried again. One attempt
// and no waiting, since the four spaced ones have been spent; the latch stays
// whatever the answer, because it is cleared by a restart and not by hope.
func TestUnkeyKeepsTryingAfterTheLatch(t *testing.T) {
	h := &halfKeyer{keyErr: errReplyLost, stuck: 5}
	g := NewGuarded(h, time.Hour, nil)
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("key returned %v; want the latch", err)
	}
	if h.unkeys != 4 {
		t.Fatalf("%d release attempts before the latch, want 4", h.unkeys)
	}

	// The fifth attempt fails like the four before it.
	began := time.Now()
	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
		t.Errorf("an unkey that failed again returned %v", err)
	}
	if h.unkeys != 5 {
		t.Fatalf("unkey after the latch made %d attempts at the keyer, want 1", h.unkeys-4)
	}
	if d := time.Since(began); d > 400*time.Millisecond {
		t.Errorf("unkey after the latch took %s: it must not wait between attempts again", d)
	}

	// The device is back: the sixth goes through.
	if err := g.Unkey(); err != nil {
		t.Errorf("unkey returned %v although the release went through", err)
	}
	if h.up {
		t.Error("the transmitter is still keyed")
	}
	if !g.Lost() {
		t.Error("a late release cleared the latch")
	}
	// And then there is nothing left to release.
	if err := g.Unkey(); err != nil || h.unkeys != 6 {
		t.Errorf("unkey after the late release: %v, %d attempts", err, h.unkeys)
	}
}

// The same for a release that failed after an ordinary key.
func TestUnkeyKeepsTryingAfterAFailedRelease(t *testing.T) {
	d := &deadKeyer{recovers: 6}
	g := NewGuarded(d, 0, nil)
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("unkey returned %v; want the latch", err)
	}
	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) || d.unkeys != 5 {
		t.Errorf("second unkey: %v after %d attempts, want a fifth that fails", err, d.unkeys)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if d.unkeys != 6 {
		t.Errorf("close made %d attempts in all, want the sixth", d.unkeys)
	}
}

// A failed key arms no timer and leaves none behind: the guard must not fire
// later into a transmitter that was never left keyed and call it a trip.
func TestAFailedKeyDoesNotTripTheGuardLater(t *testing.T) {
	h := &halfKeyer{keyErr: errReplyLost}
	fired := make(chan time.Time, 1)
	tripped := make(chan struct{}, 1)
	g := NewGuarded(h, time.Hour, func() { tripped <- struct{}{} })
	g.after = func(time.Duration) <-chan time.Time { return fired }
	_ = g.Key()
	fired <- time.Now()
	select {
	case <-tripped:
		t.Fatal("the guard tripped after a key that failed and was released")
	case <-time.After(100 * time.Millisecond):
	}
}
