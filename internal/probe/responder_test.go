package probe

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// clock is the injected time source. Every limit in this package is measured
// in tens of seconds, and a test that slept through them would take minutes and
// would be flaky at the boundaries.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock {
	return &clock{at: time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)}
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func answering(now func() time.Time) *Responder {
	return NewResponder(ResponderConfig{Answering: true, Now: now})
}

// The maintainer's departure from the design, and the one default worth
// arguing about: a probe responder transmits unattended, indefinitely, to
// anyone who learns the callsign, so it is off until somebody says otherwise.
// The zero value of the config has to mean silence, or a Responder built by
// hand transmits by omission.
func TestAFreshResponderAnswersNothing(t *testing.T) {
	r := NewResponder(ResponderConfig{})
	if r.Answering() {
		t.Fatal("a responder built from a zero config is answering probes")
	}
	if _, why := r.Admit("SM0ABC"); why != RefusalNotAnswering {
		t.Fatalf("refusal was %v; want the opt-in to be what is missing", why)
	}
}

// A PING whose *source* is a broadcast pseudo-call is refused, because the
// answer is addressed to the source: one forged frame would make this station
// transmit a PONG to every station in range.
//
// This is not the addressed-only rule and this gate cannot enforce that one:
// Admit's only argument is the caller's Src and it never sees the PING's Dst.
// The destination is checked by forMe and re-checked in arq.handlePing, and
// TestAProbeAddressedToEverybodyIsRefused is what pins it. This test used to
// call its loop variable dst and claim the same thing, which meant the
// destination door had a test name over it and no test behind it.
func TestAProbeFromABroadcastPseudoCallIsNeverAnswered(t *testing.T) {
	r := answering(newClock().now)
	for _, src := range []string{"CQ", "ALL", "cq", "  ALL  ", ""} {
		if _, why := r.Admit(src); why != RefusalBroadcast {
			t.Errorf("a probe from %q was refused as %v; want the broadcast rule", src, why)
		}
	}
}

// Every refusal returns a grant that is safe to release, and so does the zero
// value. The habit this defends is `defer grant.Release()` written on the line
// after the call and before the refusal is looked at: while Release was a
// func-typed field left nil on every refusal, the safest ordering in Go turned
// a rate limit into a panic in the session's run loop.
//
// Releasing a grant that was never issued must also not open the latch — the
// caller that holds it is the one answering.
func TestEveryRefusalReturnsAReleasableGrant(t *testing.T) {
	c := newClock()
	r := answering(c.now)

	var zero Grant
	zero.Release() // must not panic: nothing was granted, so nothing is released

	held, why := r.Admit("SM0ABC")
	if why != RefusalNone {
		t.Fatalf("the first probe was refused: %v", why)
	}
	// One refusal of each kind, with the latch held throughout so a stray
	// Release would be visible as an admission that should not happen.
	for _, call := range []string{"CQ", "", "W1AW"} {
		grant, why := r.Admit(call)
		if why == RefusalNone {
			t.Fatalf("a probe from %q was admitted while an answer was on the air", call)
		}
		grant.Release()
	}
	r.SetAnswering(false)
	grant, _ := r.Admit("N0CALL")
	grant.Release()
	r.SetAnswering(true)

	c.advance(time.Hour)
	if _, why := r.Admit("N0CALL"); why != RefusalInFlight {
		t.Fatalf("refusal was %v; releasing refused grants opened the latch", why)
	}
	held.Release()
	if g, why := r.Admit("N0CALL"); why != RefusalNone {
		t.Fatalf("the real release did not open the latch: %v", why)
	} else {
		g.Release()
	}
}

// One at a time, on the general call's precedent: without the latch a host —
// or a channel — can queue transmissions faster than the radio can make them,
// and every one of them is a transmission the operator cannot call back.
func TestOnlyOneAnswerIsInFlightAtATime(t *testing.T) {
	c := newClock()
	r := answering(c.now)
	grant, why := r.Admit("SM0ABC")
	if why != RefusalNone {
		t.Fatalf("the first probe was refused: %v", why)
	}
	// A different caller, well past the budget, while the first is still on air.
	c.advance(time.Hour)
	if _, why := r.Admit("W1AW"); why != RefusalInFlight {
		t.Fatalf("a second answer was admitted while one was on the air: %v", why)
	}
	grant.Release()
	if _, why := r.Admit("W1AW"); why != RefusalNone {
		t.Fatalf("the latch did not release: %v", why)
	}
}

// The per-caller cooldown, and the figure that travels back in octet 11 so an
// honest caller learns the policy on its first success rather than by being
// ignored.
func TestPerCallerCooldownIsEnforcedAndReported(t *testing.T) {
	c := newClock()
	// A short global budget, so that what refuses the second probe is the
	// caller's own cooldown and not the rate the whole station is under. The
	// two limits are separate layers and a test that cannot tell them apart
	// would pass with either one missing.
	r := NewResponder(ResponderConfig{Answering: true, Budget: MinBudget, Now: c.now})
	grant, why := r.Admit("SM0ABC")
	if why != RefusalNone {
		t.Fatalf("first probe refused: %v", why)
	}
	if grant.Cooldown != DefaultCooldown {
		t.Fatalf("cooldown reported as %s, want %s", grant.Cooldown, DefaultCooldown)
	}
	grant.Release()

	// Past the global budget but inside this caller's cooldown.
	c.advance(DefaultCooldown - time.Second)
	if _, why := r.Admit("SM0ABC"); why != RefusalCooldown {
		t.Fatalf("refusal was %v; the caller is inside its own cooldown", why)
	}
	// Another station is not affected by it.
	if g, why := r.Admit("W1AW"); why != RefusalNone {
		t.Fatalf("a different caller was refused as %v", why)
	} else {
		g.Release()
	}
	// And once both its cooldown and the station's budget have run out, the
	// first caller is welcome again.
	c.advance(MinBudget)
	if g, why := r.Admit("SM0ABC"); why != RefusalNone {
		t.Fatalf("the caller was still refused after its cooldown: %v", why)
	} else {
		g.Release()
	}
}

// The global budget is a token bucket of depth one with no burst. A bucket
// that accrued credit while nobody was asking would let a quiet station answer
// a flurry back to back, which is the shape of the amplification this exists
// to prevent — so an hour of silence must still buy exactly one answer.
func TestGlobalBudgetHasNoBurst(t *testing.T) {
	c := newClock()
	r := answering(c.now)
	c.advance(time.Hour)

	g, why := r.Admit("SM0ABC")
	if why != RefusalNone {
		t.Fatalf("first probe refused: %v", why)
	}
	g.Release()
	// A different caller, so the per-caller cooldown is not what refuses this.
	if _, why := r.Admit("W1AW"); why != RefusalBudget {
		t.Fatalf("refusal was %v; want the global budget", why)
	}
	c.advance(DefaultBudget)
	g, why = r.Admit("W1AW")
	if why != RefusalNone {
		t.Fatalf("the budget did not come round: %v", why)
	}
	g.Release()
	// And it is one answer per interval however many stations ask.
	if _, why := r.Admit("SM0XYZ"); why != RefusalBudget {
		t.Fatalf("the budget is per caller rather than global: %v", why)
	}
}

// The budget is spent at admission, not on a successful transmission. A send
// that fails has still occupied the transmit path, and crediting the failure
// back would let a station whose sends keep failing retry without limit.
func TestBudgetIsSpentEvenWhenTheAnswerFails(t *testing.T) {
	c := newClock()
	r := answering(c.now)
	g, why := r.Admit("SM0ABC")
	if why != RefusalNone {
		t.Fatalf("first probe refused: %v", why)
	}
	g.Release() // as the caller does after a failed send

	c.advance(DefaultBudget - time.Second)
	if _, why := r.Admit("W1AW"); why != RefusalBudget {
		t.Fatalf("refusal was %v; a failed answer must still spend its budget", why)
	}
}

// A rate the limiter will not enforce is refused rather than clamped: a client
// told OK after asking for one answer per second has been told something
// untrue about the station.
func TestBudgetOutsideTheEnforceableRangeIsRefused(t *testing.T) {
	r := answering(newClock().now)
	for _, d := range []time.Duration{0, time.Second, MinBudget - time.Millisecond, MaxBudget + time.Hour} {
		if err := r.SetBudget(d); err == nil {
			t.Errorf("a budget of %s was accepted", d)
		}
	}
	if err := r.SetBudget(5 * time.Minute); err != nil {
		t.Fatalf("a sensible budget was refused: %v", err)
	}
	if r.Budget() != 5*time.Minute {
		t.Fatalf("budget is %s after setting it to 5m", r.Budget())
	}
}

// Callsigns arrive off the air, chosen by other stations, so the cooldown
// table is memory anyone on frequency can allocate unless it is bounded. The
// eviction order is the safe one: the caller that falls off is the one longest
// past its cooldown.
func TestTheCooldownTableIsBounded(t *testing.T) {
	c := newClock()
	r := answering(c.now)
	for i := 0; i < callerCap*4; i++ {
		c.advance(DefaultBudget)
		g, why := r.Admit(fmt.Sprintf("N0CAL%d", i))
		if why != RefusalNone {
			t.Fatalf("call %d refused: %v", i, why)
		}
		g.Release()
	}
	r.mu.Lock()
	n := len(r.callers)
	r.mu.Unlock()
	if n > callerCap {
		t.Fatalf("the cooldown table holds %d callers; the bound is %d", n, callerCap)
	}
}

// Turning answering off has to stop it, from whichever goroutine asks.
func TestAnsweringCanBeTurnedOffAtRuntime(t *testing.T) {
	c := newClock()
	r := answering(c.now)
	r.SetAnswering(false)
	if _, why := r.Admit("SM0ABC"); why != RefusalNotAnswering {
		t.Fatalf("refusal was %v after answering was turned off", why)
	}
	r.SetAnswering(true)
	if _, why := r.Admit("SM0ABC"); why != RefusalNone {
		t.Fatalf("refusal was %v after answering was turned back on", why)
	}
}
