//go:build linux

package ptt

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hidrawTree builds the part of /sys/class/hidraw that cm108:auto reads: one
// directory per node, each with the uevent of the HID device behind it. An
// empty id is a node whose uevent cannot be read.
func hidrawTree(t *testing.T, nodes map[string]string) string {
	t.Helper()
	class := t.TempDir()
	for node, id := range nodes {
		dir := filepath.Join(class, node, "device")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if id == "" {
			continue
		}
		uevent := "DRIVER=hid-generic\nHID_ID=" + id + "\nHID_NAME=a device\nHID_PHYS=usb-0000:00:14.0-1/input3\n"
		if err := os.WriteFile(filepath.Join(dir, "uevent"), []byte(uevent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return class
}

// cm108:auto chooses the device a station keys, and its one rule that
// matters on a bench with two radios is that it does not choose between
// candidates: it refuses and names them, "to avoid keying the wrong radio".
// The search was never run by a test (audit 2026-12-27, radio-audio-09).
//
// The ids are as the kernel writes them: bus, vendor and product in hex,
// zero-padded to eight digits, in capitals.
func TestCM108AutoPicksTheOnlyCandidateAndRefusesToChoose(t *testing.T) {
	const (
		keyboard = "0003:0000046D:0000C31C"
		fob      = "0003:00000D8C:0000013C" // C-Media
		clone    = "0003:00000C76:00001605" // SSS/JMTek
		aioc     = "0003:00001209:00007388" // pid.codes, the AIOC
		// Another project's device from the pid.codes pool, which shares
		// the AIOC's vendor id and nothing else with it.
		pidCodes = "0003:00001209:00002301"
	)
	for _, tc := range []struct {
		name  string
		nodes map[string]string
		want  string
		// refusal is what the error must say when nothing is chosen.
		refusal []string
	}{
		{name: "one fob among other HID devices",
			nodes: map[string]string{"hidraw0": keyboard, "hidraw1": fob, "hidraw2": ""}, want: "/dev/hidraw1"},
		{name: "an AIOC", nodes: map[string]string{"hidraw4": aioc}, want: "/dev/hidraw4"},
		{name: "a clone's vendor id", nodes: map[string]string{"hidraw0": keyboard, "hidraw7": clone}, want: "/dev/hidraw7"},
		{name: "an AIOC beside another pid.codes device",
			nodes: map[string]string{"hidraw0": pidCodes, "hidraw4": aioc}, want: "/dev/hidraw4"},
		{name: "only another pid.codes device", nodes: map[string]string{"hidraw0": pidCodes},
			refusal: []string{"no CMedia-compatible HID device"}},
		{name: "no candidate", nodes: map[string]string{"hidraw0": keyboard},
			refusal: []string{"no CMedia-compatible HID device", "cm108:/dev/hidraw"}},
		{name: "no HID devices at all", nodes: nil, refusal: []string{"no CMedia-compatible HID device"}},
		{name: "two candidates", nodes: map[string]string{"hidraw0": keyboard, "hidraw1": fob, "hidraw3": aioc},
			refusal: []string{"multiple candidate", "/dev/hidraw1", "/dev/hidraw3", "wrong radio"}},
		// A vendor id that only ends in a known one is another vendor.
		{name: "an id that only resembles one", nodes: map[string]string{"hidraw1": "0003:00010D8C:0000013C"},
			refusal: []string{"no CMedia-compatible HID device"}},
	} {
		got, err := findCM108(hidrawTree(t, tc.nodes))
		if tc.want != "" {
			if err != nil || got != tc.want {
				t.Errorf("%s: chose %q, %v; want %s", tc.name, got, err, tc.want)
			}
			continue
		}
		if err == nil || got != "" {
			t.Errorf("%s: chose %q, %v; want a refusal", tc.name, got, err)
			continue
		}
		for _, say := range tc.refusal {
			if !strings.Contains(err.Error(), say) {
				t.Errorf("%s: the refusal does not say %q: %v", tc.name, say, err)
			}
		}
		if strings.Contains(err.Error(), "/dev/hidraw0") {
			t.Errorf("%s: the refusal names the keyboard as a candidate: %v", tc.name, err)
		}
	}
}

// Close writes the report that unkeys before it lets go of the node. A CM108
// GPIO stays where it was last written, so a keyer closed while keyed and
// not unkeyed leaves the transmitter up with the process gone (the comment
// in cmd/sterna's ptt-test says as much). The guard, which every command keys
// through, unkeys before it closes the keyer; this write is what is left if a
// keyer is ever closed without one. It could be removed with every test
// passing.
func TestClosingAKeyedCM108WritesTheReportThatUnkeys(t *testing.T) {
	k, node := openFakeCM108(t)
	if err := k.Key(); err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	want := bytes.Join([][]byte{cm108Unkeyed, cm108Keyed, cm108Unkeyed}, nil)
	if got := reports(t, node); !bytes.Equal(got, want) {
		t.Fatalf("open, key and close sent % x; want unkeyed, keyed, unkeyed: % x", got, want)
	}
}
