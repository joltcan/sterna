package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The impairment that explains the one on-air failure this project could not
// account for.
//
// The bench shows frames lost at 25 dB SNR, all-or-nothing, at roughly the
// same rate in every mode. That is not a signal-to-noise phenomenon: the
// simulator calls QAM16-3/4 perfect at 9 dB, sixteen decibels lower, and no
// noise-driven loss is indifferent to constellation density. Stepping down the
// rate ladder is the receiver's only answer to a bad channel and it does
// nothing here, which is exactly what an operator sees.
//
// A seamless sample excision has that signature and nothing else modelled does.
// It is a step in timing, and every timing impairment in `channel` is smooth by
// construction, so no combination of them could ever have reproduced it.
//
// Measured: a 238 s bench capture carries 24 data-frame transmissions of which
// 5 contain an excision of 240 to 340 samples.//
// CAVEAT ON THE ON-AIR FIGURES ABOVE. They were measured before 2026-09-06,
// between two stations whose link was later found to be badly asymmetric: one
// interface had failed on its receive side, carrying 3 frames for every 12 the
// other direction carried. Treat the on-air numbers as suspect and the offline
// ones as sound. What is asserted below is measured in the simulator and owes
// the radios nothing.

// The damage does not depend on the mode. This is the whole diagnostic value
// of the finding: it says the residual loss cannot be fixed by rate control,
// and tells anyone re-measuring what to expect.
func TestASampleExcisionCostsEveryModeEqually(t *testing.T) {
	// The bar is a count over the whole sample, so -race skips this rather
	// than thinning it; see sweep.
	if testing.Short() || raceEnabled {
		t.Skip("modulates and demodulates five modes at six positions each")
	}
	// Chosen to span the ladder: the most robust mode carries 1 bit per
	// carrier and the densest here carries 4 at three-quarter rate. If noise
	// were doing this, they could not possibly score the same.
	modes := []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4"}
	// The positions are fractions of the burst. The last is deliberately near
	// the end, where only the final block is corrupted and the frame often
	// survives — so a mode that scored 0 everywhere would be suspicious.
	fracs := []float64{0.05, 0.15, 0.3, 0.5, 0.7, 0.9}

	scores := make(map[string]int, len(modes))
	for _, mode := range modes {
		w, err := NewWaveform(mode)
		if err != nil {
			t.Fatal(err)
		}
		sent := payload(w.MaxPayload(), 7)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Fatal(err)
		}

		// Control: without the excision this mode decodes at 25 dB. Without
		// this the test could pass by being uniformly broken.
		if !decodesWithExcision(t, w, burst, sent, 0, 0) {
			t.Fatalf("%s did not decode at 25 dB SNR with no excision; "+
				"the comparison below would be measuring something else", mode)
		}

		for _, f := range fracs {
			// 300 samples, mid-range of the 240-340 measured. Kept clear of
			// the very end so the cut lands inside the burst.
			cut := int(float64(len(burst)-400) * f)
			if decodesWithExcision(t, w, burst, sent, cut, 300) {
				scores[mode]++
			}
		}
	}

	for _, mode := range modes {
		t.Logf("%-10s survived %d of %d excision positions", mode, scores[mode], len(fracs))
	}
	// Every mode must land within one position of every other. A real
	// signal-to-noise effect would spread these apart by several; if this ever
	// starts failing because the robust modes pull ahead, the receiver has
	// gained some tolerance to a timing step and that is worth knowing.
	lo, hi := len(fracs), 0
	for _, mode := range modes {
		if scores[mode] < lo {
			lo = scores[mode]
		}
		if scores[mode] > hi {
			hi = scores[mode]
		}
	}
	if hi-lo > 1 {
		t.Errorf("survival spans %d..%d across the mode ladder; a sample excision is supposed to "+
			"cost every mode the same, so either that is no longer true or the modes are not "+
			"being compared on equal terms", lo, hi)
	}
	if hi > len(fracs)-2 {
		t.Errorf("every mode survived %d of %d excision positions; the impairment is not biting, "+
			"and a test that cannot fail is not evidence", hi, len(fracs))
	}
}

// The channel's own knob reproduces it end to end, which is what makes the
// finding usable: `sterna eval` can measure the loss rather than a person
// splicing samples by hand.
func TestTheChannelExcisionKnobLosesFrames(t *testing.T) {
	// The bar is a count over the whole sample, so -race skips this rather
	// than thinning it; see sweep.
	if testing.Short() || raceEnabled {
		t.Skip("modulates and demodulates thirty bursts")
	}
	w, err := NewWaveform("QAM16-3/4")
	if err != nil {
		t.Fatal(err)
	}
	sent := payload(w.MaxPayload(), 11)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}

	// A rate chosen to hit most bursts, so thirty runs is enough to
	// distinguish "loses frames" from "loses nothing" without needing
	// hundreds. The on-air rate is far lower; see channel.ExcisionsPerMinute.
	cfg := channel.Config{SNRdB: 25, ExcisionsPerMinute: 120, ExcisionSamples: 300}
	clean, damaged := 0, 0
	for seed := int64(0); seed < 30; seed++ {
		var stream []int16
		stream = append(stream, make([]int16, sampleRate/2)...)
		stream = append(stream, burst...)
		stream = append(stream, make([]int16, sampleRate/2)...)

		cfg.Seed = seed
		got := feed(w.NewRx(), channel.New(cfg, sampleRate).Apply(stream), 4800)
		ok := false
		for _, f := range got {
			if bytes.Equal(f, sent) {
				ok = true
			}
		}
		if ok {
			clean++
		} else {
			damaged++
		}
	}
	t.Logf("at 25 dB SNR with excisions: %d of 30 frames delivered", clean)
	if damaged == 0 {
		t.Error("thirty bursts through a channel excising samples lost none of them; " +
			"the knob is configured but not reaching the signal")
	}
	// And the same channel with the knob off must deliver every one, or the
	// loss above is being caused by the noise rather than the excisions.
	cfg.ExcisionsPerMinute, cfg.ExcisionSamples = 0, 0
	for seed := int64(0); seed < 30; seed++ {
		var stream []int16
		stream = append(stream, make([]int16, sampleRate/2)...)
		stream = append(stream, burst...)
		stream = append(stream, make([]int16, sampleRate/2)...)
		cfg.Seed = seed
		ok := false
		for _, f := range feed(w.NewRx(), channel.New(cfg, sampleRate).Apply(stream), 4800) {
			if bytes.Equal(f, sent) {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("seed %d: the frame failed at 25 dB with excisions OFF; "+
				"the loss above cannot be attributed to them", seed)
		}
	}
}

// decodesWithExcision splices n samples out of burst at cut (n == 0 leaves it
// whole), puts it through a 25 dB channel, and reports whether the payload
// came back.
func decodesWithExcision(t *testing.T, w *Waveform, burst []int16, sent []byte, cut, n int) bool {
	t.Helper()
	var b []int16
	b = append(b, burst[:cut]...)
	b = append(b, burst[cut+n:]...)

	var stream []int16
	stream = append(stream, make([]int16, sampleRate/2)...)
	stream = append(stream, b...)
	stream = append(stream, make([]int16, sampleRate/2)...)

	ch := channel.New(channel.Config{SNRdB: 25, Seed: 1}, sampleRate)
	for _, f := range feed(w.NewRx(), ch.Apply(stream), 4800) {
		if bytes.Equal(f, sent) {
			return true
		}
	}
	return false
}
