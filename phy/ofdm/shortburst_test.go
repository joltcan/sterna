package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// On the bench pair, an acknowledgement-sized frame is lost a large fraction of
// the time while a full-size data frame in the same session decodes every time
// — symmetrically in both directions, at a healthy level, with no overruns.
//
// This test exists to record that **the channel simulator does not reproduce
// it**, which is a result rather than a gap in the test suite: whatever the
// cable applies, it is not noise, not the frequency offset, not the sample
// clock difference and not the distortion floor at the levels actually
// measured. Something outside the model is doing it, and looking for it inside
// the model is looking in the wrong place.
//
// If this test ever starts failing, that is the good outcome — it means the
// simulator finally reproduces the fault and it can be debugged offline.
func TestShortBurstsSurviveTheModelledCable(t *testing.T) {
	// The bench pair measures worse than the Cable preset declares: 27 dB of
	// margin (a -14.8 dBFS peak against a -41.5 dBFS floor), not 45. Both are
	// checked, so the preset is not quietly flattering itself.
	cases := []struct {
		name string
		cfg  channel.Config
	}{
		{"Cable as declared", channel.Cable},
		{"the margin actually measured on the bench", channel.Config{
			SNRdB: 27, ClockPPM: 120, EVMFloorDB: 40, Seed: 1}},
		{"the same, with a handheld's frequency error", channel.Config{
			SNRdB: 27, ClockPPM: 120, EVMFloorDB: 40, FreqOffsetHz: 3, Seed: 1}},
	}
	// 13 bytes is exactly what an acknowledgement carries, and it is the size
	// that goes missing on air.
	const ackBytes = 13
	trials := sweep(20)

	for _, mode := range []string{"BPSK-1/2", "QPSK-1/2"} {
		w, err := NewWaveform(mode)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			decoded := 0
			for i := 0; i < trials; i++ {
				cfg := c.cfg
				cfg.Seed = int64(i + 1) // a different draw each trial
				ch := channel.New(cfg, sampleRate)

				p := payload(ackBytes, int64(i))
				pcm, err := w.Modulate(p)
				if err != nil {
					t.Fatal(err)
				}
				stream := make([]int16, 0, len(pcm)+sampleRate/2)
				stream = append(stream, make([]int16, sampleRate/4)...)
				stream = append(stream, pcm...)
				stream = append(stream, make([]int16, sampleRate/4)...)

				rx := w.NewReceiver()
				for _, f := range rx.Process(ch.Apply(stream)) {
					if bytes.Equal(f, p) {
						decoded++
						break
					}
				}
			}
			if decoded != trials {
				t.Errorf("%s, %s: %d/%d acknowledgement-sized frames decoded — "+
					"the simulator now reproduces the on-air short-burst loss, so debug it here",
					mode, c.name, decoded, trials)
			}
		}
	}
}
