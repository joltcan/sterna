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
	f  *os.File

	keySet   int32 // lines to assert when keying
	keyClear int32 // lines to de-assert when keying
	idle     int32 // lines to clear when idle

	dev  string
	mode string
}

func openSerial(dev, mode string) (Keyer, error) {
	k := &serialKeyer{dev: dev, mode: mode, idle: syscall.TIOCM_RTS | syscall.TIOCM_DTR}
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

	f, err := os.OpenFile(dev, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, serialOpenError(dev, err)
	}
	k.f = f
	// Opening the port asserted the control lines; drop them before anything
	// else so a stray transmission ends as quickly as possible.
	if err := k.ioctl(syscall.TIOCMBIC, k.idle); err != nil {
		f.Close()
		return nil, fmt.Errorf("ptt: %s: cannot control modem lines: %w", dev, err)
	}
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
	if bits == 0 {
		return nil
	}
	b := bits
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, k.f.Fd(), req, uintptr(unsafe.Pointer(&b)))
	if errno != 0 {
		return errno
	}
	return nil
}

func (k *serialKeyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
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
	return k.ioctl(syscall.TIOCMBIC, k.idle)
}

func (k *serialKeyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.ioctl(syscall.TIOCMBIC, k.idle)
	return k.f.Close()
}

func (k *serialKeyer) String() string {
	return fmt.Sprintf("serial %s (%s)", k.dev, k.mode)
}
