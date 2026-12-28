package probe

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// The caller's memory of whom it has probed is bounded, as the responder's
// table of callers is (TestTheCooldownTableIsBounded): a station left running
// for a season, probing whoever it hears, must not keep every callsign it
// ever asked. The bound drops the station probed longest ago, and the cost is
// the honest one: that station may be probed again sooner than the gap, and
// its own cooldown answers for it. The ones still in the table keep the gap.
func TestTheProbedTableIsBounded(t *testing.T) {
	c := newClock()
	caller := NewCaller(c.now)
	name := func(i int) string { return fmt.Sprintf("N0CAL%d", i) }
	const extra = 10
	for i := 0; i < callerCap+extra; i++ {
		release, err := caller.Begin(name(i))
		if err != nil {
			t.Fatalf("probe %d refused: %v", i, err)
		}
		release()
		c.advance(time.Millisecond)
	}
	caller.mu.Lock()
	n := len(caller.probed)
	caller.mu.Unlock()
	if n != callerCap {
		t.Fatalf("the table holds %d stations after %d were probed; the bound is %d", n, callerCap+extra, callerCap)
	}
	if PerStation <= time.Duration(callerCap+extra)*time.Millisecond {
		t.Fatalf("the gap, %v, has run out for the first stations; the test is about the table, not the gap", PerStation)
	}

	// The oldest one still held, and the newest, are inside the gap.
	for _, i := range []int{extra, callerCap + extra - 1} {
		if _, err := caller.Begin(name(i)); !errors.Is(err, ErrTooSoon) {
			t.Errorf("station %d, still in the table, was admitted again inside the gap: %v", i, err)
		}
	}
	// The ones that fell off the end are forgotten, the last of them too.
	for _, i := range []int{0, extra - 1} {
		release, err := caller.Begin(name(i))
		if err != nil {
			t.Fatalf("station %d, dropped from the table, is still refused: %v", i, err)
		}
		release()
	}
	// Probing one again moved it to the front; it did not grow the table.
	caller.mu.Lock()
	n, first := len(caller.probed), caller.probed[0].call
	caller.mu.Unlock()
	if n != callerCap || first != name(extra-1) {
		t.Fatalf("after two more probes the table holds %d stations, %s first; want %d and %s",
			n, first, callerCap, name(extra-1))
	}
}

// A station probed again after the gap keeps one entry, at the front, with
// the new time: a second entry would leave the old time findable first.
func TestAStationProbedAgainHasOneEntry(t *testing.T) {
	c := newClock()
	caller := NewCaller(c.now)
	for _, call := range []string{"SM0ABC", "W1AW", "sm0abc"} {
		release, err := caller.Begin(call)
		if err != nil {
			t.Fatalf("%s refused: %v", call, err)
		}
		release()
		c.advance(PerStation)
	}
	caller.mu.Lock()
	n := len(caller.probed)
	caller.mu.Unlock()
	if n != 2 {
		t.Fatalf("two stations probed, one of them twice, and the table holds %d entries", n)
	}
	c.advance(-PerStation + time.Second) // a second after SM0ABC's last probe
	if _, err := caller.Begin("SM0ABC"); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("a station probed a second ago was admitted: %v", err)
	}
}
