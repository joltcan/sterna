package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A volume that reads back as no number is no software control, not
// "volume NaN%", which is what one headset printed.
func TestVolumeNoteNeverPrintsNaN(t *testing.T) {
	for _, c := range []struct {
		v    float64
		want string
	}{
		{0.5, "volume 50%"},
		{-1, "no software volume control"},
		{math.NaN(), "no software volume control"},
	} {
		if got := volumeNote(c.v); !strings.Contains(got, c.want) {
			t.Errorf("volumeNote(%v) = %q, want %q", c.v, got, c.want)
		}
	}
}

// radioHelp returns the usage text of one radio flag as an operator reads it.
func radioHelp(t *testing.T, name string) string {
	t.Helper()
	var rf radioFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rf.register(fs)
	f := fs.Lookup(name)
	if f == nil {
		t.Fatalf("no -%s flag", name)
	}
	return f.Usage
}

// The span each profile's help quotes is the span its carriers occupy. The
// help said dataport-wide reached 5.3 kHz when its top carrier is at 4969 Hz;
// that figure is what an operator checks against a channel plan, so it is
// computed here from the profile rather than trusted.
func TestProfileHelpQuotesTheCarriersSpan(t *testing.T) {
	help := radioHelp(t, "profile")
	for _, name := range ofdm.ProfileNames() {
		p, _ := ofdm.ProfileByName(name)
		lo, hi, _ := p.Carriers()
		top := p.TopHz()
		bottom := top * float64(lo) / float64(hi)
		want := fmt.Sprintf("%s spans %.1f-%.1f kHz", name, bottom/1000, top/1000)
		if !strings.Contains(help, want) {
			t.Errorf("the -profile help does not say %q:\n%s", want, help)
		}
	}
}

// The -audio help names every backend. coreaudio, the default on a Mac, was
// missing, so the help a Mac user read pointed away from the one backend that
// reaches an AIOC's capture there.
//
// The list mirrors the switch in audio.Open by hand, because the audio
// package exports no list of its backends; it cannot notice a backend added
// there, and has to be updated with that switch.
func TestAudioHelpNamesEveryBackend(t *testing.T) {
	help := radioHelp(t, "audio")
	for _, b := range []string{"alsa", "alsa-exec", "coreaudio", "winmm", "sox", "wav", "null"} {
		if !strings.Contains(help, b) {
			t.Errorf("the -audio help omits %s: %s", b, help)
		}
	}
}

// Each serial PTT example names the interface its line keys. The help used to
// show the AIOC's device with the Digirig's line, which does not key an AIOC.
func TestPTTHelpPairsEachLineWithItsInterface(t *testing.T) {
	help := radioHelp(t, "ptt")
	for _, want := range []string{"ttyACM0:dtr-rts (AIOC)", "ttyUSB0:rts (Digirig)", "none (VOX)"} {
		if !strings.Contains(help, want) {
			t.Errorf("the -ptt help does not show %q: %s", want, help)
		}
	}
	if strings.Contains(help, "ttyACM0:rts") {
		t.Errorf("the -ptt help pairs the AIOC's device with plain RTS again: %s", help)
	}
}

// ptt-test sends no audio, so -ptt none keys nothing at all, and the test
// used to print "Keyed" over a radio nothing had touched. It is refused, in
// any spelling Open takes as none, before any keyer is opened.
func TestPTTTestRefusesALineItCannotKey(t *testing.T) {
	for _, spec := range []string{"none", "NONE", " none ", "none:anything"} {
		err := cmdPTTTest([]string{"-ptt", spec})
		if err == nil || !strings.Contains(err.Error(), "VOX") || !strings.Contains(err.Error(), "dummy load") {
			t.Errorf("ptt-test -ptt %q: got %v, want a refusal that says VOX keys from audio", spec, err)
		}
	}
}

// The -in and -out help says what leaving the flag off means. It differs by
// backend and the difference is the one that matters on the air: alsa and
// coreaudio look for the radio interface, winmm takes Windows' default device,
// which with a radio attached is usually the speakers. The README said so and
// the help, which is what an operator at a prompt reads, said "playback
// device" and nothing else.
//
// This holds the wording, not the backends: each sentence was read against
// the backend it describes (the wav one against openWAV, which refuses a run
// with neither file named), and nothing here opens a device. A change to how
// a backend picks its device leaves this test passing and the help wrong, so
// the sentence in deviceDefault changes with it.
func TestDeviceHelpSaysWhatLeavingItOffMeans(t *testing.T) {
	for _, c := range []struct {
		backend string
		capture bool
		want    string
		radio   bool
	}{
		{"alsa", true, "the card -out names", true},
		{"alsa", false, "the card -in names", true},
		{"alsa", false, "first card that can do 48 kHz 16-bit", true},
		{"alsa-exec", true, "ALSA's default device", false},
		{"alsa-exec", false, "ALSA's default device", false},
		{"coreaudio", true, "this Mac's default input", true},
		{"coreaudio", false, "this Mac's default output", true},
		{"null", true, "hears nothing", false},
		{"null", false, "discards", false},
		{"sox", true, "this machine's default input", false},
		{"sox", false, "this machine's default output", false},
		{"wav", true, "nothing to read", false},
		{"wav", false, "discards", false},
		{"wav", false, "with -in off too, refuses to start", false},
		{"winmm", true, "Windows' default recording device", false},
		{"winmm", false, "Windows' default playback device", false},
	} {
		got := deviceDefault(c.backend, c.capture)
		if !strings.HasPrefix(got, c.backend+" ") || !strings.Contains(got, c.want) {
			t.Errorf("%s capture=%v: %q does not say %q", c.backend, c.capture, got, c.want)
		}
		// Only the two native backends look for a radio interface. Claiming
		// it of another sends an operator on the air through the speakers.
		if radio := strings.Contains(got, "looks like a radio"); radio != c.radio {
			t.Errorf("%s capture=%v: %q claims a radio-looking device is chosen: %v, want %v",
				c.backend, c.capture, got, radio, c.radio)
		}
	}
	// What the flags print is the sentence for the backend this binary
	// defaults to, named, so it stays true for an operator who reads it
	// beside another -audio.
	for name, capture := range map[string]bool{"in": true, "out": false} {
		help := radioHelp(t, name)
		want := "left off, " + deviceDefault(audio.DefaultBackend(), capture)
		if !strings.Contains(help, want) {
			t.Errorf("the -%s help does not say %q:\n%s", name, want, help)
		}
		if !strings.Contains(help, "sterna devices") {
			t.Errorf("the -%s help does not say where the names come from:\n%s", name, help)
		}
	}
}
