package ptt

import "testing"

// The place has to be the same before and after a device re-enumerates on
// the same socket, and different for a device on another one. The paths are
// the kernel's layouts for the three drivers these interfaces use (cdc-acm
// for an AIOC's serial port, usb-serial for a Digirig's CP2102, usbhid for a
// CM108); they are written from the kernel's documented layout, not read off
// a station.
func TestPlaceSurvivesReenumerationAndTellsSocketsApart(t *testing.T) {
	for _, c := range []struct {
		class, before, after string
	}{
		// cdc-acm: the node came back as ttyACM1 because ttyACM0 was held.
		{"tty", "/sys/devices/platform/soc/usb1/1-1/1-1.2/1-1.2:1.1/tty/ttyACM0",
			"/sys/devices/platform/soc/usb1/1-1/1-1.2/1-1.2:1.1/tty/ttyACM1"},
		// usb-serial: a directory named after the node sits in between.
		{"tty", "/sys/devices/platform/soc/usb1/1-1/1-1.3/1-1.3:1.0/ttyUSB0/tty/ttyUSB0",
			"/sys/devices/platform/soc/usb1/1-1/1-1.3/1-1.3:1.0/ttyUSB1/tty/ttyUSB1"},
		// usbhid: the trailing counter goes up each time the device appears.
		{"hidraw", "/sys/devices/platform/soc/usb1/1-1/1-1.2/1-1.2:1.3/0003:0D8C:000C.0007/hidraw/hidraw3",
			"/sys/devices/platform/soc/usb1/1-1/1-1.2/1-1.2:1.3/0003:0D8C:000C.0009/hidraw/hidraw4"},
	} {
		a, b := placeOf(c.class, c.before), placeOf(c.class, c.after)
		if a == "" || a != b {
			t.Errorf("%s: the same device re-enumerated reads as %q then %q", c.class, a, b)
		}
	}
	// Two interfaces of the same make on neighbouring sockets are different
	// devices, which is the whole reason to ask.
	a := placeOf("tty", "/sys/devices/platform/soc/usb1/1-1/1-1.2/1-1.2:1.0/ttyUSB0/tty/ttyUSB0")
	b := placeOf("tty", "/sys/devices/platform/soc/usb1/1-1/1-1.3/1-1.3:1.0/ttyUSB0/tty/ttyUSB0")
	if a == b {
		t.Errorf("two sockets read as the same place %q", a)
	}
	// A different product in the same socket is a different device too.
	a = placeOf("hidraw", "/sys/devices/usb1/1-1/1-1:1.3/0003:0D8C:000C.0007/hidraw/hidraw3")
	b = placeOf("hidraw", "/sys/devices/usb1/1-1/1-1:1.3/0003:046D:C31C.0008/hidraw/hidraw3")
	if a == b {
		t.Errorf("two products read as the same place %q", a)
	}
	// A path that is not one of this class has no place, and no place means
	// no comparison rather than a wrong one.
	if got := placeOf("tty", "/sys/devices/virtual/misc/whatever"); got != "" {
		t.Errorf("a path with no tty in it was placed at %q", got)
	}
}

func TestSameDeviceTrustsANameOnlyWhenItCannotCheck(t *testing.T) {
	at := func(p string) func(string, string) string { return func(string, string) string { return p } }
	if err := sameDevice("tty", "/dev/ttyUSB0", "", at("anything")); err != nil {
		t.Errorf("with no place recorded the name should be trusted, got %v", err)
	}
	if err := sameDevice("tty", "/dev/ttyUSB0", "here", at("here")); err != nil {
		t.Errorf("the same place was refused: %v", err)
	}
	if err := sameDevice("tty", "/dev/ttyUSB0", "here", at("there")); err == nil {
		t.Error("another device was accepted")
	}
	if err := sameDevice("tty", "/dev/ttyUSB0", "here", at("")); err == nil {
		t.Error("a device that cannot be placed was accepted in place of one that could")
	}
}
