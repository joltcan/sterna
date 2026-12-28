//go:build linux

package ptt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// CMedia-style USB audio chips (CM108, CM108AH, CM119, CM119B and the many
// clones) expose a HID interface whose output report drives a few GPIO pins.
// Cheap "USB sound fob" interfaces wire one of those pins to PTT, and the AIOC
// can emulate the same interface, so this one backend covers a lot of hardware.
//
// The write is exactly five bytes in a single write() call:
//
//	[0] report ID          always 0
//	[1] write-GPIO command always 0
//	[2] GPIO output values 1 = high
//	[3] data-direction     1 = output; must stay set when unkeying, or the pin
//	                       becomes an input and the PTT line floats instead of
//	                       being driven low
//	[4] SPDIF              unused
//
// Five bytes matters: a four-byte write fails with EPIPE on these devices.
// GPIO3 (bit 2, mask 0x04) is the de-facto PTT pin — it sits on the corner of
// the chip package, so nearly every design uses it.
//
// One deliberate design choice: we always write the complete GPIO byte rather
// than a single-bit update. The AIOC's CM108 emulation ignores the direction
// byte and latches the value byte wholesale, so a masked single-bit write there
// would clear every other GPIO as a side effect.
const (
	cm108ReportLen = 5
	cm108GPIO3Bit  = 2
)

type cm108Keyer struct {
	mu sync.Mutex
	// f is the open hidraw node, or nil after a failed release closed it
	// and nothing could be opened in its place.
	f    *os.File
	dev  string
	mask byte

	// place reports where the device behind a node is attached, and was is
	// its answer when the node was first opened. See place.go.
	place func(class, dev string) string
	was   string

	// closed is set by Close and never cleared, so that an Unkey after Close
	// is refused and does not reopen the node as a lost one would be. See
	// serialKeyer.closed.
	closed bool
	// recovered counts releases that succeeded only on a reopened node.
	recovered int
}

func openCM108(rest string) (Keyer, error) {
	dev := strings.TrimSpace(rest)
	if dev == "" || dev == "auto" {
		found, err := findCM108(hidrawClass)
		if err != nil {
			return nil, err
		}
		dev = found
	}
	f, err := os.OpenFile(dev, os.O_WRONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			// This is the single most common setup failure, so name the fix
			// rather than making the operator search for it.
			return nil, fmt.Errorf("ptt: cannot open %s: permission denied.\n"+
				"HID devices are root-only by default. Install the udev rule:\n"+
				"  sudo cp contrib/udev/99-sterna.rules /etc/udev/rules.d/\n"+
				"  sudo udevadm control --reload-rules\n"+
				"then unplug and replug the interface, and check you are in the 'audio' group", dev)
		}
		return nil, fmt.Errorf("ptt: opening %s: %w", dev, err)
	}
	k := &cm108Keyer{f: f, dev: dev, mask: 1 << cm108GPIO3Bit, place: devicePlace}
	if err := k.set(false); err != nil {
		f.Close()
		return nil, fmt.Errorf("ptt: %s: cannot write HID report: %w", dev, err)
	}
	k.was = k.place("hidraw", dev)
	return k, nil
}

// errNoNode is what keying or releasing reports once the node has been closed
// after a failed release and could not be reopened.
var errNoNode = errors.New("the HID device is not open: it stopped answering and could not be reopened")

func (k *cm108Keyer) set(on bool) error {
	if k.f == nil {
		return errNoNode
	}
	report := make([]byte, cm108ReportLen)
	if on {
		report[2] = k.mask // drive the pin high
	}
	report[3] = k.mask // keep the pin an output in both directions
	n, err := k.f.Write(report)
	if err != nil {
		return err
	}
	if n != cm108ReportLen {
		return fmt.Errorf("wrote %d of %d bytes to the HID report", n, cm108ReportLen)
	}
	return nil
}

func (k *cm108Keyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return errClosed
	}
	return k.set(true)
}

func (k *cm108Keyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return errClosed
	}
	err := k.set(false)
	if err == nil {
		return nil
	}
	// The write failing mid-session means the device dropped off the bus;
	// see serialKeyer.Unkey, which this mirrors, for what was measured and
	// why the dead handle is closed before anything else. The node reopened
	// is the one this keyer was opened on, by name. cm108:auto's search is
	// not run again: it settled which device is this station's once, at
	// startup, with the operator there to read its answer, and a search made
	// in the middle of a failure could settle on another radio's interface.
	k.closeNode()
	if serr := sameDevice("hidraw", k.dev, k.was, k.place); serr != nil {
		return fmt.Errorf("unkey failed and the device was not reopened — unplug the interface to be certain the transmitter is released: %v (%v)", err, serr)
	}
	f, rerr := os.OpenFile(k.dev, os.O_WRONLY, 0)
	if rerr != nil {
		return fmt.Errorf("unkey failed and the device cannot be reopened — unplug the interface to be certain the transmitter is released: %v (reopen: %v)", err, rerr)
	}
	k.f = f
	if err := k.set(false); err != nil {
		// A node that will not take the report is no use for the next key
		// either, so it is not kept.
		k.closeNode()
		return fmt.Errorf("unkey failed even after reopening the device — unplug the interface to be certain the transmitter is released: %w", err)
	}
	k.recovered++
	return nil
}

// Recovered reports how many releases succeeded only after the node was
// reopened. See ptt.Recovered.
func (k *cm108Keyer) Recovered() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.recovered
}

// closeNode closes the node and forgets it, so that nothing later is written
// through a descriptor that is no longer ours.
func (k *cm108Keyer) closeNode() {
	if k.f == nil {
		return
	}
	_ = k.f.Close()
	k.f = nil
}

func (k *cm108Keyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	if k.f == nil {
		return nil
	}
	_ = k.set(false)
	f := k.f
	k.f = nil
	return f.Close()
}

func (k *cm108Keyer) String() string {
	return fmt.Sprintf("cm108 HID %s (GPIO mask 0x%02x)", k.dev, k.mask)
}

// findCM108 looks for a hidraw node belonging to a known CMedia-compatible
// vendor. We match on vendor ID only: the device IDs vary between clones, and
// writing a GPIO report to the wrong device is harmless (it will simply fail).
var cm108Vendors = map[string]string{
	"0d8c": "C-Media (CM108/CM119 family and the fobs built on them)",
	"0c76": "SSS/JMTek clone",
	"1209": "pid.codes community devices, including the AIOC",
}

// hidrawClass is where the kernel lists the machine's hidraw nodes.
const hidrawClass = "/sys/class/hidraw"

// findCM108 searches class, which is hidrawClass for everything but a test:
// the search decides which device a station keys, and a tree a test builds
// is the only way to put two candidates in front of it without two fobs.
func findCM108(class string) (string, error) {
	matches, _ := filepath.Glob(filepath.Join(class, "hidraw*"))
	var candidates []string
	for _, sysPath := range matches {
		// uevent carries HID_ID=<bus>:<vendor>:<product> in hex.
		data, err := os.ReadFile(filepath.Join(sysPath, "device", "uevent"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "HID_ID=") {
				continue
			}
			parts := strings.Split(strings.TrimPrefix(line, "HID_ID="), ":")
			if len(parts) != 3 {
				continue
			}
			vendor := strings.ToLower(strings.TrimLeft(parts[1], "0"))
			for id := range cm108Vendors {
				if vendor == strings.TrimLeft(id, "0") {
					candidates = append(candidates, "/dev/"+filepath.Base(sysPath))
				}
			}
		}
	}
	switch len(candidates) {
	case 0:
		return "", fmt.Errorf("ptt: no CMedia-compatible HID device found; pass an explicit node, e.g. cm108:/dev/hidraw3")
	case 1:
		return candidates[0], nil
	default:
		return "", fmt.Errorf("ptt: multiple candidate HID devices (%s); pass an explicit one to avoid keying the wrong radio",
			strings.Join(candidates, ", "))
	}
}
