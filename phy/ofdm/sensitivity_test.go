package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Sensitivity is ordered by carrier count, and the default profile pays for
// being narrow.
//
// Acquisition correlates a sync symbol built from the profile's own carriers,
// so the energy it has to work with scales with how many there are. A narrow
// profile is inherently harder to acquire — 10*log10(50/36) is 1.4 dB of the
// 2 dB measured between anyradio and dataport.
//
// Measured, QPSK-1/2, 60-byte payload, 25 seeds, at the SNR each profile last
// delivers every frame:
//
//	anyradio       36 carriers   fails below ~8.5 dB
//	dataport       50 carriers   fails below ~6.5 dB
//	dataport-wide  99 carriers   fails below ~5.5 dB
//
// This exists because the operator-facing advice was wrong by omission for a
// long time: -profile said dataport was "about 39% faster", so a station with
// a data port thought it was choosing speed when it was also choosing how far
// the link reaches.
//
// The assertion is the ORDERING, not the absolute cliffs. A change that makes
// a narrow profile easier to acquire is welcome and must not fail this test;
// one that quietly costs sensitivity anywhere must.
func TestSensitivityImprovesWithCarrierCount(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates three profiles across seeds")
	}
	// One SNR that discriminates all three: measured, anyradio is already
	// failing here while both data-port profiles still deliver everything.
	const snr = 7.0
	const runs = 20

	type result struct {
		name    string
		nCar    int
		decoded int
	}
	var got []result
	for _, pn := range []string{"anyradio", "dataport", "dataport-wide"} {
		prof, ok := ProfileByName(pn)
		if !ok {
			t.Fatalf("no profile %q", pn)
		}
		w, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		sent := payload(60, 3)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Fatal(err)
		}
		r := result{name: pn, nCar: prof.nCar}
		for seed := int64(0); seed < runs; seed++ {
			var stream []int16
			stream = append(stream, make([]int16, sampleRate/2)...)
			stream = append(stream, burst...)
			stream = append(stream, make([]int16, sampleRate/2)...)
			ch := channel.New(channel.Config{SNRdB: snr, Seed: seed}, sampleRate)
			for _, f := range feed(w.NewRx(), ch.Apply(stream), 4800) {
				if bytes.Equal(f, sent) {
					r.decoded++
					break
				}
			}
		}
		got = append(got, r)
		t.Logf("%-14s %3d carriers: %2d/%d at %.0f dB", pn, prof.nCar, r.decoded, runs, snr)
	}

	for i := 1; i < len(got); i++ {
		prev, cur := got[i-1], got[i]
		if cur.decoded < prev.decoded {
			t.Errorf("%s (%d carriers) delivered %d of %d where %s (%d carriers) delivered %d — "+
				"more carriers must not acquire worse, since acquisition correlates across "+
				"them and its energy scales with how many there are",
				cur.name, cur.nCar, cur.decoded, runs, prev.name, prev.nCar, prev.decoded)
		}
	}
	// And the spread must be real, or this test would pass on three identical
	// profiles and prove nothing.
	if got[len(got)-1].decoded-got[0].decoded < runs/2 {
		t.Errorf("the widest profile beat the narrowest by only %d of %d frames at %.0f dB; "+
			"this SNR no longer discriminates and the test is measuring nothing",
			got[len(got)-1].decoded-got[0].decoded, runs, snr)
	}
}
