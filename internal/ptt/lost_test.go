package ptt

import (
	"errors"
	"testing"
	"time"
)

// deadKeyer keys happily and then cannot release, which is what a USB
// interface that re-enumerates mid-transmission looks like from up here.
type deadKeyer struct {
	keys     int
	unkeys   int
	recovers int // release succeeds again from this attempt onwards; 0 means never
}

func (d *deadKeyer) Key() error { d.keys++; return nil }
func (d *deadKeyer) Unkey() error {
	d.unkeys++
	if d.recovers > 0 && d.unkeys >= d.recovers {
		return nil
	}
	return errors.New("the port cannot be reopened")
}
func (d *deadKeyer) Close() error   { return nil }
func (d *deadKeyer) String() string { return "dead" }

// The rule this enforces was paid for on a bench: a Digirig reset under RF from
// the station's own transmission, the release failed, and the radio stayed
// keyed until the cable was physically unplugged. Software could not stop it.
//
// Nothing here can release that transmitter. What it can do is refuse to start
// another one, so a station that has demonstrably lost control of its PTT does
// not go on to key again.
func TestAStationThatCannotUnkeyWillNotKeyAgain(t *testing.T) {
	d := &deadKeyer{}
	g := NewGuarded(d, 0, nil)

	if err := g.Key(); err != nil {
		t.Fatalf("first key: %v", err)
	}
	err := g.Unkey()
	if !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("unkey returned %v; want ErrTransmitterLost", err)
	}
	if !g.Lost() {
		t.Error("the keyer does not report the transmitter as lost")
	}

	// The whole point: no further transmission, ever, on this keyer.
	keysBefore := d.keys
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("keyed again after a failed release, returning %v", err)
	}
	if d.keys != keysBefore {
		t.Error("the key reached the hardware after the transmitter was declared lost")
	}
}

// A device that re-enumerates is unreachable for a moment and then comes back.
// Giving up on the first failure abandons a transmitter that could still have
// been released a second later.
func TestReleaseRetriesWhileTheDeviceComesBack(t *testing.T) {
	d := &deadKeyer{recovers: 3} // the third attempt succeeds
	g := NewGuarded(d, 0, nil)

	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if err := g.Unkey(); err != nil {
		t.Fatalf("unkey gave up while the device was still coming back: %v", err)
	}
	if g.Lost() {
		t.Error("latched as lost even though the release eventually succeeded")
	}
	if err := g.Key(); err != nil {
		t.Errorf("refused to key after a release that did succeed: %v", err)
	}
}

// The guard's own timeout has to latch too. It used to call the inner keyer's
// Unkey directly and ignore the result, so a guard firing into a dead device
// reported a trip and left the station believing it was safe to transmit.
func TestTheGuardLatchesWhenItsOwnReleaseFails(t *testing.T) {
	d := &deadKeyer{}
	tripped := make(chan struct{}, 1)
	g := NewGuarded(d, 50*time.Millisecond, func() { tripped <- struct{}{} })

	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tripped:
	case <-time.After(5 * time.Second):
		t.Fatal("the guard never fired")
	}
	if !g.Lost() {
		t.Fatal("the guard fired into a dead device and did not latch")
	}
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) {
		t.Errorf("keyed again after the guard failed to release, returning %v", err)
	}
}

// A backend with nothing to reopen has nothing to count, and asking it is not
// an error.
func TestABackendThatDoesNotCountReportsNoRecoveries(t *testing.T) {
	if n := Recovered(&noneKeyer{}); n != 0 {
		t.Errorf("none reports %d recovered releases", n)
	}
	if n := NewGuarded(&deadKeyer{}, 0, nil).Recovered(); n != 0 {
		t.Errorf("a guard around a keyer that does not count reports %d", n)
	}
}

// A station that has latched refuses every key and otherwise looks alive, so
// whoever runs it has to be told the moment it happens (security review
// 2026-12-28, L-16). The notice is a channel closed at the latch: not before,
// once, and already closed for whoever asks afterwards.
func TestTheLatchIsAnnouncedOnce(t *testing.T) {
	closed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	// Built bare, as a test elsewhere might: the channel is made on demand.
	for name, g := range map[string]*Guarded{
		"from NewGuarded": NewGuarded(&deadKeyer{}, 0, nil),
		"built by hand":   {inner: &deadKeyer{}},
	} {
		early := g.LostNotify()
		if closed(early) {
			t.Fatalf("%s: announced lost before anything was keyed", name)
		}
		if err := g.Key(); err != nil {
			t.Fatal(err)
		}
		if closed(early) {
			t.Fatalf("%s: announced lost while keyed", name)
		}
		if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
			t.Fatalf("%s: unkey returned %v", name, err)
		}
		if !closed(early) || !closed(g.LostNotify()) || !Lost(g) || !closed(LostNotify(g)) {
			t.Fatalf("%s: latched and not announced", name)
		}
		// Latching is not undone or repeated by what follows: the later
		// attempts each release makes, and the keys it refuses.
		_ = g.Unkey()
		_ = g.Key()
		_ = g.Unkey()
		if !closed(early) {
			t.Fatalf("%s: the announcement was withdrawn", name)
		}
	}
	// Asked only after the latch, the answer is the same.
	g := NewGuarded(&deadKeyer{}, 0, nil)
	_ = g.Key()
	_ = g.Unkey()
	if !closed(g.LostNotify()) {
		t.Fatal("a guard asked after it latched does not say so")
	}
	// A keyer with no latch has nothing to announce.
	if Lost(&deadKeyer{}) || LostNotify(&deadKeyer{}) != nil {
		t.Fatal("a bare keyer reports a latch it does not have")
	}
}
