// Package ptt keys a transmitter.
//
// A Keyer is deliberately tiny: the modem decides when to transmit, the Keyer
// only knows how to assert and release the line. Every backend must fail safe —
// if anything goes wrong, the transmitter must end up unkeyed.
//
// Backends are selected by a spec string so the whole PTT configuration is one
// command-line flag or config value:
//
//	none                          no PTT at all (VOX, or receive-only testing)
//	serial:/dev/ttyUSB0:rts       assert RTS — Digirig Mobile, most CAT cables
//	serial:/dev/ttyACM0:dtr-rts   assert DTR and hold RTS low — the AIOC's default
//	serial:/dev/ttyUSB0:dtr       assert DTR only
//	serial:COM3:rts               the same on Windows, naming the COM port
//	cm108:auto                    CMedia-style HID GPIO: USB sound fobs, Digirig
//	                              Lite, and the AIOC (which emulates CM108)
//	cm108:/dev/hidraw3            the same, naming the device explicitly
//	rigctld:127.0.0.1:4532        hand off to hamlib rigctld (any CAT-controlled rig)
//	rig                           the same, at rigctld's default address
//
// Note that Digirig Mobile has no HID PTT path at all — its CM108 GPIO3 pin
// goes only to an unpopulated test pad — so use serial RTS there. The AIOC
// supports both paths simultaneously on stock firmware; either works.
package ptt

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/joltcan/sterna/internal/rig"
)

// Keyer keys and unkeys a transmitter.
type Keyer interface {
	// Key asserts PTT. It must be safe to call when already keyed.
	//
	// An error from Key does not say the line is down. The command may have
	// been obeyed and only its acknowledgement lost — rigctld's reply to
	// "T 1", a USB control transfer that timed out after the device acted on
	// it — so whoever gets the error must release as though the key had
	// worked. Guarded does.
	Key() error
	// Unkey releases PTT. It must be safe to call when already unkeyed, and
	// must make a best effort even if the underlying device is misbehaving.
	Unkey() error
	// Close releases the device, unkeying first.
	Close() error
	// String describes the backend for logs and status output.
	String() string
}

// Open builds a Keyer from a spec string. See the package comment for the
// accepted forms. An empty spec is equivalent to "none".
func Open(spec string) (Keyer, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "none" {
		return &noneKeyer{}, nil
	}
	kind, rest, _ := strings.Cut(spec, ":")
	switch strings.ToLower(kind) {
	case "none":
		return &noneKeyer{}, nil
	case "serial":
		dev, mode, ok := strings.Cut(rest, ":")
		if !ok {
			mode = "rts"
		}
		if dev == "" {
			return nil, fmt.Errorf("ptt: serial backend needs a device, e.g. serial:/dev/ttyUSB0:rts")
		}
		return openSerial(dev, strings.ToLower(mode))
	case "cm108":
		return openCM108(rest)
	case "rigctld", "rig":
		// Full rig control lives in its own package; a controller doubles as a
		// keyer, so a station already running rigctld needs no separate PTT
		// wiring. Frequency and mode handling is available there too.
		return rig.Dial(rest)
	default:
		// The forms are listed because the likeliest wrong guess is a word
		// for what the operator wants rather than a backend: "vox" above all,
		// which is spelt none here.
		return nil, fmt.Errorf("ptt: unknown backend %q in spec %q; the forms are none (VOX), "+
			"serial:<dev>[:rts|dtr|dtr-rts], cm108:auto or cm108:<hidraw node>, and rig[:host:port]",
			kind, spec)
	}
}

// errClosed is what a keyer reports when asked to key after Close, and what
// the serial and CM108 keyers report for a release after it as well: nothing
// is opened to find out whether the device is still there.
var errClosed = errors.New("ptt: the keyer is closed")

// noneKeyer is used for VOX or receive-only operation.
type noneKeyer struct{}

func (n *noneKeyer) Key() error     { return nil }
func (n *noneKeyer) Unkey() error   { return nil }
func (n *noneKeyer) Close() error   { return nil }
func (n *noneKeyer) String() string { return "none (VOX or receive-only)" }

// Guarded wraps a Keyer with a transmit timeout, so a crashed or wedged modem
// cannot hold the transmitter down indefinitely. Every deployment should use
// this: an unattended station that jams its own channel is worse than one that
// is off the air, and many radios will damage themselves on a long key-down.
type Guarded struct {
	inner   Keyer
	timeout time.Duration

	mu     sync.Mutex
	keyed  bool
	cancel chan struct{}
	onTrip func()
	// after starts the guard's timer. It is time.After except in a test,
	// which needs to know the timer has fired and committed to tripping
	// before it lets Unkey run: that interleaving is the one the trip
	// suppression exists for, and a sleep cannot be relied on to produce it.
	after func(time.Duration) <-chan time.Time
	// lost latches when a release has definitively failed.
	//
	// Measured on a Digirig on 2026-08-04, not imagined: RF from the station's
	// own transmission reset the interface's internal USB hub mid-transmission,
	// the handle died, the reopen failed because the device had not come back —
	// and the radio stayed keyed until the cable was physically unplugged.
	//
	// Once that has happened the software has no way to release the line, so
	// the only thing left that helps is to refuse to key again. A station that
	// cannot prove it is able to stop transmitting must not start.
	lost    bool
	lostErr error
	// released is set when, after the latch, a later release did go through:
	// there is then nothing left for Unkey to try.
	released bool
	// lostCh is closed when the guard latches, for whoever has to act on a
	// station that will not key again; see LostNotify. Made on first use,
	// under mu, so a Guarded built without NewGuarded has one too.
	lostCh chan struct{}
	// closed is set by Close, and a closed guard does not key: Close leaves
	// no timer and nobody who will call Unkey, so a key let through after it
	// is a transmitter nothing will bring down. Not every keyer refuses it
	// for itself (rigctld's reconnected and keyed, the none keyer has
	// nothing to refuse with), so the guard does.
	closed bool
}

// ErrTransmitterLost reports that PTT was asserted and could not be released,
// and that this station has therefore stopped transmitting.
var ErrTransmitterLost = errors.New(
	"ptt: the transmitter could not be released, so this station will not key again — " +
		"unplug the interface and confirm the radio has stopped transmitting")

// Lost reports whether a release has failed. Once true it stays true: the
// condition is cleared by fixing the hardware and restarting, not by hoping.
func (g *Guarded) Lost() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lost
}

// LostNotify returns a channel that is closed when a release has failed for
// good and the guard has latched, and that stays closed.
//
// Lost answers the same question for someone who asks. This is for someone
// who must be told: after the latch every key is refused, and a station that
// only refuses looks alive from outside. It answers nothing it hears and
// sends nothing it is given, with a line in its log per attempt and no other
// sign. Whoever runs the station watches this and stops it.
func (g *Guarded) LostNotify() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lostChLocked()
}

func (g *Guarded) lostChLocked() chan struct{} {
	if g.lostCh == nil {
		g.lostCh = make(chan struct{})
		if g.lost {
			close(g.lostCh)
		}
	}
	return g.lostCh
}

// Lost reports whether k has latched: a guard that could not release its
// transmitter and will not key again. False for a keyer with no such state,
// which is every keyer but Guarded.
func Lost(k Keyer) bool {
	l, ok := k.(interface{ Lost() bool })
	return ok && l.Lost()
}

// LostNotify is Guarded.LostNotify for any keyer: nil, which is never ready,
// for one that cannot latch.
func LostNotify(k Keyer) <-chan struct{} {
	if l, ok := k.(interface{ LostNotify() <-chan struct{} }); ok {
		return l.LostNotify()
	}
	return nil
}

// Recovered reports how many times k released the transmitter only after
// reopening its device: each one is an interface that dropped off USB and
// came back. After a key that succeeded it dropped while the radio was
// keyed. The release succeeded, so nothing else says it happened, and it is
// worth saying: RF from the station's own transmission getting into the
// cable is the usual cause, and the next drop may be the one the device does
// not return from.
//
// After a key that failed on the device it is another case: the device had
// gone while idle, the key failed on the dead handle, and the release a
// failed key gets reopened it. Nothing was keyed. And after a key a latched
// Guarded refused, it is the late release Unkey still attempts, of a
// transmitter that may have been keyed since the latch. The count alone does
// not tell the three apart; the caller knows what preceded the rise.
//
// Zero for a backend that does not count: none, rigctld, and any keyer that
// has never had to reopen. A Guarded reports its inner keyer's count.
func Recovered(k Keyer) int {
	if r, ok := k.(interface{ Recovered() int }); ok {
		return r.Recovered()
	}
	return 0
}

// Recovered is the count for the keyer this guard wraps; see the function.
func (g *Guarded) Recovered() int { return Recovered(g.inner) }

// NewGuarded wraps k so that PTT is force-released after timeout. onTrip, if
// non-nil, is called from a separate goroutine when the guard fires.
func NewGuarded(k Keyer, timeout time.Duration, onTrip func()) *Guarded {
	return &Guarded{inner: k, timeout: timeout, onTrip: onTrip, after: time.After}
}

func (g *Guarded) Key() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errClosed
	}
	if g.lost {
		return fmt.Errorf("%w (the release failed with: %v)", ErrTransmitterLost, g.lostErr)
	}
	if g.keyed {
		return nil
	}
	if err := g.inner.Key(); err != nil {
		// A key that failed may have keyed: see Keyer.Key. This used to
		// return the error with nothing remembered and no timer armed, so the
		// caller's Unkey stopped at "not keyed" below and never reached the
		// keyer. With rigctld that was a rig left transmitting by a "T 1"
		// whose reply was lost, until the next full transmission or Close
		// (found by audit, 2026-12-27). So release here and now, with the
		// same attempts and the same latch as any other release: a station
		// that cannot show its transmitter is down does not key again.
		if rerr := g.releaseLocked(); rerr != nil {
			return fmt.Errorf("%w; and after that failed key: %w", err, rerr)
		}
		return err
	}
	g.keyed = true
	cancel := make(chan struct{})
	g.cancel = cancel
	if g.timeout > 0 {
		// A Guarded built without NewGuarded has no timer function, and a nil
		// call here would panic with the transmitter already keyed.
		after := g.after
		if after == nil {
			after = time.After
		}
		fired := after(g.timeout)
		go func() {
			select {
			case <-cancel:
			case <-fired:
				// Only report a trip if we actually released the
				// transmitter. The timer and Unkey can reach here at the
				// same moment: the timer commits to this branch, blocks on
				// the mutex while Unkey completes, and then finds nothing
				// to do. Reporting that as a trip would tell the operator
				// their modem wedged when it did exactly the right thing,
				// and an alarm that cries wolf gets ignored when it matters.
				g.mu.Lock()
				tripped := g.keyed
				if tripped {
					_ = g.releaseLocked()
				}
				g.mu.Unlock()
				if tripped && g.onTrip != nil {
					g.onTrip()
				}
			}
		}()
	}
	return nil
}

func (g *Guarded) Unkey() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancel != nil {
		close(g.cancel)
		g.cancel = nil
	}
	if !g.keyed {
		if !g.lost || g.released {
			return nil
		}
		// Latched, and the release has never gone through: the transmitter
		// may be keyed this minute, and the device may have come back since
		// the spaced attempts ran out. So every Unkey still reaches the
		// keyer, once and without waiting, where it used to return nil
		// without trying. A release that goes through now is worth having
		// and changes nothing else: the latch stays, because what it records
		// is that this station lost control of its transmitter, and that is
		// answered by someone looking at the hardware.
		if err := g.inner.Unkey(); err != nil {
			g.lostErr = err
			return fmt.Errorf("%w: %v", ErrTransmitterLost, err)
		}
		g.released = true
		return nil
	}
	return g.releaseLocked()
}

// releaseLocked releases the transmitter, retrying briefly before giving up.
// It is the one release there is: Unkey's, the timer's, and the one a failed
// Key gets.
//
// The retries are here because the failure this exists for is a USB device
// that re-enumerates: the handle dies, and for a second or so afterwards
// nothing can be reopened because the device is not back yet. A single attempt
// at that moment gives up while the situation is still recoverable.
//
// Every backend with a device behind it reopens that device on a failed
// release — the serial ones on Linux, macOS and Windows, Linux's CM108, and
// rigctld, which resets its connection — so a retry reaches a device that has
// come back. The Unix backends could not until they closed the dead handle first:
// while it is held the kernel keeps its name taken, and a returning device is
// given the next one. Closed at the first failure, the name is free again for
// the attempts that follow.
//
// What is still not reached: a device that had already returned under
// another name before the first attempt (ttyACM1, a new hidrawN), unless the
// station was given a name that follows the device, such as
// /dev/serial/by-id/... for serial. The other names are deliberately not
// searched, and cm108:auto's search is not run again; a name that now belongs
// to a different device is not opened at all (see place.go). Each of those
// ends in the latch below.
//
// If it never returns, the release has definitively failed and the station
// latches: it will not key again. That is deliberately unrecoverable at
// runtime. The condition means a transmitter was left on air with nothing able
// to stop it, and the operator has to go and look at the hardware — resuming
// automatically would be resuming on the assumption that the thing which just
// failed silently fixed itself.
//
// The guard only refuses. Stopping the station is for whoever runs it, who
// learns of the latch from LostNotify: cmd/sterna shuts down and exits with a
// status of its own, so that a station which cannot transmit is not left
// running as though it could.
func (g *Guarded) releaseLocked() error {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(500 * time.Millisecond)
		}
		if err = g.inner.Unkey(); err == nil {
			g.keyed = false
			return nil
		}
	}
	g.keyed = false
	if !g.lost {
		// The channel first: made after the flag is set it comes closed.
		ch := g.lostChLocked()
		g.lost = true
		close(ch)
	}
	g.lostErr = err
	return fmt.Errorf("%w: %v", ErrTransmitterLost, err)
}

// Close releases the transmitter and closes the keyer. The guard is marked
// closed before the release and under the same lock Key takes, so a key
// racing it either got in first, and is released here, or is refused.
func (g *Guarded) Close() error {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	_ = g.Unkey()
	return g.inner.Close()
}

func (g *Guarded) String() string {
	return fmt.Sprintf("%s [guard %s]", g.inner, g.timeout)
}
