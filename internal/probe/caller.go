package probe

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The caller is rate-limited too, and for a different reason than the
// responder: a probe is cheap to ask for and expensive to answer, so a station
// that probes freely is spending somebody else's airtime as well as its own.
const (
	// MaxAttempts is how many PINGs one operator request may put on the air.
	// Two, because the answer to "no reply" is usually that the station is not
	// there or is not running this profile, and neither of those is fixed by
	// asking again.
	MaxAttempts = 2
	// NominalWait is how long an answer is expected to take. It is generous:
	// the responder's own carrier sense can legitimately hold its answer, which
	// is why the PONG carries the wait it incurred.
	NominalWait = 15 * time.Second
	// HardDeadline bounds the whole request. Carrier sense alone can delay a
	// response by 30 s at the radio's ceiling, so anything under about that
	// would report "no answer" to a station that was about to answer.
	HardDeadline = 45 * time.Second
	// PerStation is the minimum gap between probes to the same station. A
	// station that has just answered is inside its own cooldown, so probing it
	// again sooner asks for a silence we already know the reason for.
	PerStation = 30 * time.Second
)

var (
	// ErrProbeInFlight refuses a second concurrent probe. One at a time, on the
	// general call's precedent: a queue of transmissions the operator cannot
	// call back is not a feature.
	ErrProbeInFlight = errors.New("probe: a probe is already running")
	// ErrTooSoon refuses a repeat probe inside PerStation.
	ErrTooSoon = errors.New("probe: too soon to probe this station again")
)

// Caller is the caller-side gate: one probe at a time, and a minimum gap
// between probes to the same station. The attempt cap and the deadlines belong
// to whoever owns the retry loop, because they are timing rather than policy;
// the constants above are shared so both halves quote the same numbers.
//
// Safe for concurrent use.
type Caller struct {
	mu       sync.Mutex
	now      func() time.Time
	inFlight bool
	// probed is bounded for the same reason the responder's table is: the
	// callsigns come from a client on the command socket, not from the operator
	// alone.
	probed []answered
}

// NewCaller builds the gate. now is injected so the policy is testable without
// sleeping through PerStation.
func NewCaller(now func() time.Time) *Caller {
	if now == nil {
		now = time.Now
	}
	return &Caller{now: now}
}

// Begin admits one operator request, returning the release that ends it. The
// release must be called however the probe turns out, or this station probes
// nothing ever again.
func (c *Caller) Begin(call string) (func(), error) {
	if err := wire.ValidCallsign(call); err != nil {
		return nil, err
	}
	if wire.IsBroadcast(call) {
		// R1, from the caller's side. A probe is always addressed to a named
		// station: a broadcast probe would be the first frame in the protocol
		// accepted from a stranger and causing a transmission, and on a
		// half-duplex channel every station in range would answer it at once.
		return nil, fmt.Errorf("probe: %s is not a station: a probe must name one", call)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight {
		return nil, ErrProbeInFlight
	}
	now := c.now()
	for _, p := range c.probed {
		if wire.SameCall(p.call, call) {
			if wait := PerStation - now.Sub(p.at); wait > 0 {
				return nil, fmt.Errorf("%w: %s to wait", ErrTooSoon, wait.Round(time.Second))
			}
			break
		}
	}
	c.inFlight = true
	c.record(call, now)
	return func() {
		c.mu.Lock()
		c.inFlight = false
		c.mu.Unlock()
	}, nil
}

// record files a station in the bounded table, most recent first.
func (c *Caller) record(call string, at time.Time) {
	for i := range c.probed {
		if wire.SameCall(c.probed[i].call, call) {
			e := answered{call: call, at: at}
			copy(c.probed[1:i+1], c.probed[:i])
			c.probed[0] = e
			return
		}
	}
	c.probed = append(c.probed, answered{})
	copy(c.probed[1:], c.probed[:len(c.probed)-1])
	c.probed[0] = answered{call: call, at: at}
	if len(c.probed) > callerCap {
		c.probed = c.probed[:callerCap]
	}
}
