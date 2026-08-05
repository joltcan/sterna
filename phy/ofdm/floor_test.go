package ofdm

import (
	"testing"
)

// The reported SNR has a mode-dependent floor, and knowing it is what makes
// the number usable at all.
//
// On a perfect wire — no noise, no frequency offset, no clock error — the true
// signal-to-noise ratio is limited only by 16-bit quantisation, around 90 dB.
// The receiver reports 26.5 dB for BPSK-1/2 and 39.1 dB for QAM64-3/4. That is
// the measurement's own floor, not the channel's.
//
// The consequence is the useful part: **a reading near a mode's floor is
// saturated and says nothing about the channel; a reading well below it is
// dominated by the channel and can be believed.** Two link characterisations
// were published before anyone measured this, and knowing the floors separates
// them — a BPSK capture reading 24.7 dB against a 26.5 dB floor was saturated
// and meant nothing, while a QAM16-3/4 capture reading 12.7 dB against a
// 34.3 dB floor was 22 dB clear of its floor and meant what it said.
//
// This test pins the floors so that a change to the equaliser, the pilot fit or
// the channel estimate cannot move them silently.
func TestReportedSNRHasAModeDependentFloor(t *testing.T) {
	// Measured 2026-08-05. Generous tolerance: the point is to catch a floor
	// moving by several dB, not to freeze a decimal.
	want := map[string]float64{
		"BPSK-1/2":   26.5,
		"QPSK-1/2":   26.7,
		"QPSK-3/4":   27.2,
		"QAM16-1/2":  34.3,
		"QAM16-3/4":  34.3,
		"QAM64-1/2":  36.3,
		"QAM64-3/4":  39.1,
		"QAM256-3/4": 36.3,
	}
	for _, md := range Modes {
		w, err := NewWaveform(md.Name)
		if err != nil {
			t.Fatal(err)
		}
		var sum float64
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
				sum += rx.SNR()
				n++
			}
		}
		if n == 0 {
			t.Errorf("%s did not decode on a perfect wire", md.Name)
			continue
		}
		got := sum / float64(n)
		t.Logf("%-12s floor %.1f dB", md.Name, got)
		if d := got - want[md.Name]; d > 3 || d < -3 {
			t.Errorf("%s floor moved: %.1f dB, was %.1f — if this is an improvement, "+
				"update the table and re-read anything derived from SNR()",
				md.Name, got, want[md.Name])
		}
	}
}
