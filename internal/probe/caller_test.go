package probe

import (
	"errors"
	"testing"
	"time"
)

// One operator request at a time. A probe is cheap to ask for and expensive to
// answer, so a queue of them spends somebody else's airtime as well as this
// station's.
func TestOnlyOneProbeRunsAtATime(t *testing.T) {
	c := newClock()
	caller := NewCaller(c.now)
	release, err := caller.Begin("SM0ABC")
	if err != nil {
		t.Fatalf("the first probe was refused: %v", err)
	}
	if _, err := caller.Begin("W1AW"); !errors.Is(err, ErrProbeInFlight) {
		t.Fatalf("a second probe to a different station was admitted: %v", err)
	}
	release()
	if _, err := caller.Begin("W1AW"); err != nil {
		t.Fatalf("the latch did not release: %v", err)
	}
}

// A station that has just answered is inside its own cooldown, so probing it
// again sooner asks for a silence whose reason is already known.
func TestTheSameStationIsNotProbedTwiceInsideTheGap(t *testing.T) {
	c := newClock()
	caller := NewCaller(c.now)
	release, err := caller.Begin("SM0ABC")
	if err != nil {
		t.Fatal(err)
	}
	release()

	c.advance(PerStation - time.Second)
	if _, err := caller.Begin("SM0ABC"); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("a repeat probe inside %s was admitted: %v", PerStation, err)
	}
	// Case is not a way around it, and another station is unaffected.
	if _, err := caller.Begin("sm0abc"); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("the same callsign in another case was admitted: %v", err)
	}
	release, err = caller.Begin("W1AW")
	if err != nil {
		t.Fatalf("a different station was refused: %v", err)
	}
	release()

	c.advance(2 * time.Second)
	if release, err = caller.Begin("SM0ABC"); err != nil {
		t.Fatalf("still refused after the gap: %v", err)
	}
	release()
}

// R1 from the caller's side: a probe names one station. Nothing here should be
// able to put a broadcast probe on the air even if forMe were relaxed some day.
func TestACallerWillNotProbeEverybody(t *testing.T) {
	caller := NewCaller(newClock().now)
	for _, dst := range []string{"CQ", "ALL", "all"} {
		if _, err := caller.Begin(dst); err == nil {
			t.Errorf("a probe addressed to %q was admitted", dst)
		}
	}
	if _, err := caller.Begin("not a callsign"); err == nil {
		t.Error("a callsign with whitespace in it was admitted")
	}
	if _, err := caller.Begin(""); err == nil {
		t.Error("an empty callsign was admitted")
	}
}

// The attempt cap is a shared number rather than one each side guesses: the
// caller's retry loop quotes it, and the airtime the design costed assumes it.
func TestTheAttemptCapAndDeadlinesAreTheDesignsNumbers(t *testing.T) {
	if MaxAttempts != 2 {
		t.Errorf("MaxAttempts is %d; the design says two per operator request", MaxAttempts)
	}
	if NominalWait != 15*time.Second || HardDeadline != 45*time.Second {
		t.Errorf("waits are %s / %s; the design says 15 s nominal and 45 s hard, because "+
			"carrier sense alone can delay an answer by 30 s", NominalWait, HardDeadline)
	}
	if MaxAttempts*NominalWait > HardDeadline {
		t.Error("the attempts cannot all fit inside the hard deadline")
	}
}
