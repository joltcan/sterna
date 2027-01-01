//go:build linux || darwin

package ptt

import (
	"errors"
	"syscall"
	"testing"
)

// fakeTTY stands in for the serial ports of a machine: every open of the name
// makes a new port, as it does when a USB interface has dropped off the bus
// and come back.
type fakeTTY struct {
	t     *testing.T
	ports []*fakePort
	// opens counts attempts, successful or not.
	opens int
	// openErr fails an open while failOpens of them remain; negative fails
	// every one.
	openErr   error
	failOpens int
	// deaf makes the next ports opened refuse their line ioctls: a node that
	// exists and opens but does not answer.
	deaf bool
	// at is where the device behind the name is attached; "" is a machine
	// that cannot say.
	at string
}

func (y *fakeTTY) place(string, string) string { return y.at }

// fakePort is one open of the port. high is which control lines are asserted
// — what the radio sees.
type fakePort struct {
	t    *testing.T
	high int32
	dead bool // the device behind it has gone; every ioctl fails
	// lostAck makes a line being raised take effect and report failure: the
	// device acted and the acknowledgement was lost.
	lostAck bool
	closed  bool
	calls   int
	// did is every line change asked of the port, in order.
	did []lineChange
}

// lineChange is one TIOCMBIS or TIOCMBIC and the lines it named.
type lineChange struct {
	req  uintptr
	bits int32
}

func (y *fakeTTY) open(string) (serialPort, error) {
	y.opens++
	if y.openErr != nil && y.failOpens != 0 {
		if y.failOpens > 0 {
			y.failOpens--
		}
		return nil, y.openErr
	}
	// The tty layer raises both lines on open, which keys a Digirig until
	// they are cleared. The fake does the same so a reopen that forgot to
	// clear them shows as a keyed radio.
	p := &fakePort{t: y.t, high: syscall.TIOCM_DTR | syscall.TIOCM_RTS, dead: y.deaf}
	y.ports = append(y.ports, p)
	return p, nil
}

func (p *fakePort) lines(req uintptr, bits int32) error {
	if p.closed {
		// The descriptor's number may belong to something else by now.
		p.t.Error("an ioctl was sent through a port that had been closed")
		return syscall.EBADF
	}
	p.calls++
	p.did = append(p.did, lineChange{req, bits})
	if p.dead {
		return syscall.EIO
	}
	switch req {
	case syscall.TIOCMBIS:
		p.high |= bits
		if p.lostAck {
			return syscall.ETIMEDOUT
		}
	case syscall.TIOCMBIC:
		p.high &^= bits
	}
	return nil
}

func (p *fakePort) Close() error {
	if p.closed {
		p.t.Error("a port was closed twice")
	}
	p.closed = true
	return nil
}

func (y *fakeTTY) last() *fakePort { return y.ports[len(y.ports)-1] }

// keyedFake opens a keyer on a fake port, wraps it in the guard every
// deployment uses, and keys it.
func keyedFake(t *testing.T, mode, at string) (*Guarded, *serialKeyer, *fakeTTY) {
	t.Helper()
	y := &fakeTTY{t: t, at: at}
	k, err := newSerialKeyer("/dev/ttyFAKE0", mode, y.open, y.place)
	if err != nil {
		t.Fatal(err)
	}
	if y.last().high != 0 {
		t.Fatalf("opening the port left lines %#x asserted", y.last().high)
	}
	g := NewGuarded(k, 0, nil)
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if y.last().high == 0 {
		t.Fatal("keying asserted nothing")
	}
	return g, k, y
}

// The failure this is for: RF from the station's own transmission reset a
// Digirig's USB hub while keyed (measured 2026-08-04, on Windows; see
// Guarded.lost in ptt.go). On Linux and macOS the keyer then held a dead
// descriptor and every retry went to it, so a device that came back was never
// reached. A fresh open of the same name reaches it. Not reproduced on
// hardware on these systems.
func TestUnkeyReachesASerialDeviceThatCameBack(t *testing.T) {
	for _, mode := range []string{"rts", "dtr", "dtr-rts"} {
		_, k, y := keyedFake(t, mode, "")
		old := y.last()
		old.dead = true

		if n := Recovered(k); n != 0 {
			t.Fatalf("%s: %d recovered releases before anything failed", mode, n)
		}
		if err := k.Unkey(); err != nil {
			t.Fatalf("%s: unkey failed although the device was back: %v", mode, err)
		}
		// The release succeeded, so the count is the only trace that the
		// interface dropped while keyed.
		if n := Recovered(k); n != 1 {
			t.Errorf("%s: the keyer counts %d recovered releases, want 1", mode, n)
		}
		if !old.closed {
			t.Errorf("%s: the dead port was left open", mode)
		}
		if len(y.ports) != 2 {
			t.Fatalf("%s: %d ports were opened, want the original and one replacement", mode, len(y.ports))
		}
		if fresh := y.last(); fresh.high != 0 {
			t.Errorf("%s: the reopened port was left with lines %#x asserted — opening raises them, and that keys the radio", mode, fresh.high)
		}
		// And the station carries on, on the port that answers.
		before := old.calls
		if err := k.Key(); err != nil {
			t.Fatalf("%s: keying after a release that succeeded: %v", mode, err)
		}
		if y.last().high == 0 || old.calls != before {
			t.Errorf("%s: the next key did not go to the reopened port", mode)
		}
		if err := k.Close(); err != nil {
			t.Errorf("%s: close: %v", mode, err)
		}
		if y.last().high != 0 || !y.last().closed {
			t.Errorf("%s: close left the port open or keyed", mode)
		}
	}
}

// A device that does not come back must end where it did before: the station
// latched, and no further key reaching any hardware.
func TestASerialDeviceThatNeverReturnsStillLatches(t *testing.T) {
	g, k, y := keyedFake(t, "rts", "")
	y.last().dead = true
	y.openErr, y.failOpens = syscall.ENOENT, -1

	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("unkey returned %v; want ErrTransmitterLost", err)
	}
	if n := g.Recovered(); n != 0 {
		t.Errorf("a release that never succeeded was counted as recovered (%d)", n)
	}
	if y.opens != 1+4 {
		t.Errorf("the port was opened %d times; want the first open and one try per release attempt", y.opens)
	}
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) {
		t.Errorf("keyed again after the release failed, returning %v", err)
	}
	// Past the guard too: with no port there is nothing to key.
	if err := k.Key(); err == nil {
		t.Error("the keyer accepted a key with no port open")
	}
	if len(y.ports) != 1 || !y.ports[0].closed {
		t.Error("the dead port was not closed, or something else was opened")
	}
	// Shutting down after that must not touch the closed port again.
	if err := g.Close(); err != nil {
		t.Errorf("close after a lost device: %v", err)
	}
}

// A node that opens but will not take the ioctl is not a release. The open
// itself raised the lines, so the handle must be closed again — which drops
// them — and the failure reported.
func TestAReopenedPortThatWillNotClearItsLinesIsClosedAndReported(t *testing.T) {
	_, k, y := keyedFake(t, "rts", "")
	y.last().dead = true
	y.deaf = true

	if err := k.Unkey(); err == nil {
		t.Fatal("unkey reported success on a port that refused the release")
	}
	if !y.last().closed {
		t.Error("the port that refused the release was left open, with the lines its open raised")
	}
	if err := k.Key(); err == nil {
		t.Error("the keyer accepted a key after a release that failed")
	}
	// The device recovers: the next attempt opens it afresh and succeeds.
	y.deaf = false
	if err := k.Unkey(); err != nil {
		t.Fatalf("unkey failed once the device answered again: %v", err)
	}
	if y.last().high != 0 {
		t.Errorf("lines %#x left asserted", y.last().high)
	}
}

// The device is usually gone for a moment before it is back. The guard
// retries for that reason, and a retry has to open the port again rather
// than find a keyer that gave up on the first.
func TestALaterRetryReachesASerialDeviceThatTookASecond(t *testing.T) {
	g, _, y := keyedFake(t, "dtr-rts", "")
	y.last().dead = true
	y.openErr, y.failOpens = syscall.ENOENT, 2

	if err := g.Unkey(); err != nil {
		t.Fatalf("unkey gave up while the device was still coming back: %v", err)
	}
	if g.Lost() {
		t.Error("latched as lost although the release succeeded")
	}
	// Through the guard, which is what a station holds, and once for the
	// drop however many attempts it took.
	if n := g.Recovered(); n != 1 {
		t.Errorf("the guard counts %d recovered releases, want 1", n)
	}
	// An ordinary release afterwards is not another one.
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	if err := g.Unkey(); err != nil {
		t.Fatal(err)
	}
	if n := g.Recovered(); n != 1 {
		t.Errorf("an ordinary release moved the count to %d", n)
	}
	if y.last().high != 0 {
		t.Errorf("lines %#x left asserted on the device that came back", y.last().high)
	}
}

// After a hub reset the name can belong to something else: a GPS, or the
// interface of another radio. Opening a serial port raises its lines, which
// keys a Digirig, so the wrong device must not even be opened — and a station
// that cannot find its own interface ends latched, as before.
func TestAReturnedNameThatIsAnotherDeviceIsNeverOpened(t *testing.T) {
	const mine, theirs = "/sys/devices/usb1/1-1/1-1.2/1-1.2:1.0", "/sys/devices/usb1/1-1/1-1.3/1-1.3:1.0"
	g, k, y := keyedFake(t, "rts", mine)
	y.last().dead = true
	y.at = theirs

	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("unkey returned %v; want ErrTransmitterLost", err)
	}
	if y.opens != 1 {
		t.Errorf("the name was opened %d more times although another device held it", y.opens-1)
	}
	if err := k.Key(); err == nil {
		t.Error("the keyer accepted a key with no port of its own open")
	}

	// The same device back at the same place is reopened, whatever sysfs
	// calls its node this time.
	_, k, y = keyedFake(t, "rts", mine)
	y.last().dead = true
	if err := k.Unkey(); err != nil {
		t.Fatalf("unkey failed although the same device was back: %v", err)
	}
	if len(y.ports) != 2 || y.last().high != 0 {
		t.Error("the returned device was not reopened and released")
	}

	// A place that can no longer be read is not evidence that it is the same.
	_, k, y = keyedFake(t, "rts", mine)
	y.last().dead = true
	y.at = ""
	if err := k.Unkey(); err == nil || y.opens != 1 {
		t.Errorf("a device that could not be placed was opened (%d opens, err %v)", y.opens-1, err)
	}
}

// Closed is not lost. With the port forgotten in both cases, an Unkey after
// Close used to take the recovery path: it opened the device again — which
// raises DTR and RTS, a keyed Digirig until they are cleared — and left that
// port open for the rest of the process. A closed keyer opens nothing.
func TestAClosedSerialKeyerOpensNothing(t *testing.T) {
	y := &fakeTTY{t: t}
	k, err := newSerialKeyer("/dev/ttyFAKE0", "rts", y.open, y.place)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if err := k.Unkey(); !errors.Is(err, errClosed) {
		t.Errorf("unkey after close returned %v; want errClosed", err)
	}
	if err := k.Key(); !errors.Is(err, errClosed) {
		t.Errorf("key after close returned %v; want errClosed", err)
	}
	if y.opens != 1 || len(y.ports) != 1 {
		t.Errorf("the port was opened %d times; want only the first", y.opens)
	}
	if err := k.Close(); err != nil {
		t.Errorf("a second close: %v", err)
	}

	// The same after the port was lost and then closed: the state that was
	// indistinguishable from plain lost.
	g, k, y := keyedFake(t, "rts", "")
	y.last().dead = true
	y.openErr, y.failOpens = syscall.ENOENT, -1
	_ = g.Unkey()
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	y.openErr = nil
	opens := y.opens
	if err := k.Unkey(); !errors.Is(err, errClosed) {
		t.Errorf("unkey after losing the port and closing returned %v; want errClosed", err)
	}
	if y.opens != opens {
		t.Error("a closed keyer opened the device that came back")
	}
}

// The same shape on a serial line: the ioctl that raises the keying line
// reports failure after the device acted on it. A USB serial adapter sets its
// lines by a control transfer, and one that timed out may still have arrived.
// The guard used to take the error to mean nothing was keyed.
func TestASerialKeyThatFailsEndsWithTheLinesLow(t *testing.T) {
	for _, mode := range []string{"rts", "dtr", "dtr-rts"} {
		y := &fakeTTY{t: t}
		k, err := newSerialKeyer("/dev/ttyFAKE0", mode, y.open, y.place)
		if err != nil {
			t.Fatal(err)
		}
		p := y.last()
		p.lostAck = true
		g := NewGuarded(k, 0, nil)

		if err := g.Key(); err == nil {
			t.Fatalf("%s: key reported success", mode)
		} else if errors.Is(err, ErrTransmitterLost) {
			t.Fatalf("%s: the release went through and the station latched: %v", mode, err)
		}
		if p.high != 0 {
			t.Errorf("%s: a key that failed left lines %#x asserted", mode, p.high)
		}
		if err := g.Unkey(); err != nil {
			t.Errorf("%s: unkey after a failed key: %v", mode, err)
		}
		p.lostAck = false
		if err := g.Key(); err != nil || p.high == 0 {
			t.Errorf("%s: the next key: %v, lines %#x", mode, err, p.high)
		}
		_ = g.Close()
	}
}

// And where the port died as it was keyed, the release reaches the device
// that came back, through the reopen Unkey already had.
func TestASerialKeyThatFailsIsReleasedOnAReopenedPort(t *testing.T) {
	y := &fakeTTY{t: t}
	k, err := newSerialKeyer("/dev/ttyFAKE0", "rts", y.open, y.place)
	if err != nil {
		t.Fatal(err)
	}
	old := y.last()
	old.dead = true
	g := NewGuarded(k, 0, nil)
	if err := g.Key(); err == nil || errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("key returned %v; want the keyer's error and no latch", err)
	}
	if len(y.ports) != 2 || !old.closed {
		t.Fatalf("the dead port was not replaced: %d ports, closed=%v", len(y.ports), old.closed)
	}
	if y.last().high != 0 {
		t.Errorf("the reopened port was left with lines %#x asserted", y.last().high)
	}
	// The release counts as one that needed a reopen although nothing was
	// keyed. The count cannot tell that from a drop while keyed; the radio
	// can, because it knows the key failed, and words its warning by it
	// (TestAKeyThatFailsOnADroppedInterfaceIsNotLoggedAsDroppedWhileKeyed).
	if n := Recovered(g); n != 1 {
		t.Errorf("the release on the reopened port was counted %d times, want 1", n)
	}
	if err := g.Key(); err != nil || y.last().high == 0 {
		t.Errorf("the next key on the reopened port: %v, lines %#x", err, y.last().high)
	}
	_ = g.Close()
}
