package probe

import (
	"sync"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The responder is the hazard in this exchange, not the caller.
//
// A station that answers probes transmits unattended, indefinitely, to anyone
// who learns its callsign. Five layers compose to bound that, and only the
// first four are here — the fifth is that every answer goes through the
// radio's own choke point, which carries the monitor interlock, p-persistent
// carrier sense and the transmit-time cap. None of it is restated in this
// package, and therefore none of it can be forgotten here.
//
// Layer one, addressed-only, is enforced by the session's forMe and re-checked
// in arq.handlePing: a probe to CQ or ALL never reaches this gate, and both of
// those checks read the PING's Dst. This gate never sees Dst — Admit's only
// argument is the caller's Src — so it cannot be, and is not, a second lock on
// that door.
//
// What it does lock is the other end of the same frame. The answer is addressed
// to the PING's Src, so a Src of CQ or ALL would be a PONG addressed to every
// station in range: one forged frame, every station answering in the same
// instant on a half-duplex channel. Refusing a broadcast Src is what stops this
// station from emitting that, and it holds whatever happens to the destination
// check upstream.
//
// # An over-budget responder is silent
//
// It does not transmit a refusal. A refusal is a transmission, and a limiter
// that answers "I will not answer" has not limited anything: it has converted a
// cheap forged PING into a guaranteed emission, which is the exact
// amplification vector the budget exists to close. The cost — a caller cannot
// tell "rate limited" from "not there" — is paid deliberately, and mitigated by
// the cooldown figure an honest caller gets on its first success.
//
// A refused probe is logged at Debug and never at Info: a log line per refused
// probe is its own denial of service against the operator's terminal.

const (
	// DefaultCooldown is how long one caller waits before this station will
	// answer it again. Reported back in octet 11, so an honest caller learns
	// the policy on its first success rather than by being ignored.
	DefaultCooldown = 60 * time.Second
	// DefaultBudget is the global rate: one answer per interval across all
	// callers, no burst. At the narrow numbers — a 0.96 s PONG — that caps the
	// responder's probe duty cycle at 1.6%, or 2.3% counting a lapsed-ID frame.
	DefaultBudget = 60 * time.Second
	// MinBudget floors what an operator may configure. A budget short enough to
	// make the station a continuous transmitter is not a rate limit, and the
	// TNC command that sets it is reachable by any client on the socket.
	//
	// The floor is what the worst case is worth stating against, because the
	// default is not what an adversary gets to choose. Measured at
	// dataport/BPSK-1/2 with a fresh forged callsign per probe, so the
	// per-caller cooldown never fires and only this budget is left: 8640
	// answers in 24 h, 9.65% duty, 13.6% counting the lapsed-ID frame — six
	// times the 1.6% the default buys. That is the price of the floor, and it
	// is a floor rather than a fixed rate because a station being used as a
	// deliberate sounding beacon has a real reason to answer faster.
	MinBudget = 10 * time.Second
	// MaxBudget bounds the other end so a mistyped figure cannot silently
	// disable answering for a week; -answer-probes=false is how you turn it off.
	MaxBudget = 24 * time.Hour

	// callerCap bounds the cooldown table. Callsigns arrive off the air, chosen
	// by other stations, so an unbounded table is memory anyone on frequency
	// can allocate — the same bound and the same reasoning as the heard
	// registry's.
	callerCap = 64
)

// Refusal says why a probe was not answered. It exists so the one Debug line
// can name the layer that fired without any of them having to be inferred from
// the absence of a transmission.
type Refusal int

const (
	RefusalNone Refusal = iota
	// RefusalNotAnswering: the operator never opted in. This is the default
	// state of a fresh Responder, deliberately: a probe responder transmits
	// unattended to anyone who learns the callsign, and explicit opt-in costs
	// one flag.
	RefusalNotAnswering
	// RefusalBroadcast: the PING's Src is a broadcast pseudo-call, so the
	// answer would be addressed to every station in range. The PING's own
	// destination is checked upstream and is not what this names.
	RefusalBroadcast
	RefusalInFlight
	RefusalCooldown
	RefusalBudget
)

func (r Refusal) String() string {
	switch r {
	case RefusalNotAnswering:
		return "not answering probes"
	case RefusalBroadcast:
		return "sent from a broadcast pseudo-call, so the answer would be too"
	case RefusalInFlight:
		return "one answer is already on the air"
	case RefusalCooldown:
		return "this caller is inside its cooldown"
	case RefusalBudget:
		return "over the global answer budget"
	}
	return "admitted"
}

// ResponderConfig configures the gate. The zero value answers nothing.
type ResponderConfig struct {
	// Answering is the operator's opt-in. False by default and false in the
	// zero value, so a Responder built by hand cannot transmit by omission.
	Answering bool
	Cooldown  time.Duration // zero means DefaultCooldown
	Budget    time.Duration // zero means DefaultBudget
	// Now is injected so the policy is testable without sleeping through a
	// minute of cooldown per assertion.
	Now func() time.Time
}

// Responder is the §6.7 policy gate. It decides; it never transmits.
//
// Safe for concurrent use: the session's run loop admits, and the host
// interface reconfigures from its own goroutine.
type Responder struct {
	mu        sync.Mutex
	answering bool
	cooldown  time.Duration
	budget    time.Duration
	now       func() time.Time

	// inFlight is the one-at-a-time latch, modelled on the general call's:
	// without it a host — or a channel — can queue transmissions faster than
	// the radio can make them, and 500 queued calls once produced 500
	// outstanding sends, "every one of which is a transmission the operator has
	// no way to stop".
	inFlight bool
	// lastAnswer is the global token bucket, depth one and no burst. A bucket
	// that accrues credit while nobody is asking would let a quiet station
	// answer a flurry back to back, which is the shape of the amplification
	// this is here to prevent.
	lastAnswer time.Time
	// callers is the per-caller cooldown table, most recently answered first.
	callers []answered
}

type answered struct {
	call string
	at   time.Time
}

// NewResponder builds a gate. Defaults are applied for anything left zero,
// except Answering, whose zero value is the default the maintainer chose.
func NewResponder(cfg ResponderConfig) *Responder {
	r := &Responder{
		answering: cfg.Answering,
		cooldown:  cfg.Cooldown,
		budget:    cfg.Budget,
		now:       cfg.Now,
	}
	if r.cooldown <= 0 {
		r.cooldown = DefaultCooldown
	}
	if r.budget <= 0 {
		r.budget = DefaultBudget
	}
	if r.now == nil {
		r.now = time.Now
	}
	return r
}

// SetAnswering turns answering on or off. Turning it off does not interrupt an
// answer already on the air — the transmission has been keyed, and the
// interlock that ends it is the transmit path's, not this one's.
func (r *Responder) SetAnswering(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answering = on
}

// Answering reports whether this station will answer probes.
func (r *Responder) Answering() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answering
}

// SetBudget changes the global rate. A figure outside MinBudget..MaxBudget is
// refused rather than clamped: a client that asked for one answer per second
// has misunderstood the command, and silently giving it something else would
// leave the operator believing a limit that is not in force.
func (r *Responder) SetBudget(d time.Duration) error {
	if d < MinBudget || d > MaxBudget {
		return &BudgetError{Asked: d}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.budget = d
	return nil
}

// Budget reports the global rate in force.
func (r *Responder) Budget() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.budget
}

// BudgetError reports a rate outside what may be configured.
type BudgetError struct{ Asked time.Duration }

func (e *BudgetError) Error() string {
	return "probe: a budget of " + e.Asked.String() + " is outside " +
		MinBudget.String() + ".." + MaxBudget.String()
}

// Grant is permission to answer exactly one probe.
type Grant struct {
	// Cooldown goes into octet 11: how long this caller must wait before this
	// station will answer it again.
	Cooldown time.Duration
	// release is unexported, and Release below is a method rather than the
	// field, so that the zero Grant is safe to release. It used to be the field:
	// every refusal then returned a Grant whose Release was nil, and the only
	// thing standing between that and a panic in the session's run loop was
	// call-site ordering — check the refusal first, defer second. The habit that
	// ordering fights is `defer grant.Release()` written on the line after the
	// call, which is where a reader expects it and where it belongs.
	release func()
}

// Release ends the one-at-a-time latch. It must be called however the answer
// turns out, or this station answers nothing ever again — the same failure the
// general call's PENDING/CANCELPENDING pairing was bitten by.
//
// Releasing a grant that was never issued does nothing: the latch belongs to
// whichever answer holds it, and a refusal holds nothing.
func (g Grant) Release() {
	if g.release != nil {
		g.release()
	}
}

// refused is a grant that grants nothing and is still safe to release.
func refused(why Refusal) (Grant, Refusal) { return Grant{}, why }

// Admit applies the whole gate to one PING from call, and consumes the budget
// when it says yes.
//
// The budget is spent at admission rather than on a successful transmission,
// and deliberately: a send that fails has still occupied the transmit path, and
// crediting the failure back would let a station whose sends keep failing retry
// without limit. Erring towards fewer transmissions is the only safe direction
// for a limiter.
func (r *Responder) Admit(call string) (Grant, Refusal) {
	if wire.IsBroadcast(call) || call == "" {
		return refused(RefusalBroadcast)
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.answering {
		return refused(RefusalNotAnswering)
	}
	if r.inFlight {
		return refused(RefusalInFlight)
	}
	now := r.now()
	for _, c := range r.callers {
		if wire.SameCall(c.call, call) {
			if now.Sub(c.at) < r.cooldown {
				return refused(RefusalCooldown)
			}
			break
		}
	}
	if !r.lastAnswer.IsZero() && now.Sub(r.lastAnswer) < r.budget {
		return refused(RefusalBudget)
	}

	r.inFlight = true
	r.lastAnswer = now
	r.record(call, now)
	return Grant{
		Cooldown: r.cooldown,
		release: func() {
			r.mu.Lock()
			r.inFlight = false
			r.mu.Unlock()
		},
	}, RefusalNone
}

// record files a caller in the bounded cooldown table, most recent first.
func (r *Responder) record(call string, at time.Time) {
	for i := range r.callers {
		if wire.SameCall(r.callers[i].call, call) {
			e := answered{call: call, at: at}
			copy(r.callers[1:i+1], r.callers[:i])
			r.callers[0] = e
			return
		}
	}
	r.callers = append(r.callers, answered{})
	copy(r.callers[1:], r.callers[:len(r.callers)-1])
	r.callers[0] = answered{call: call, at: at}
	if len(r.callers) > callerCap {
		// Evicting the least recently answered is the safe direction: the
		// caller that falls off the table is the one longest past its cooldown.
		r.callers = r.callers[:callerCap]
	}
}
