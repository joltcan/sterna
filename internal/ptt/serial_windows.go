//go:build windows

package ptt

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// serialKeyer asserts modem control lines (RTS and/or DTR) on a COM port.
//
// The line modes and the hardware behind them are documented in
// serial_unix.go; the semantics here are identical, only the plumbing
// differs. Windows has no bitmask ioctl for modem lines — kernel32's
// EscapeCommFunction sets or clears one line per call — so each mode's
// bitmasks become a short ordered sequence of escape codes.
//
// The same two hardware details apply as on Unix. Opening the port tends to
// raise DTR (and often RTS) — the driver applies its stored DCB, whose common
// default is DTR_CONTROL_ENABLE — which keys the radio until we intervene, so
// both lines are dropped immediately and unconditionally, and failure to drop
// them is fatal: better no serial backend than one that cannot unkey. And no
// data is ever written to the port — on the AIOC the PTT line and the serial
// TX line share one contact.
//
// The DCB is not left to the driver's stored defaults, though. Every open
// rewrites it with all flow control off (fRtsControl/fDtrControl DISABLE, no
// CTS/DSR/XON handshaking) and sets non-blocking timeouts. A stored
// RTS_CONTROL_HANDSHAKE makes the escapes fail; stored handshake bits can
// wedge the driver in ways the escape-only path never exercises; and this is
// the initialization every long-lived Windows keyer (hamlib, fldigi, .NET
// SerialPort) performs. SetCommState produces only control requests on the
// wire — nothing reaches the shared TX/PTT contact — so the AIOC concern
// above does not apply to it.
type serialKeyer struct {
	mu sync.Mutex
	h  syscall.Handle

	keyOps  []uintptr // escape codes asserting the keyed state, in order
	idleOps []uintptr // escape codes returning both lines low

	dev  string
	mode string
}

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procEscapeCommFunction = kernel32.NewProc("EscapeCommFunction")
	procGetCommState       = kernel32.NewProc("GetCommState")
	procSetCommState       = kernel32.NewProc("SetCommState")
	procSetCommTimeouts    = kernel32.NewProc("SetCommTimeouts")
)

// dcb mirrors the Win32 DCB struct; every field sits at its natural
// alignment, so the Go layout matches without tricks.
type dcb struct {
	length     uint32
	baudRate   uint32
	flags      uint32
	wReserved  uint16
	xonLim     uint16
	xoffLim    uint16
	byteSize   byte
	parity     byte
	stopBits   byte
	xonChar    byte
	xoffChar   byte
	errorChar  byte
	eofChar    byte
	evtChar    byte
	wReserved1 uint16
}

type commTimeouts struct {
	readInterval        uint32
	readTotalMultiplier uint32
	readTotalConstant   uint32
	writeTotalMult      uint32
	writeTotalConstant  uint32
}

// configurePort puts the port in the state the keyer depends on: binary
// mode, every hardware and software flow control off, lines under manual
// control only, and reads that can never block. Failing here is fatal to
// the open — a port whose flow-control state is unknown is a port whose
// PTT behavior is unknown.
func configurePort(h syscall.Handle) error {
	var d dcb
	d.length = uint32(unsafe.Sizeof(d))
	if r, _, err := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("GetCommState: %v", err)
	}
	// Keep the stored baud/framing (never used for data), clear every flag
	// except fBinary (bit 0), which must be set: this zeroes fOutxCtsFlow,
	// fOutxDsrFlow, fDsrSensitivity, fOutX/fInX, and sets fDtrControl and
	// fRtsControl to DISABLE so the escapes have sole authority.
	d.flags = 1
	if r, _, err := procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("SetCommState: %v", err)
	}
	t := commTimeouts{readInterval: 0xFFFFFFFF} // non-blocking reads; we never read
	if r, _, err := procSetCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&t))); r == 0 {
		return fmt.Errorf("SetCommTimeouts: %v", err)
	}
	return nil
}

// modeRTSDCB names the alternative keying route. It is a constant because it
// is referenced from the open, the key, the release and the help text, and a
// typo in any one of them would silently fall back to the other path.
const modeRTSDCB = "rts-dcb"

// EscapeCommFunction codes, from winbase.h.
const (
	setRTS = 3 // SETRTS
	clrRTS = 4 // CLRRTS
	setDTR = 5 // SETDTR
	clrDTR = 6 // CLRDTR
)

func openSerial(dev, mode string) (Keyer, error) {
	k := &serialKeyer{dev: dev, mode: mode, idleOps: []uintptr{clrRTS, clrDTR}}
	switch mode {
	case "rts":
		k.keyOps = []uintptr{setRTS}
	case modeRTSDCB:
		// Same pin as "rts", reached through SetCommState instead. Keying is
		// handled separately; these are only the fallback for release.
		k.keyOps = []uintptr{setRTS}
	case "dtr":
		k.keyOps = []uintptr{setDTR}
	case "dtr-rts":
		// Clear first: the "low" line must already be low before the "high"
		// line goes up, or the radio sees a brief invalid state.
		k.keyOps = []uintptr{clrRTS, setDTR}
	default:
		return nil, fmt.Errorf("ptt: serial mode must be rts, rts-dcb, dtr or dtr-rts, got %q", mode)
	}

	h, err := openPort(dev)
	if err != nil {
		return nil, err
	}
	k.h = h
	// Opening the port may have raised the control lines; drop them before
	// anything else so a stray transmission ends as quickly as possible. This
	// also catches a port stuck in RTS/DTR handshake flow control, where
	// EscapeCommFunction is defined to fail rather than fight the driver.
	if err := k.escape(k.idleOps, true); err != nil {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("ptt: %s: cannot control modem lines: %w", dev, err)
	}
	return k, nil
}

// openPort opens dev for line control. A bare name only resolves COM1
// through COM9; the \\.\ device-namespace form works for every port, so it
// is added to any name that lacks it.
func openPort(dev string) (syscall.Handle, error) {
	path := dev
	if !strings.HasPrefix(path, `\\`) {
		path = `\\.\` + path
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("ptt: device name %q: %w", dev, err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		if err == syscall.ERROR_ACCESS_DENIED {
			return 0, fmt.Errorf("ptt: opening %s: %w (is another program holding the port?)", dev, err)
		}
		return 0, fmt.Errorf("ptt: opening %s: %w", dev, err)
	}
	if err := configurePort(h); err != nil {
		syscall.CloseHandle(h)
		return 0, fmt.Errorf("ptt: configuring %s: %w", dev, err)
	}
	return h, nil
}

// escape runs EscapeCommFunction once per code. keepGoing makes it attempt
// every code even after a failure and report the first error — unkeying wants
// a best effort on each line — while keying must stop at the first failure
// instead, so a composite mode is never left half asserted.
func (k *serialKeyer) escape(ops []uintptr, keepGoing bool) error {
	var first error
	for _, op := range ops {
		if r, _, err := procEscapeCommFunction.Call(uintptr(k.h), op); r == 0 {
			if !keepGoing {
				return err
			}
			if first == nil {
				first = err
			}
		}
	}
	return first
}

// setRTSViaDCB asserts or releases RTS through SetCommState rather than
// EscapeCommFunction.
//
// Both reach the same pin by different routes through the driver.
// EscapeCommFunction is the direct line-control call; SetCommState rewrites
// the port configuration with fRtsControl set to ENABLE or DISABLE, which is
// what .NET's SerialPort.RtsEnable and most Delphi serial code do — which is
// to say, what a great deal of existing amateur radio software does.
//
// This exists because a Windows station resets its USB interface when sterna
// keys it and reportedly does not when other software keys the same cable. If
// that difference is real, the API path is the first place to look, and
// offering both is far cheaper than arguing about which one a closed-source
// program uses.
func (k *serialKeyer) setRTSViaDCB(on bool) error {
	var d dcb
	d.length = uint32(unsafe.Sizeof(d))
	if r, _, err := procGetCommState.Call(uintptr(k.h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("GetCommState: %v", err)
	}
	// fRtsControl is bits 12-13 of the flags word: 0 = DISABLE (line low),
	// 1 = ENABLE (line high). Clear the field before setting it, and keep
	// fBinary, which must always be set.
	d.flags = (d.flags &^ (0x3 << 12)) | 1
	if on {
		d.flags |= 1 << 12
	}
	if r, _, err := procSetCommState.Call(uintptr(k.h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("SetCommState: %v", err)
	}
	return nil
}

func (k *serialKeyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.mode == modeRTSDCB {
		return k.setRTSViaDCB(true)
	}
	return k.escape(k.keyOps, false)
}

func (k *serialKeyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	err := k.release()
	if err == nil {
		return nil
	}
	// The escapes failing mid-session — typically with ERROR_ACCESS_DENIED —
	// means the USB device behind the port dropped and re-enumerated, which
	// RF from our own transmission getting into the USB cable does reliably.
	// That leaves this handle permanently dead while the chip, or the
	// driver's stored defaults re-applied on re-enumeration, may be holding
	// the keyed line up: a transmitter stuck on with nobody in control. A
	// fresh open of the same name reaches the re-enumerated device, so close
	// the corpse, reopen, and drop the lines on the new handle. The old
	// handle must go first: the exclusive open would otherwise block its own
	// replacement in the case where the device never actually left.
	syscall.CloseHandle(k.h)
	k.h = syscall.InvalidHandle
	h, rerr := openPort(k.dev)
	if rerr != nil {
		return fmt.Errorf("unkey failed and the port cannot be reopened — unplug the interface to be certain the transmitter is released: %v (reopen: %v)", err, rerr)
	}
	k.h = h
	if err := k.release(); err != nil {
		return fmt.Errorf("unkey failed even after reopening the port — unplug the interface to be certain the transmitter is released: %w", err)
	}
	return nil
}

// release drops the lines by whichever route this keyer uses. Releasing has to
// match keying: a mode that raised RTS through SetCommState and then lowered
// it with EscapeCommFunction would be testing a mixture of the two paths, and
// a mixture is the one thing this comparison must not measure.
func (k *serialKeyer) release() error {
	if k.mode == modeRTSDCB {
		return k.setRTSViaDCB(false)
	}
	return k.escape(k.idleOps, true)
}

func (k *serialKeyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.h == syscall.InvalidHandle {
		return nil
	}
	_ = k.release()
	return syscall.CloseHandle(k.h)
}

func (k *serialKeyer) String() string {
	return fmt.Sprintf("serial %s (%s)", k.dev, k.mode)
}
