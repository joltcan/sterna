package audio

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// logAt returns a logger that keeps every level, and the buffer it writes to.
func logAt() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug})), &b
}

// A helper's line is the only account of why it stopped. sox says FAIL when it
// cannot open the device, and that line used to be logged at Debug: a station
// run at the default level saw its capture end and nothing that said why.
//
// The lines are sox's own, copied from SoX 14.4.2 on macOS on 2026-12-27: the
// first is what rec prints for an AUDIODEV that names no device, the second
// what sox prints for the same name given as a file.
func TestAHelpersFailureIsAnErrorNotDebugChatter(t *testing.T) {
	for _, c := range []struct {
		line, level string
	}{
		{"rec FAIL sox: Sorry, there is no default audio device configured", "ERROR"},
		{"sox FAIL formats: can't open output file `AIOC Audi': can not open audio device", "ERROR"},
		// The dropped-sample lines keep their own level and wording.
		{"overrun!!! (at least 12.345 ms long)", "WARN"},
		// Startup chatter stays out of the way, including a line that merely
		// has the letters in it.
		{"Recording raw data 'stdin' : Signed 16 bit Little Endian, Rate 48000 Hz, Mono", "DEBUG"},
		{"Input File     : 'FAILSAFE.wav'", "DEBUG"},
	} {
		log, out := logAt()
		reportAudioToolLine(log, "capture", c.line)
		if got := out.String(); !strings.Contains(got, "level="+c.level) {
			t.Errorf("%q was logged as %q; want level %s", c.line, strings.TrimSpace(got), c.level)
		}
	}
}

// sox on macOS takes a device by its whole name, case and all, and answers a
// name it does not know with "there is no default audio device configured",
// which sends the operator to the wrong setting. Measured against SoX 14.4.2
// on 2026-12-27 with a device called "BlackHole 2ch": that name opened, while
// "BlackHole" and "blackhole 2ch" were each refused, given through AUDIODEV as
// this backend gives them. So the names are checked against the machine's own
// list before sox is asked.
func TestASoxDeviceNameTheMachineDoesNotHaveIsSaid(t *testing.T) {
	// One direction's devices, and every device on the machine. The AIOC is
	// in the first once and in the second twice: its capture and its playback
	// are two devices with one name.
	capture := []string{"AIOC Audio", "Arctis Nova Pro Wireless", "BlackHole 2ch"}
	all := []string{"AIOC Audio", "AIOC Audio", "Arctis Nova Pro Wireless", "BlackHole 2ch", "Mac mini Speakers"}
	for _, c := range []struct {
		want string
		says string // "" means nothing is logged
	}{
		{"BlackHole 2ch", ""},
		{"", ""}, // no name given: sox uses the default device
		{"BlackHole", "no capture device has exactly that name"},
		{"blackhole 2ch", "no capture device has exactly that name"},
		// A playback-only device is not a capture device, whatever its name.
		{"Mac mini Speakers", "no capture device has exactly that name"},
		// The case that cost a bring-up session: sox takes the first device
		// called that, which for an AIOC is the one that cannot capture.
		{"AIOC Audio", "2 devices share that name"},
	} {
		log, out := logAt()
		warnSoxDeviceName(log, "capture", "-in", c.want, capture, all)
		got := out.String()
		switch {
		case c.says == "" && got != "":
			t.Errorf("%q logged %q; want nothing", c.want, strings.TrimSpace(got))
		case c.says != "" && (!strings.Contains(got, c.says) || !strings.Contains(got, "level=WARN")):
			t.Errorf("%q logged %q; want a warning saying %q", c.want, strings.TrimSpace(got), c.says)
		}
	}
	// The names the machine does have are in the warning, so the fix can be
	// copied from it, in the order a person looks a name up in.
	log, out := logAt()
	warnSoxDeviceName(log, "capture", "-in", "AIOC", []string{"mac mini Speakers", "AIOC Audio"}, nil)
	if got := out.String(); !strings.Contains(got, "AIOC Audio, mac mini Speakers") {
		t.Errorf("the warning %q does not list the devices in alphabetical order", strings.TrimSpace(got))
	}
}
