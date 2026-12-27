//go:build linux

package ptt

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var (
	cm108Unkeyed = []byte{0, 0, 0x00, 0x04, 0}
	cm108Keyed   = []byte{0, 0, 0x04, 0x04, 0}
)

// openFakeCM108 opens the backend on an ordinary file standing in for a
// hidraw node: every report written to it can be read back.
func openFakeCM108(t *testing.T) (*cm108Keyer, string) {
	t.Helper()
	node := filepath.Join(t.TempDir(), "hidraw9")
	if err := os.WriteFile(node, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := Open("cm108:" + node)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Close() })
	return k.(*cm108Keyer), node
}

// replug makes the node a new device under the same name and kills the handle
// the keyer holds, which is what a USB interface that dropped off the bus and
// came back looks like from here.
func replug(t *testing.T, k *cm108Keyer, node string, back bool) {
	t.Helper()
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	if back {
		if err := os.WriteFile(node, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = k.f.Close()
}

func reports(t *testing.T, node string) []byte {
	t.Helper()
	b, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The same failure as the serial one, on the HID path: the handle dies with
// the device, and a release retried on it can never reach the device that
// came back. The report that unkeys has to arrive at the new node, whole.
func TestUnkeyReachesACM108ThatCameBack(t *testing.T) {
	k, node := openFakeCM108(t)
	if err := k.Key(); err != nil {
		t.Fatal(err)
	}
	if got := reports(t, node); !bytes.Equal(got, append(append([]byte{}, cm108Unkeyed...), cm108Keyed...)) {
		t.Fatalf("before the drop the node holds % x", got)
	}
	replug(t, k, node, true)

	if err := k.Unkey(); err != nil {
		t.Fatalf("unkey failed although the device was back: %v", err)
	}
	if got := reports(t, node); !bytes.Equal(got, cm108Unkeyed) {
		t.Fatalf("the device that came back was sent % x, want the one report that unkeys, % x", got, cm108Unkeyed)
	}
	if n := Recovered(k); n != 1 {
		t.Errorf("the keyer counts %d recovered releases, want 1", n)
	}
	// The station carries on, on the node that answers.
	if err := k.Key(); err != nil {
		t.Fatalf("keying after a release that succeeded: %v", err)
	}
	if got := reports(t, node); !bytes.Equal(got[len(got)-cm108ReportLen:], cm108Keyed) {
		t.Errorf("the next key sent % x", got)
	}
}

// A device that stays away ends where it did before: latched, with nothing
// further sent anywhere.
func TestACM108ThatNeverReturnsStillLatches(t *testing.T) {
	k, node := openFakeCM108(t)
	g := NewGuarded(k, 0, nil)
	if err := g.Key(); err != nil {
		t.Fatal(err)
	}
	replug(t, k, node, false)

	if err := g.Unkey(); !errors.Is(err, ErrTransmitterLost) {
		t.Fatalf("unkey returned %v; want ErrTransmitterLost", err)
	}
	if err := g.Key(); !errors.Is(err, ErrTransmitterLost) {
		t.Errorf("keyed again after the release failed, returning %v", err)
	}
	if err := k.Key(); err == nil {
		t.Error("the keyer accepted a key with no node open")
	}
	if _, err := os.Stat(node); err == nil {
		t.Error("something was created where the device used to be")
	}

	// It comes back after all, and the operator's next release reaches it.
	if err := os.WriteFile(node, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := k.Unkey(); err != nil {
		t.Fatalf("unkey failed once the device was back: %v", err)
	}
	if got := reports(t, node); !bytes.Equal(got, cm108Unkeyed) {
		t.Errorf("the device was sent % x", got)
	}
	if err := g.Close(); err != nil {
		t.Errorf("close after a lost device: %v", err)
	}
}

// Closed is not lost. A release asked of a closed keyer must not go looking
// for the device: the node is not opened again and nothing is written to it.
func TestAClosedCM108KeyerOpensNothing(t *testing.T) {
	k, node := openFakeCM108(t)
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	before := reports(t, node)
	if err := k.Unkey(); !errors.Is(err, errClosed) {
		t.Errorf("unkey after close returned %v; want errClosed", err)
	}
	if err := k.Key(); !errors.Is(err, errClosed) {
		t.Errorf("key after close returned %v; want errClosed", err)
	}
	if k.f != nil {
		t.Error("the node was opened again after close")
	}
	if got := reports(t, node); !bytes.Equal(got, before) {
		t.Errorf("a closed keyer wrote % x to the node", got[len(before):])
	}
	if err := k.Close(); err != nil {
		t.Errorf("a second close: %v", err)
	}
}

// A node that opens and then refuses the report is not a release, and is not
// kept. /dev/full opens for anyone and fails every write.
func TestAReopenedCM108ThatRefusesTheReportIsClosedAndReported(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full here")
	}
	k, node := openFakeCM108(t)
	if err := k.Key(); err != nil {
		t.Fatal(err)
	}
	replug(t, k, node, false)
	if err := os.Symlink("/dev/full", node); err != nil {
		t.Fatal(err)
	}
	if err := k.Unkey(); err == nil {
		t.Fatal("unkey reported success on a node that refused the report")
	}
	if k.f != nil {
		t.Error("the node that refused the report was kept open")
	}
	if err := k.Key(); err == nil {
		t.Error("the keyer accepted a key after a release that failed")
	}
}

// hidraw numbers are handed out in the order devices appear, so after a hub
// reset the old number can be a keyboard, or the interface of another radio.
// A node that is not the device this station opened gets no report at all.
func TestACM108NodeThatIsAnotherDeviceIsNeverWritten(t *testing.T) {
	k, node := openFakeCM108(t)
	if err := k.Key(); err != nil {
		t.Fatal(err)
	}
	k.was = "/sys/devices/usb1/1-1/1-1.2/1-1.2:1.3/0003:0D8C:000C"
	k.place = func(string, string) string { return "/sys/devices/usb1/1-1/1-1.3/1-1.3:1.3/0003:0D8C:000C" }
	replug(t, k, node, true)

	if err := k.Unkey(); err == nil {
		t.Fatal("unkey reported success on another device's node")
	}
	if got := reports(t, node); len(got) != 0 {
		t.Errorf("another device's node was sent % x", got)
	}
}

// A key that fails is released as though it had worked: the guard sends the
// release, and through the reopen Unkey already had it reaches a device that
// came back. The guard used to take the error to mean nothing was keyed and
// send nothing. The fake here cannot key and then report failure, so what
// this shows is the release arriving; the guard's own tests show the line.
func TestACM108KeyThatFailsIsReleased(t *testing.T) {
	k, node := openFakeCM108(t)
	g := NewGuarded(k, 0, nil)
	replug(t, k, node, true)

	err := g.Key()
	if err == nil {
		t.Fatal("key reported success on a dead handle")
	}
	if errors.Is(err, ErrTransmitterLost) || g.Lost() {
		t.Fatalf("the release went through and the station latched: %v", err)
	}
	if got := reports(t, node); !bytes.Equal(got, cm108Unkeyed) {
		t.Fatalf("after a key that failed the device was sent % x, want the report that unkeys, % x", got, cm108Unkeyed)
	}
	// The station carries on, on the node that answers.
	if err := g.Key(); err != nil {
		t.Fatalf("the next key: %v", err)
	}
	if got := reports(t, node); !bytes.Equal(got[len(got)-cm108ReportLen:], cm108Keyed) {
		t.Errorf("the next key sent % x", got)
	}
	if err := g.Unkey(); err != nil {
		t.Errorf("unkey: %v", err)
	}
}
