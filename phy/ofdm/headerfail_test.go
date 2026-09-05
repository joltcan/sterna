package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// A header that fails its CRC must be counted, because for a long time it was
// not, and the silence cost a wrong diagnosis.
//
// Undecoded() is hdr-frames, and hdr only rises AFTER a header has decoded, so
// a frame whose header failed moved no counter at all. A link losing most of
// its traffic there reported gated bursts, zero undecodable frames and no
// failed blocks — which reads as a failure somewhere earlier, and on
// 2026-09-05 was argued to be one.
func TestAFailedHeaderIsCounted(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates twenty bursts")
	}
	prof, ok := ProfileByName("anyradio")
	if !ok {
		t.Fatal("no anyradio profile")
	}
	w, err := NewWaveformProfile("QAM16-3/4", prof)
	if err != nil {
		t.Fatal(err)
	}
	sent := payload(60, 3)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}

	run := func(disp float64) (decoded, hdrFails int) {
		const runs = 10
		for seed := int64(0); seed < runs; seed++ {
			var stream []int16
			stream = append(stream, make([]int16, sampleRate/2)...)
			stream = append(stream, burst...)
			stream = append(stream, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			cfg := channel.Config{SNRdB: 26, Seed: seed,
				DispersionSamples: disp, DispersionHz: 1031}
			for _, f := range feed(rx, channel.New(cfg, sampleRate).Apply(stream), 4800) {
				if bytes.Equal(f, sent) {
					decoded++
					break
				}
			}
			hdrFails += rx.HeaderFails()
		}
		return
	}

	// A clean channel must not accuse the header of anything. A counter that
	// ticks when nothing is wrong is worse than none, because it invites the
	// next investigation down the wrong path.
	if d, hf := run(0); d != 10 || hf != 0 {
		t.Errorf("on a clean channel: %d of 10 frames and %d header failures, want 10 and 0", d, hf)
	}

	// Dispersion far past the cyclic prefix destroys the header, and the
	// counter must say so rather than leaving the failure invisible.
	d, hf := run(120)
	if d != 0 {
		t.Errorf("at 120 samples of dispersion %d of 10 frames still decoded; the severity "+
			"that used to break the header no longer does, so this test is measuring nothing", d)
	}
	if hf < 8 {
		t.Errorf("ten frames destroyed by dispersion produced %d header failures; the failure "+
			"is not being counted and is therefore invisible to an operator", hf)
	}
	t.Logf("clean: 10/10, no header failures. 120 samples dispersion: %d/10, %d header failures", d, hf)
}
