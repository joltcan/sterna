package ptt

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeKeyer records what reached the transmitter.
type fakeKeyer struct {
	mu       sync.Mutex
	keys     int
	unkeys   int
	keyErr   error
	unkeyErr error
}

func (f *fakeKeyer) Key() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys++
	return f.keyErr
}
func (f *fakeKeyer) Unkey() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unkeys++
	return f.unkeyErr
}
func (f *fakeKeyer) Close() error   { return nil }
func (f *fakeKeyer) String() string { return "fake" }
func (f *fakeKeyer) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys, f.unkeys
}

// The spec string is the whole PTT configuration surface an operator touches,
// and getting it wrong means either a silent transmitter or the wrong device.
func TestOpenSpecParsing(t *testing.T) {
	for _, spec := range []string{"", "none", "NONE"} {
		k, err := Open(spec)
		if err != nil {
			t.Errorf("Open(%q) = %v; an empty or none spec must succeed", spec, err)
			continue
		}
		if k.Key() != nil || k.Unkey() != nil {
			t.Errorf("Open(%q): the none backend must never fail", spec)
		}
	}

	for _, bad := range []string{
		"serial",                  // no device
		"serial:",                 // still no device
		"serial:/dev/ttyUSB0:xyz", // not a modem control line
		"telepathy:/dev/brain",    // unknown backend
	} {
		if _, err := Open(bad); err == nil {
			t.Errorf("Open(%q) should have failed", bad)
		}
	}

	// "vox" is what an operator who wants VOX types first. It is refused, and
	// the refusal has to say what to type instead.
	_, err := Open("vox")
	if err == nil || !strings.Contains(err.Error(), "none (VOX)") || !strings.Contains(err.Error(), "dtr-rts") {
		t.Errorf("Open(\"vox\") = %v; want a refusal listing the forms, none (VOX) among them", err)
	}
}

// The three serial modes exist because real interfaces differ: an AIOC keys on
// DTR asserted with RTS held low, while a Digirig is RTS-only. Silently
// accepting a mode we do not implement would mean a transmitter that never
// keys and no explanation why.
func TestOpenRejectsUnknownSerialMode(t *testing.T) {
	_, err := Open("serial:/dev/ttyUSB0:cts")
	if err == nil {
		t.Fatal("an unimplemented modem control line must be refused")
	}
	if !strings.Contains(err.Error(), "rts") || !strings.Contains(err.Error(), "dtr") {
		t.Errorf("the error should name the modes that do work, got: %v", err)
	}
}

func TestGuardedPassesThroughAndIsIdempotent(t *testing.T) {
	f := &fakeKeyer{}
	g := NewGuarded(f, time.Hour, nil)

	// Keying twice must key the hardware once: the modem may call Key on a
	// path that is already transmitting.
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if keys, _ := f.counts(); keys != 1 {
		t.Errorf("hardware keyed %d times for two Key calls, want 1", keys)
	}

	if err := g.Unkey(); err != nil {
		t.Fatal(err)
	}
	if err := g.Unkey(); err != nil {
		t.Fatal(err)
	}
	if _, unkeys := f.counts(); unkeys != 1 {
		t.Errorf("hardware unkeyed %d times for two Unkey calls, want 1", unkeys)
	}
}

// The guard is a safety interlock: a wedged modem must not be able to hold a
// transmitter down indefinitely. An unattended station that jams its own
// channel is worse than one that is off the air, and many radios will damage
// themselves on a long key-down.
func TestGuardedReleasesAfterTimeout(t *testing.T) {
	f := &fakeKeyer{}
	// Wait on the callback itself. Polling the unkey count and then reading the
	// trip counter is a race: onTrip is invoked after the guard releases its
	// lock, so the transmitter can already be unkeyed while the callback has
	// not run yet. That passes on an idle laptop and fails on a loaded runner.
	tripped := make(chan struct{}, 1)
	g := NewGuarded(f, 50*time.Millisecond, func() { tripped <- struct{}{} })

	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tripped:
	case <-time.After(3 * time.Second):
		t.Fatal("the guard never fired")
	}
	if _, unkeys := f.counts(); unkeys != 1 {
		t.Fatalf("the guard fired but released the transmitter %d times, want 1", unkeys)
	}
}

// Unkeying in good time must not report a trip. The timer and Unkey can reach
// the same instant: the timer commits to its branch, waits for the mutex, then
// finds nothing to do. Reporting that as a trip would tell an operator their
// modem wedged when it behaved perfectly — and an alarm that cries wolf is
// ignored when it finally matters.
//
// This builds that interleaving on purpose instead of hoping a race produces
// it. The test owns the timer, so it knows the guard's goroutine has taken the
// trip branch before Unkey's work runs under the lock.
func TestGuardedTimerThatLosesToUnkeyIsNotATrip(t *testing.T) {
	f := &fakeKeyer{}
	tripped := make(chan struct{}, 1)
	g := NewGuarded(f, time.Hour, func() { tripped <- struct{}{} })
	fire := make(chan time.Time)
	g.after = func(time.Duration) <-chan time.Time { return fire }
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}

	g.mu.Lock()
	// An unbuffered send returns only once the guard's goroutine has received
	// it: from here on it is committed to the trip branch and will block on
	// the mutex this test holds.
	fire <- time.Now()
	// What Unkey does, while the timer waits for the lock.
	close(g.cancel)
	g.cancel = nil
	if err := g.releaseLocked(); err != nil {
		g.mu.Unlock()
		t.Fatal(err)
	}
	g.mu.Unlock()

	// The goroutine now takes the lock, finds the transmitter already
	// released and must do nothing. A regression trips at once and releases a
	// second time; nothing else is running to delay it.
	select {
	case <-tripped:
		t.Fatal("the guard reported a trip for a transmitter Unkey had already released")
	case <-time.After(200 * time.Millisecond):
	}
	if _, unkeys := f.counts(); unkeys != 1 {
		t.Fatalf("transmitter released %d times, want 1", unkeys)
	}
}

// The same race left to the scheduler, as a smoke test: whichever side wins,
// the transmitter is released once and a trip is reported at most once.
func TestGuardedDoesNotTripSpuriously(t *testing.T) {
	for i := 0; i < 200; i++ {
		f := &fakeKeyer{}
		var trips atomic.Int32
		g := NewGuarded(f, 2*time.Millisecond, func() { trips.Add(1) })
		if err := g.Key(); err != nil {
			t.Fatal(err)
		}
		// Race the guard deliberately.
		time.Sleep(2 * time.Millisecond)
		if err := g.Unkey(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)

		if _, unkeys := f.counts(); unkeys > 1 {
			t.Fatalf("iteration %d: transmitter unkeyed %d times", i, unkeys)
		}
		if n := trips.Load(); n > 1 {
			t.Fatalf("iteration %d: onTrip fired %d times", i, n)
		}
	}
}

// A guard with no timeout is a plain pass-through, not a broken one.
func TestGuardedWithoutTimeoutNeverTrips(t *testing.T) {
	f := &fakeKeyer{}
	var trips atomic.Int32
	g := NewGuarded(f, 0, func() { trips.Add(1) })
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if _, unkeys := f.counts(); unkeys != 0 {
		t.Error("a guard with no timeout released the transmitter")
	}
	if trips.Load() != 0 {
		t.Error("a guard with no timeout reported a trip")
	}
	_ = g.Unkey()
}

// Closing must leave the transmitter released whatever state it was in —
// failure paths are exactly when a stuck transmitter does the most damage.
func TestGuardedCloseAlwaysReleases(t *testing.T) {
	f := &fakeKeyer{}
	g := NewGuarded(f, time.Hour, nil)
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if _, unkeys := f.counts(); unkeys != 1 {
		t.Fatalf("Close left the transmitter keyed (unkeys=%d)", unkeys)
	}
}

func TestGuardedStringNamesBothLayers(t *testing.T) {
	g := NewGuarded(&fakeKeyer{}, 30*time.Second, nil)
	s := g.String()
	if !strings.Contains(s, "fake") || !strings.Contains(s, "30s") {
		t.Errorf("String() = %q; should name the backend and the guard timeout", s)
	}
}
