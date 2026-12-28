package ofdm

import (
	"bytes"
	"math"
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
// Two bars, and a failure says which. Up to 20 Hz is the specification's
// (20.9.1(7), at least +/-20 Hz). 30 and 40 Hz are this receiver's own
// reach and bind nobody else: the coarse stage's angle is unambiguous to
// 46.9 Hz (20.9.2, which is informative) and the receiver does get there.
// Measured on BPSK-1/2, QPSK-1/2, QAM16-3/4 and QAM64-3/4 on three
// profiles, a clean path and five seeds at 22 dB with 150 ppm: every frame
// from -46 to +46 Hz, none at +47, and at -47 the 22 dB ones (60 of 60) but
// none of the clean ones (0 of 12). An offset past 40 is left out as too
// near that edge to be a bar.
//
// This holds the coarse stage. With the fine stage of 20.9.2(5) taken out
// altogether every cell here still decodes (review of 2026-12-28); what
// holds that one is TestReportedClockAndCarrierOffsetsFollowTheChannel,
// whose reported offset is the two stages' sum.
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
						bar := "the specification's bar, SPEC 20.9.1(7)"
						if math.Abs(hz) > 20 {
							bar = "past the specification's 20 Hz: the reference receiver's own reach, SPEC 20.9.2"
						}
						t.Errorf("%s %s, %+.0f Hz off over %s: decoded %d frames, want the one sent (%s)",
							p.name, mode, hz, path.name, len(got), bar)
					}
				}
			}
		}
	}
}
