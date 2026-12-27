package ptt

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// A release that fails is retried on a fresh open of the same device name
// (see serialKeyer.Unkey and cm108Keyer.Unkey). A name is not a device,
// though. After a USB hub resets, everything behind it comes back and takes
// the free names in whatever order it enumerates, so /dev/ttyUSB0 can be
// somebody else: a GPS, or the interface of a second radio. Opening a serial
// port raises its control lines, which is what keys a Digirig, so a wrong
// guess here is a transmission on a radio this station was never given.
//
// So the keyer remembers where its device was attached when it first opened
// it, and adopts a reopened name only if the device there is attached at the
// same place. On Linux sysfs says where: the path of the USB interface, which
// names the controller and the chain of ports and does not change when the
// device re-enumerates on the same socket. Elsewhere, and for a device sysfs
// cannot place, there is nothing to compare and the name is trusted, as the
// Windows backend trusts a COM name.
//
// The failure direction is the old behaviour: a device that cannot be shown
// to be the same one is not opened, the release fails, and the station
// latches as unable to unkey.

// devicePlace reports where the device behind a /dev node is attached, or ""
// when that cannot be told. class is the sysfs class the node belongs to,
// "tty" or "hidraw".
func devicePlace(class, dev string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	// The name may be a stable alias such as /dev/serial/by-id/...; what
	// sysfs knows is the node it points at.
	node, err := filepath.EvalSymlinks(dev)
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join("/sys/class", class, filepath.Base(node)))
	if err != nil {
		return ""
	}
	return placeOf(class, resolved)
}

// placeOf cuts the resolved path of /sys/class/<class>/<node> down to the
// part that says where the device is attached and what it is, dropping the
// parts that change when it re-enumerates: the node's own name, and the
// counter the HID layer appends to each device it has ever seen.
//
// Separate from devicePlace so the cutting is tested on every platform. The
// path shapes in the test are the kernel's layouts for cdc-acm, usb-serial
// and usbhid as documented; they were not read off this project's hardware.
func placeOf(class, resolved string) string {
	i := strings.LastIndex(resolved, "/"+class+"/")
	if i < 0 {
		return ""
	}
	node := resolved[i+len(class)+2:]
	place := resolved[:i]
	switch class {
	case "tty":
		// usb-serial puts a directory named after the node between the USB
		// interface and the tty: .../1-1.3:1.0/ttyUSB0/tty/ttyUSB0.
		if filepath.Base(place) == node {
			place = filepath.Dir(place)
		}
	case "hidraw":
		// .../1-2:1.3/0003:0D8C:000C.0007/hidraw/hidraw3: bus, vendor and
		// product, then a counter that goes up every time the device
		// appears. Vendor and product stay; the counter goes.
		if j := strings.LastIndex(place, "."); j > strings.LastIndex(place, "/") {
			place = place[:j]
		}
	}
	return place
}

// sameDevice decides whether the device now answering to dev may be opened as
// the one that was first opened there. was is devicePlace at that first open.
// A nil error means go ahead.
func sameDevice(class, dev, was string, place func(class, dev string) string) error {
	if was == "" {
		return nil
	}
	switch now := place(class, dev); now {
	case was:
		return nil
	case "":
		return fmt.Errorf("%s is not there", dev)
	default:
		return fmt.Errorf("a different device now answers to %s (attached at %s; this station's interface was at %s)", dev, now, was)
	}
}
