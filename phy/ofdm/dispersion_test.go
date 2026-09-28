package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The on-air GROUPDELAY fault, reproduced — and survived.
//
// Measured on two radios, anyradio profile, at 24-27 dB SNR: the two lowest
// carriers arrived at +2.5 and +2.4 dB relative to mid-band, LOUDER than the
// middle of the band, and carried nothing at -9.1 and -6.4 dB MER. The
// receiver called it GROUP DELAY. The link delivered 48-61% of frames.
//
// channel.DispersionSamples reproduces the per-carrier damage closely: at 30
// samples aimed at 1031 Hz the same two carriers come out at -9.1 and -7.3 dB
// MER relative to mid-band with their level flat. That is the fault, and
// nothing in the package could express it before, because every filter here is
// minimum-phase and delivers roll-off with its delay.
//
// AND THE FRAMES STILL DECODE. That is the finding this test exists to hold.
// The damage is reproduced to within a decibel and the demodulator loses
// nothing, so whatever costs half the frames on the air is NOT the damaged
// pilot. A per-carrier confidence weighting was designed to fix it and was not
// built, because this said it would have been fixing nothing.
//
// If this test ever starts failing, that conclusion has changed and the fix is
// back on the table.//
// CAVEAT ON THE ON-AIR FIGURES ABOVE. They were measured before 2026-09-06,
// between two stations whose link was later found to be badly asymmetric: one
// interface had failed on its receive side, carrying 3 frames for every 12 the
// other direction carried. Treat the on-air numbers as suspect and the offline
// ones as sound. What is asserted below is measured in the simulator and owes
// the radios nothing.
func TestTheOnAirDispersionIsReproducedAndSurvived(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates two modes at four severities")
	}
	prof, ok := ProfileByName("anyradio")
	if !ok {
		t.Fatal("no anyradio profile")
	}

	// First: the damage is real and lands where the radio put it.
	t.Run("the per-carrier damage matches the radios", func(t *testing.T) {
		w, err := NewWaveformProfile("QAM16-3/4", prof)
		if err != nil {
			t.Fatal(err)
		}
		sent := payload(60, 3)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Fatal(err)
		}
		var stream []int16
		stream = append(stream, make([]int16, sampleRate/2)...)
		stream = append(stream, burst...)
		stream = append(stream, make([]int16, sampleRate/2)...)
		rx := w.NewRx()
		feed(rx, channel.New(channel.Config{SNRdB: 26, Seed: 1,
			DispersionSamples: 30, DispersionHz: 1031}, sampleRate).Apply(stream), 4800)
		snd, got := rx.Sounding()
		if !got {
			t.Fatal("no sounding")
		}
		mer, lvl := 0.0, 0.0
		for i := range snd.MERdB {
			mer += snd.MERdB[i]
			lvl += snd.LevelDB[i]
		}
		mer /= float64(len(snd.MERdB))
		lvl /= float64(len(snd.LevelDB))

		// The bottom carrier must be badly damaged...
		if d := snd.MERdB[0] - mer; d > -6 {
			t.Errorf("the lowest carrier is only %.1f dB below mid-band MER; the radios "+
				"measured -9.1 and the impairment is supposed to reproduce that", d)
		}
		// ...and NOT attenuated, which is the whole distinction between this
		// and a roll-off. Quiet-and-broken is a different verdict with a
		// different remedy.
		if d := snd.LevelDB[0] - lvl; d < -2 {
			t.Errorf("the lowest carrier is %.1f dB down in LEVEL; this is supposed to be "+
				"group delay, and a receiver screened against roll-off instead is being "+
				"tested on a fault it will not meet", d)
		}
		// And the middle of the band must be untouched, or the impairment is
		// just making everything worse.
		if d := snd.MERdB[len(snd.MERdB)/2] - mer; d < -3 {
			t.Errorf("mid-band MER is %.1f dB below its own average; the dispersion is "+
				"supposed to be confined to the bottom of the band", d)
		}
		t.Logf("bottom carrier: level %+.1f dB, MER %+.1f dB relative to mid-band "+
			"(radios measured +2.5 and -9.1)", snd.LevelDB[0]-lvl, snd.MERdB[0]-mer)
	})

	// Second, and the point: it does not cost frames.
	for _, mode := range []string{"BPSK-1/2", "QAM16-3/4"} {
		w, err := NewWaveformProfile(mode, prof)
		if err != nil {
			t.Fatal(err)
		}
		sent := payload(60, 3)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []float64{0, 20, 30, 60} {
			ok := 0
			runs := sweep(10)
			for seed := int64(0); seed < int64(runs); seed++ {
				var stream []int16
				stream = append(stream, make([]int16, sampleRate/2)...)
				stream = append(stream, burst...)
				stream = append(stream, make([]int16, sampleRate/2)...)
				// Alongside the impairments a real pair also carries: two
				// sound cards drift, and a real audio chain has a distortion
				// floor. Neither alone nor together with dispersion did these
				// cost a frame.
				cfg := channel.Config{SNRdB: 26, Seed: seed, ClockPPM: 150, EVMFloorDB: 28,
					DispersionSamples: d, DispersionHz: 1031}
				for _, f := range feed(w.NewRx(), channel.New(cfg, sampleRate).Apply(stream), 4800) {
					if bytes.Equal(f, sent) {
						ok++
						break
					}
				}
			}
			if ok != runs {
				t.Errorf("%s at %.0f samples of dispersion: %d of %d frames. The receiver used "+
					"to survive this untouched, so either it has lost tolerance or the "+
					"impairment has changed — and the on-air conclusion that the damaged "+
					"pilot costs nothing depends on this staying clean.", mode, d, ok, runs)
			}
		}
	}
}
