//go:build linux || darwin

package ptt

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// serialKeyer asserts modem control lines (RTS and/or DTR) on a serial port.
//
// This is the most common PTT path in amateur radio, but the exact lines differ
// per interface, so the mode is explicit rather than guessed:
//
//	rts      assert RTS. Digirig Mobile and most CAT cables. (Digirig's DTR pin
//	         is physically unconnected, so "dtr" there does nothing at all.)
//	dtr      assert DTR only.
//	dtr-rts  assert DTR *and* hold RTS low. This is what the AIOC expects on
//	         stock firmware — its default PTT source is the composite
//	         "DTR=1 and RTS=0", so asserting DTR alone will not key it.
//
// Two hardware details shape this code. First, the tty layer raises DTR and RTS
// on open, which keys the radio for as long as it takes us to clear them, so we
// clear both immediately and unconditionally. Second, we never write bytes to
// the port — only toggle control lines — because on the AIOC the PTT line and
// the serial TX line share one physical contact, and writing data there would
// drop the carrier mid-transmission.
type serialKeyer struct {
	mu sync.Mutex
	// p is the open port, or nil after a failed release closed it and
	// nothing could be opened in its place. Nothing is sent through nil: a
	// closed descriptor's number can already belong to another file.
	p serialPort

	keySet   int32 // lines to assert when keying
	keyClear int32 // lines to de-assert when keying
	idle     int32 // lines to clear when idle

	dev  string
	mode string

	// open opens the port by name. A field so the keyer can be tested
	// against a port that dies, which no real one does on request.
	open func(dev string) (serialPort, error)
	// place reports where the device behind a name is attached, and was is
	// its answer when the port was first opened. See place.go.
	place func(class, dev string) string
	was   string

	// closed is set by Close and never cleared. Without it a closed keyer
	// looks exactly like one whose port was lost (p is nil in both), and an
	// Unkey after Close would take the recovery path: open the device again,
	// which raises DTR and RTS and keys a Digirig until they are cleared,
	// and leave that port open with nobody to close it.
	closed bool
	// recovered counts releases that succeeded only on a reopened port.
	recovered int
}

// errClosed is what Key and Unkey report after Close. Nothing is opened to
// find out whether the device is still there.
var errClosed = errors.New("ptt: the keyer is closed")

// errNoPort is what keying or releasing reports once the port has been closed
// after a failed release and could not be reopened.
var errNoPort = errors.New("the serial port is not open: it stopped answering and could not be reopened")

// serialPort is an open serial device, as much of one as keying needs: its
// modem control lines, and closing it.
type serialPort interface {
	// lines sets (TIOCMBIS) or clears (TIOCMBIC) the given control lines.
	lines(req uintptr, bits int32) error
	Close() error
}

// ttyPort is the real one.
type ttyPort struct{ f *os.File }

func openTTY(dev string) (serialPort, error) {
	f, err := os.OpenFile(dev, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, serialOpenError(dev, err)
	}
	return &ttyPort{f: f}, nil
}

func (t *ttyPort) lines(req uintptr, bits int32) error {
	b := bits
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, t.f.Fd(), req, uintptr(unsafe.Pointer(&b)))
	if errno != 0 {
		return errno
	}
	return nil
}

func (t *ttyPort) Close() error { return t.f.Close() }

func openSerial(dev, mode string) (Keyer, error) {
	return newSerialKeyer(dev, mode, openTTY, devicePlace)
}

func newSerialKeyer(dev, mode string, open func(string) (serialPort, error), place func(class, dev string) string) (*serialKeyer, error) {
	k := &serialKeyer{dev: dev, mode: mode, open: open, place: place, idle: syscall.TIOCM_RTS | syscall.TIOCM_DTR}
	switch mode {
	case "rts":
		k.keySet = syscall.TIOCM_RTS
	case "dtr":
		k.keySet = syscall.TIOCM_DTR
	case "dtr-rts":
		k.keySet = syscall.TIOCM_DTR
		k.keyClear = syscall.TIOCM_RTS
	default:
		return nil, fmt.Errorf("ptt: serial mode must be rts, dtr or dtr-rts, got %q", mode)
	}

	p, err := k.open(dev)
	if err != nil {
		return nil, err
	}
	k.p = p
	// Opening the port asserted the control lines; drop them before anything
	// else so a stray transmission ends as quickly as possible.
	if err := k.release(); err != nil {
		p.Close()
		return nil, fmt.Errorf("ptt: %s: cannot control modem lines: %w", dev, err)
	}
	k.was = place("tty", dev)
	return k, nil
}

// serialOpenError says what a failed open most likely means. It used to ask
// "is your user in the dialout group?" whatever the failure, which sent an
// operator whose interface was simply unplugged off to change their group
// membership, and on macOS, which has no dialout group, nowhere at all.
func serialOpenError(dev string, err error) error {
	var hint string
	switch {
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.ENODEV):
		list := "ls /dev/ttyACM* /dev/ttyUSB*"
		if runtime.GOOS == "darwin" {
			list = "ls /dev/cu.*"
		}
		hint = "is the interface plugged in? " + list + " lists the serial ports"
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		hint = "this user may not open it"
		if runtime.GOOS == "linux" {
			hint += "; add it to the dialout group, then log in again"
		}
	case errors.Is(err, syscall.EBUSY):
		hint = "another program has the port open"
	default:
		return fmt.Errorf("ptt: opening %s: %w", dev, err)
	}
	return fmt.Errorf("ptt: opening %s: %w (%s)", dev, err, hint)
}

func (k *serialKeyer) ioctl(req uintptr, bits int32) error {
	if k.p == nil {
		return errNoPort
	}
	if bits == 0 {
		return nil
	}
	return k.p.lines(req, bits)
}

func (k *serialKeyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return errClosed
	}
	// Clear first: on a composite mode the "low" line must already be low
	// before the "high" line goes up, or the radio sees a brief invalid state.
	if err := k.ioctl(syscall.TIOCMBIC, k.keyClear); err != nil {
		return err
	}
	return k.ioctl(syscall.TIOCMBIS, k.keySet)
}

func (k *serialKeyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return errClosed
	}
	err := k.release()
	if err == nil {
		return nil
	}
	// The ioctl failing mid-session means the USB device behind the port
	// dropped off the bus, which RF from our own transmission getting into
	// the cable does reliably: measured on a Digirig on 2026-08-04, on
	// Windows, where the radio then stayed keyed until the cable was pulled.
	// It has not been reproduced on Linux or macOS. Here the descriptor is
	// dead for good, and retrying on it — which is all this used to do —
	// cannot reach a device that has come back. A fresh open of the same
	// name can, so close the corpse, reopen, and drop the lines on the new
	// handle, as the Windows backend does.
	//
	// The old descriptor goes first, and not only for tidiness: while it is
	// held the kernel keeps the name taken, and a device returning in that
	// time is given the next one (ttyACM1). Once it is closed a device that
	// returns gets the name back, which is what makes the guard's later
	// retries worth making. One that had already returned under another
	// name is not looked for: searching the other ports for something to
	// key is how a station ends up keying a radio that is not its own. A
	// stable name (/dev/serial/by-id/...) follows the device wherever it
	// lands and avoids the question.
	k.closePort()
	if serr := sameDevice("tty", k.dev, k.was, k.place); serr != nil {
		return fmt.Errorf("unkey failed and the port was not reopened — unplug the interface to be certain the transmitter is released: %v (%v)", err, serr)
	}
	p, rerr := k.open(k.dev)
	if rerr != nil {
		return fmt.Errorf("unkey failed and the port cannot be reopened — unplug the interface to be certain the transmitter is released: %v (reopen: %v)", err, rerr)
	}
	k.p = p
	// Opening raised DTR and RTS, exactly as the first open did, and on a
	// Digirig that is a keyed radio until they are cleared.
	if err := k.release(); err != nil {
		// Not left open: a handle that will not take the release is no use
		// for the next key either, and closing it is the one thing left
		// that drops the lines its open raised (the tty layer lowers them
		// on the last close, unless the port was configured not to).
		k.closePort()
		return fmt.Errorf("unkey failed even after reopening the port — unplug the interface to be certain the transmitter is released: %w", err)
	}
	// The caller is told nil, as it must be: the transmitter is released.
	// That the interface dropped while keyed is kept for whoever asks.
	k.recovered++
	return nil
}

// Recovered reports how many releases succeeded only after the port was
// reopened. See ptt.Recovered.
func (k *serialKeyer) Recovered() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.recovered
}

// release drops the lines to their idle state. One definition, used by the
// first open, by Unkey before and after reopening, and by Close, so that "did
// it unkey" has one answer.
func (k *serialKeyer) release() error {
	return k.ioctl(syscall.TIOCMBIC, k.idle)
}

// closePort closes the port and forgets it, so that nothing later reaches
// through a descriptor that is no longer ours.
func (k *serialKeyer) closePort() {
	if k.p == nil {
		return
	}
	_ = k.p.Close()
	k.p = nil
}

func (k *serialKeyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	if k.p == nil {
		return nil
	}
	_ = k.release()
	p := k.p
	k.p = nil
	return p.Close()
}

func (k *serialKeyer) String() string {
	return fmt.Sprintf("serial %s (%s)", k.dev, k.mode)
}
