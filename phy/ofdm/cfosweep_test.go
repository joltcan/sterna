package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// A carrier offset is taken out in either direction, on every profile and at
// both ends of the ladder.
//
// SPEC 20.9.1(7) asks for at least +/-20 Hz: handhelds are routinely 10 to
// 20 Hz off, and which of two stations is the high one is chance. The suite
// had the offset in one direction only. TestSurvivesTheFMPresets stops at
// MarginalFM's +12 Hz, which the fine stage reaches alone; the scenes of
// TestSomethingShortAndLoudBesideAFrameOffFrequency and
// TestAFrameThatSharesALookWithHiss are 20 Hz off, upward, in QPSK-1/2 on
// anyradio, and the race build skips both. A coarse stage that corrected
// nothing below -15 Hz passed every test in the package with the recordings
// present (2026-12-28), and decoded nothing 20 Hz low.
//
// The bar is the specification's 20 Hz; 30 and 40 are held as well because
// the coarse stage's angle is unambiguous to 46.9 Hz and the receiver does
// reach them. Measured at 14845bc, four modes on three profiles, a clean
// path and five seeds at 22 dB with 150 ppm: every frame from -46 to +46 Hz,
// none at +47 or beyond +/-50, and at -47 only the clean ones. An offset
// past 40 is left out as too near that edge to be a bar.
func TestCarrierOffsetIsCorrectedBothWays(t *testing.T) {
	// Either direction at the specification's figure first, and the two
	// ends of the ladder: under -race two of each are all that run (sweep).
	offsets := []float64{-20, 20, -40, 40, -30, 30, -12, 12}
	modes := []string{"BPSK-1/2", "QAM64-3/4", "QAM16-3/4"}
	for _, p := range Profiles() {
		for _, mode := range modes[:sweep(len(modes))] {
			w, err := NewWaveformProfile(mode, p)
			if err != nil {
				t.Fatal(err)
			}
			want := payload(w.MaxPayload(), 4)
			pcm, err := w.Modulate(want)
			if err != nil {
				t.Fatal(err)
			}
			for _, hz := range offsets[:sweep(len(offsets))] {
				for _, path := range []struct {
					name string
					cfg  channel.Config
				}{
					{"a clean path", channel.Config{NoNoise: true}},
					{"22 dB and 150 ppm", channel.Config{SNRdB: 22, ClockPPM: 150, Seed: 1}},
				} {
					path.cfg.FreqOffsetHz = hz
					got := w.NewRx().Process(channel.New(path.cfg, sampleRate).Apply(pad(pcm)))
					if len(got) != 1 || !bytes.Equal(got[0], want) {
						t.Errorf("%s %s, %+.0f Hz off over %s: decoded %d frames, want the one sent",
							p.name, mode, hz, path.name, len(got))
					}
				}
			}
		}
	}
}
