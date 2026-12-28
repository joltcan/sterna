package bench

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The waveform column holds every waveform name there is, so that a row's
// figures stand under their headings. The width is a number written beside
// a name that was the longest when it was written: 27, for a profile since
// renamed "dataport-wide", whose rows had been up to nine characters out of
// line since the rename (test audit 2026-12-28). So the names are asked for
// here, from every profile and mode, and not written down again.
func TestTheWaveformColumnHoldsEveryWaveformName(t *testing.T) {
	names := []string{fsk.New().Name()}
	for _, p := range ofdm.Profiles() {
		for _, m := range ofdm.Modes {
			w, err := ofdm.NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, w.Name())
		}
	}
	// Where the second column starts, read off the header.
	width := strings.Index(Header, " payload")
	if width < len("waveform") {
		t.Fatalf("no payload column in the header %q", Header)
	}
	for _, name := range names {
		row := Describe(Result{Waveform: name, PayloadBytes: 1024, Airtime: time.Second,
			Decoded: true, RealTimeFactor: 9})
		if len(name) > width || !strings.HasPrefix(row, name) || strings.TrimSpace(row[len(name):width+1]) != "" {
			t.Errorf("%q is %d characters and the waveform column is %d: its row is out of line with the header\n%s\n%s",
				name, len(name), width, Header, row)
		}
	}
}
