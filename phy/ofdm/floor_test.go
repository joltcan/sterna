package ofdm

import (
	"testing"
)

// On a perfect wire the only impairment left is the transmitter's own, and
// this test pins where it shows up and where it does not.
//
// No noise, no frequency offset, no clock error: the path adds nothing, and
// Rx.SNR() — which measures the path, from the difference of two identical
// reference symbols — correctly reports nothing wrong, pinning at its 60 dB
// clamp for every mode. The clip-and-refilter in Modulate is still there
// though, spending in-band EVM to buy peak reduction, and MER sees it because
// MER is measured on the cells themselves.
//
// The floors group by clip threshold, not by constellation: 2.6 for the three
// modes at 26 dB, 3.0 for the two at 33-34, 3.2 for the three at 36-38. That
// correspondence is the useful part. **A mode's MER cannot exceed its clip
// floor however good the channel is, so an MER reading near the floor is
// saturated and says nothing, while one well below it is dominated by the
// channel and can be believed.** Two link characterisations were published
// before anyone measured this; the numbers here are what separate them.
//
// This test used to pin the same floors on Rx.SNR(), which is where the old
// estimator's mode dependence came from — it measured the transmitter and
// called it the channel. The floors have not moved; only the instrument
// reporting them has.
func TestPerfectWireFloorIsTheTransmittersOwnClipping(t *testing.T) {
	// Measured 2026-08-07. Generous tolerance: the point is to catch a floor
	// moving by several dB, not to freeze a decimal.
	want := map[string]float64{
		"BPSK-1/2":   26.0,
		"QPSK-1/2":   26.0,
		"QPSK-3/4":   26.4,
		"QAM16-1/2":  33.2,
		"QAM16-3/4":  34.4,
		"QAM64-1/2":  36.1,
		"QAM64-3/4":  38.1,
		"QAM256-3/4": 36.3,
	}
	for _, md := range Modes {
		w, err := NewWaveform(md.Name)
		if err != nil {
			t.Fatal(err)
		}
		var mer, snr float64
		n := 0
		for i := 0; i < 5; i++ {
			p := payload(w.MaxPayload()-13, int64(i))
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			s := make([]int16, 0, len(pcm)+sampleRate)
			s = append(s, make([]int16, sampleRate/2)...)
			s = append(s, pcm...)
			s = append(s, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			if got := rx.Process(s); len(got) > 0 {
				var acc float64
				cells := 0
				for _, v := range rx.MER() {
					acc += v
					cells++
				}
				mer += acc / float64(cells)
				snr += rx.SNR()
				n++
			}
		}
		if n == 0 {
			t.Errorf("%s did not decode on a perfect wire", md.Name)
			continue
		}
		mer /= float64(n)
		snr /= float64(n)
		t.Logf("%-12s MER floor %.1f dB, SNR %.1f dB", md.Name, mer, snr)
		if d := mer - want[md.Name]; d > 3 || d < -3 {
			t.Errorf("%s clip floor moved: MER %.1f dB, was %.1f — if this is an "+
				"improvement, update the table and re-read anything derived from it",
				md.Name, mer, want[md.Name])
		}
		// SNR is logged here and deliberately not asserted. On a noiseless
		// wire the two reference symbols are bit-identical samples, so their
		// difference is exactly zero and the reading pins at the ceiling
		// nvFloor sets for every mode alike — which would test that constant
		// and nothing else. The property that matters, that SNR measures the
		// path while MER measures what reached the cells, needs a channel
		// that actually adds noise, and is asserted in
		// TestSNRAndMERMeasureDifferentThings.
	}
}
