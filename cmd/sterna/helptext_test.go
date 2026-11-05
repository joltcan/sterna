package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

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
