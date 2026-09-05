package main

import (
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy/ofdm"
)

// Every command must default to the same carrier profile.
//
// They drifted once and the drift was not cosmetic. `run` moved to anyradio on
// measured evidence — dataport decoded 0 frames of 4 over the air on two
// handhelds where anyradio decoded 4 — and `bench` stayed on dataport. The
// capability record gates which modes a station advertises, so it was filed
// against a waveform the station never transmitted; and because dataport is
// the wider of the two, at 50 carriers against 36, it costs MORE to
// demodulate. A slow machine that benched dataport and ran anyradio was
// therefore talked out of modes it could actually carry.
//
// A profile mismatch is also the one error with no diagnostic: a receiver
// matched-filters a sync symbol built from its own carriers, so it cannot
// acquire a foreign profile's burst at all, let alone reach the header that
// would say why.
func TestEveryCommandDefaultsToTheSameProfile(t *testing.T) {
	if defaultOFDMProfile == nil {
		t.Fatal("no default profile")
	}
	want := defaultOFDMProfile.Name()

	// bench measures what run transmits.
	modems, err := benchModems("ofdm", "QPSK-1/2", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(modems) == 0 {
		t.Fatal("benchModems returned nothing to measure")
	}
	found := false
	for _, m := range modems {
		if strings.Contains(strings.ToLower(m.Name()), strings.ToLower(want)) {
			found = true
		}
	}
	if !found {
		var got []string
		for _, m := range modems {
			got = append(got, m.Name())
		}
		t.Errorf("bench measures %v by default, which does not include %q — the profile "+
			"run transmits with. The capability record would describe a waveform this "+
			"station never keys a transmitter with.", got, want)
	}

	// And the value itself is the one the measured argument at -profile picks.
	if want != ofdm.AnyRadio.Name() {
		t.Errorf("the default profile is %q; -profile's comment records the measurement "+
			"that chose anyradio, so moving it needs that comment rewritten too", want)
	}
}
