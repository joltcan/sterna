package radio

import "testing"

// The check that would have saved an afternoon.
//
// On 2026-09-05 a station reported a healthy -15.4 dBFS peak and decoded
// nothing for six hours. Its capture was 89% below 100 Hz and 0.5% in the
// profile's own band — a failing cable or interface, arriving as a 38 Hz
// wander. Several modem-side explanations were proposed and disproved before
// anyone compared the converter's level against the modem's.
func TestABrokenAudioPathIsCalledOut(t *testing.T) {
	// The measured failure: in-band level 46 dB below the converter's.
	var w inbandWatch
	for i := 0; i < 20; i++ {
		w.observe(0.17, 0.17/200) // -15.4 dBFS raw, ~46 dB down in band
	}
	below, bad, ok := w.verdict(0.002)
	if !ok {
		t.Fatal("a loud broken path produced no verdict at all")
	}
	if !bad {
		t.Errorf("in-band level %.0f dB below the converter's was not called broken; this is "+
			"the exact reading of a station that decoded nothing for six hours", below)
	}
}

// And the check must stay quiet on a healthy path, or it teaches its operator
// to ignore it. A received FM signal is tilted towards the low end by
// de-emphasis, so a working station loses real decibels through the high-pass
// without being faulty.
func TestAHealthyPathIsNotAccused(t *testing.T) {
	for _, downDB := range []float64{0, 3, 10, 15} {
		var w inbandWatch
		ratio := 1.0
		for i := 0; i < int(downDB); i++ {
			ratio *= 0.891 // -1 dB per step
		}
		for i := 0; i < 20; i++ {
			w.observe(0.05, 0.05*ratio)
		}
		if below, bad, ok := w.verdict(0.002); ok && bad {
			t.Errorf("a path %.0f dB down in band was called broken (measured %.0f dB); "+
				"de-emphasis alone costs a working station several dB and a warning that "+
				"fires on one is a warning nobody reads", downDB, below)
		}
	}
}

// An idle station has no ratio worth reporting, and accusing one of a fault
// would be worse than saying nothing.
func TestSilenceIsNotJudged(t *testing.T) {
	var w inbandWatch
	for i := 0; i < 20; i++ {
		w.observe(0.0005, 0.0000001) // far below the quiet floor
	}
	if _, _, ok := w.verdict(0.002); ok {
		t.Error("an idle station was given an in-band verdict; a channel with nothing on it " +
			"has no ratio, and reporting one accuses a station that is merely listening")
	}
	// And nothing at all must not divide by zero or invent a reading.
	var empty inbandWatch
	if _, _, ok := empty.verdict(0.002); ok {
		t.Error("an empty interval produced a verdict")
	}
}
