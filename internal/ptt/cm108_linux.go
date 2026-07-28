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
	mu   sync.Mutex
	f    *os.File
	dev  string
	mask byte
}

func openCM108(rest string) (Keyer, error) {
	dev := strings.TrimSpace(rest)
	if dev == "" || dev == "auto" {
		found, err := findCM108()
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
	k := &cm108Keyer{f: f, dev: dev, mask: 1 << cm108GPIO3Bit}
	if err := k.set(false); err != nil {
		f.Close()
		return nil, fmt.Errorf("ptt: %s: cannot write HID report: %w", dev, err)
	}
	return k, nil
}

func (k *cm108Keyer) set(on bool) error {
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
	return k.set(true)
}

func (k *cm108Keyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.set(false)
}

func (k *cm108Keyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.set(false)
	return k.f.Close()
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

func findCM108() (string, error) {
	matches, _ := filepath.Glob("/sys/class/hidraw/hidraw*")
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
