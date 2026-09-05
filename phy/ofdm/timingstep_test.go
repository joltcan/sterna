package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The receiver must report a lost run of samples, because nothing else can.
//
// A seamless excision leaves no gap, no click and no level change, and on a
// healthy Linux host not necessarily even a kernel overrun. Symbol timing is
// the only measurement that sees it, and an operator losing a quarter of their
// frames to it currently has no way to find out. See phy.Sounding.//
// CAVEAT ON THE ON-AIR FIGURES ABOVE. They were measured before 2026-09-06,
// between two stations whose link was later found to be badly asymmetric: one
// interface had failed on its receive side, carrying 3 frames for every 12 the
// other direction carried. Treat the on-air numbers as suspect and the offline
// ones as sound. What is asserted below is measured in the simulator and owes
// the radios nothing.
func TestASampleExcisionIsReportedAsATimingStep(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates a long frame twice")
	}
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	// A long frame: enough symbols that the excision lands inside the tracked
	// region and the frame still has a chance of decoding, so the sounding
	// exists to be read.
	w.SetPayloadBlocks(32)
	sent := payload(w.MaxPayload(), 5)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}

	sound := func(b []int16) (float64, bool) {
		var stream []int16
		stream = append(stream, make([]int16, sampleRate/2)...)
		stream = append(stream, b...)
		stream = append(stream, make([]int16, sampleRate/2)...)
		ch := channel.New(channel.Config{SNRdB: 30, Seed: 2}, sampleRate)
		rx := w.NewRx()
		got := feed(rx, ch.Apply(stream), 4800)
		snd, ok := rx.Sounding()
		if !ok {
			return 0, false
		}
		decoded := false
		for _, f := range got {
			if bytes.Equal(f, sent) {
				decoded = true
			}
		}
		return snd.TimingStepMax, decoded
	}

	// A clean capture reports essentially no step. This is the baseline that
	// makes the number below mean something.
	clean, ok := sound(burst)
	if !ok {
		t.Fatal("a clean frame at 30 dB produced no sounding")
	}
	if clean > 5 {
		t.Fatalf("a clean capture reports a %.1f-sample timing step; the measurement is "+
			"too noisy to distinguish an excision from ordinary jitter", clean)
	}

	// Splice known amounts out and check the reported figure against them.
	// The behaviour is two-regime and both regimes matter, so both are pinned:
	// below about 50 samples the frame survives and the figure IS the step,
	// and above it the per-symbol phase measurement wraps, the figure
	// saturates in the tens, and the frame is lost.
	for _, tc := range []struct {
		cut          int
		wantSurvives bool
	}{
		{5, true},
		{20, true},
		{50, true},
		{100, false},
		{300, false},
	} {
		at := len(burst) / 2
		var damaged []int16
		damaged = append(damaged, burst[:at]...)
		damaged = append(damaged, burst[at+tc.cut:]...)

		step, decoded := sound(damaged)
		t.Logf("excised %3d samples: reported %5.1f, decoded %v", tc.cut, step, decoded)

		if decoded != tc.wantSurvives {
			t.Errorf("excising %d samples: decoded=%v, want %v — the boundary between a "+
				"survivable timing step and a fatal one has moved", tc.cut, decoded, tc.wantSurvives)
		}
		if tc.wantSurvives {
			// A ruler here, within a sample or two of the truth.
			if step < float64(tc.cut)-3 || step > float64(tc.cut)+3 {
				t.Errorf("excising %d samples reported %.1f; below the wrap the figure is "+
					"supposed to be the step itself", tc.cut, step)
			}
			continue
		}
		// A detector here. Not the true size — it cannot be — but it must be
		// unmistakable against the clean baseline, or the operator learns
		// nothing from it.
		if step < 10*clean || step < 10 {
			t.Errorf("excising %d samples reported %.1f against a clean baseline of %.2f; "+
				"a fatal loss must be unmistakable in the log", tc.cut, step, clean)
		}
	}
}

// The statistic itself, on data rather than through the demodulator: a
// constant clock offset must read as no step at all, however fast it runs.
func TestTimingStepIgnoresAConstantClockOffset(t *testing.T) {
	// A steep ramp: 2 samples of drift per symbol is far beyond anything a
	// real crystal pair produces, and must still report nothing.
	ty := make([]float64, 40)
	for i := range ty {
		ty[i] = float64(i) * 2
	}
	if got := timingStepMax(ty); got > 0.001 {
		t.Errorf("a constant clock offset reports a %.3f-sample step; every healthy "+
			"frame would be flagged", got)
	}
	// One step in the middle is found, and reported at its true size rather
	// than diluted by the drift around it.
	ty[20] += 300
	for i := 21; i < len(ty); i++ {
		ty[i] += 300
	}
	if got := timingStepMax(ty); got < 299 || got > 301 {
		t.Errorf("a 300-sample step reported as %.1f", got)
	}
	// Too few symbols to have an opinion, rather than a wrong one.
	if got := timingStepMax([]float64{0, 1, 5}); got != 0 {
		t.Errorf("three symbols produced a %.1f-sample step; there is not enough data to "+
			"separate a step from the slope", got)
	}
}
