//go:build darwin && cgo

package audio

import (
	"strings"
	"testing"
)

// The device list an AIOC actually produces, taken from the HAL on 2026-08-08.
// Two devices, one name, opposite directions — the arrangement that makes an
// AIOC unusable through any backend that matches on name alone.
func aiocDevices() []caDevice {
	return []caDevice{
		{Name: "Mac mini Speakers", UID: "BuiltInSpeakerDevice", Out: 2, Rate: 48000},
		{Name: "AIOC Audio", UID: "AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:1", Out: 1, Rate: 48000},
		{Name: "AIOC Audio", UID: "AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:2", In: 1, Rate: 48000},
		{Name: "Arctis Nova Pro Wireless", UID: "arctis", In: 1, Out: 2, Rate: 48000},
	}
}

// The regression this backend exists for. sox resolves "AIOC Audio" to the
// output engine in both directions, so capture is unreachable and the modem
// stalls on a channel it can never hear as clear.
func TestDuplicateNameResolvesByDirection(t *testing.T) {
	devs := aiocDevices()

	in, _, err := caPick(devs, "", "AIOC Audio", true)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if in.In == 0 {
		t.Errorf("capture resolved to a device with no input channels: %+v", in)
	}
	if !strings.HasSuffix(in.UID, ":2") {
		t.Errorf("capture resolved to %q, want the input engine (:2)", in.UID)
	}

	out, _, err := caPick(devs, "", "AIOC Audio", false)
	if err != nil {
		t.Fatalf("playback: %v", err)
	}
	if out.Out == 0 {
		t.Errorf("playback resolved to a device with no output channels: %+v", out)
	}
	if !strings.HasSuffix(out.UID, ":1") {
		t.Errorf("playback resolved to %q, want the output engine (:1)", out.UID)
	}
}

// A name that is ambiguous *within* one direction cannot be guessed at, and
// the error has to hand over the one spelling that is unique.
func TestAmbiguousNameReportsUIDs(t *testing.T) {
	devs := []caDevice{
		{Name: "USB PnP Sound Device", UID: "pnp-one", In: 1},
		{Name: "USB PnP Sound Device", UID: "pnp-two", In: 1},
	}
	_, _, err := caPick(devs, "", "USB PnP Sound Device", true)
	if err == nil {
		t.Fatal("want an error naming both devices")
	}
	for _, want := range []string{"pnp-one", "pnp-two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not offer UID %q: %v", want, err)
		}
	}
}

func TestUIDSelectsExactly(t *testing.T) {
	devs := aiocDevices()
	got, _, err := caPick(devs, "", "AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:2", true)
	if err != nil {
		t.Fatalf("by UID: %v", err)
	}
	if got.In == 0 {
		t.Errorf("UID lookup returned the wrong engine: %+v", got)
	}
}

// -in AIOC was the original mistake: a name that matches nothing at all. The
// error is only useful if it says what the device is actually called.
func TestUnknownNameListsWhatExists(t *testing.T) {
	_, _, err := caPick(aiocDevices(), "", "AIOC", true)
	if err == nil {
		t.Fatal("want an error for a name that matches nothing")
	}
	if !strings.Contains(err.Error(), "AIOC Audio") {
		t.Errorf("error does not name the real device: %v", err)
	}
}

func TestWrongDirectionSaysSo(t *testing.T) {
	_, _, err := caPick(aiocDevices(), "", "Mac mini Speakers", true)
	if err == nil {
		t.Fatal("want an error for a playback device asked to capture")
	}
	if !strings.Contains(err.Error(), "playback-only") {
		t.Errorf("error does not explain the direction: %v", err)
	}
}

// With no -in and no -out, the radio interface wins over the system default in
// both directions. The default here is a headset, which is what this machine
// was actually set to and what a station would otherwise have transmitted into.
func TestNoFlagsPrefersTheRadioInterface(t *testing.T) {
	for _, tc := range []struct {
		dir       string
		wantInput bool
		wantUID   string
	}{
		{"capture", true, "AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:2"},
		{"playback", false, "AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:1"},
	} {
		got, note, err := caPick(aiocDevices(), "arctis", "", tc.wantInput)
		if err != nil {
			t.Fatalf("%s: %v", tc.dir, err)
		}
		if got.UID != tc.wantUID {
			t.Errorf("%s: chose %q (%s), want the AIOC", tc.dir, got.Name, got.UID)
		}
		if note == "" {
			t.Errorf("%s: an automatic choice was made with nothing to log", tc.dir)
		}
	}
}

// Two candidates is the case where a guess would eventually key a transmitter
// into the wrong cable, so it is an error and not a coin toss.
func TestTwoRadioInterfacesRefuseToGuess(t *testing.T) {
	devs := []caDevice{
		{Name: "AIOC Audio", UID: "aioc-in", In: 1},
		{Name: "USB PnP Sound Device", UID: "pnp-in", In: 1},
		{Name: "Arctis Nova Pro Wireless", UID: "arctis", In: 1},
	}
	_, _, err := caPick(devs, "arctis", "", true)
	if err == nil {
		t.Fatal("want an error rather than a choice between two radio interfaces")
	}
	for _, want := range []string{"AIOC Audio", "USB PnP Sound Device"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name candidate %q: %v", want, err)
		}
	}
}

// Nothing recognisable attached is not an error: the machine's own default is
// still a reasonable answer, as long as the log says that is what happened.
func TestNoRadioInterfaceFallsBackToDefault(t *testing.T) {
	devs := []caDevice{
		{Name: "Arctis Nova Pro Wireless", UID: "arctis", In: 1},
		{Name: "Logitech StreamCam", UID: "cam", In: 2},
	}
	got, note, err := caPick(devs, "arctis", "", true)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if got.UID != "arctis" {
		t.Errorf("took %q, want the configured default", got.UID)
	}
	if note == "" {
		t.Error("fell back to the default with nothing to log")
	}

	// A default that is not among the usable devices is not a usable default.
	// Falling back to "some device" here would pick one silently and leave the
	// operator listening to the wrong cable.
	if _, _, err := caPick(devs, "nonexistent", "", true); err == nil {
		t.Error("want an error when the default device is not among the usable ones")
	}
}

func TestRadioInterfaceHints(t *testing.T) {
	for _, name := range []string{"AIOC Audio", "Digirig Mobile", "USB PnP Sound Device", "USB Audio CODEC"} {
		if !looksLikeRadioInterface(name) {
			t.Errorf("%q should read as a radio interface", name)
		}
	}
	for _, name := range []string{"Mac mini Speakers", "Arctis Nova Pro Wireless", "Logitech StreamCam", "BlackHole 2ch"} {
		if looksLikeRadioInterface(name) {
			t.Errorf("%q should not read as a radio interface", name)
		}
	}
}
