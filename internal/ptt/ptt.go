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
	"fmt"
	"strings"
	"sync"
	"time"

	"sterna/internal/rig"
)

// Keyer keys and unkeys a transmitter.
type Keyer interface {
	// Key asserts PTT. It must be safe to call when already keyed.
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
		return nil, fmt.Errorf("ptt: unknown backend %q in spec %q", kind, spec)
	}
}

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
}

// NewGuarded wraps k so that PTT is force-released after timeout. onTrip, if
// non-nil, is called from a separate goroutine when the guard fires.
func NewGuarded(k Keyer, timeout time.Duration, onTrip func()) *Guarded {
	return &Guarded{inner: k, timeout: timeout, onTrip: onTrip}
}

func (g *Guarded) Key() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.keyed {
		return nil
	}
	if err := g.inner.Key(); err != nil {
		return err
	}
	g.keyed = true
	cancel := make(chan struct{})
	g.cancel = cancel
	if g.timeout > 0 {
		go func() {
			select {
			case <-cancel:
			case <-time.After(g.timeout):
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
					_ = g.inner.Unkey()
					g.keyed = false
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
		return nil
	}
	g.keyed = false
	return g.inner.Unkey()
}

func (g *Guarded) Close() error {
	_ = g.Unkey()
	return g.inner.Close()
}

func (g *Guarded) String() string {
	return fmt.Sprintf("%s [guard %s]", g.inner, g.timeout)
}
