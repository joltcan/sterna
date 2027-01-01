package ofdm

import (
	"bytes"
	"math"
	"os"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// What the waveform ratchet's sample cannot see, counted.
//
// `sterna eval` sends four frames in each of five seeds at every point and
// records the median seed, so a point reads 1.00 whenever three of the five
// seeds deliver four of four. A mode with a frame error rate of 11%, the
// floor a 40-of-40 screen once read as clean, does that 73 times in 100.
// More seeds do not help: `-seeds 50` is two hundred frames and still prints
// the median seed, which is 1.00 for any error rate under about 16%.
//
// So this sends the ratchet's own frames (its payloads, padding, channel and
// seed numbering, fifty seeds of four) and reports the mean instead, at
// signal-to-noise ratios well past the cliff, where what is left is a floor.
// The two QAM64 modes with QAM16-3/4 beside them as the control, on three
// paths: the ratchet's own, which is flat; the same with a microphone path's
// edges, 300 and 3000 Hz; and that path again at the dataport profile, whose
// bottom carrier sits at 375 Hz where the lower edge does its damage.
//
// Measured 2026-12-27 at 18, 25 and 40 dB: no frame of 200 lost at any mode
// on the first two paths, which puts each floor under 1.5% at 95%. At
// dataport through the microphone path QAM64-3/4 lost 10 of 200 at each of
// the three, 5.0% (2.0 to 8.0), the same at 40 dB as at 18, which is what a
// floor looks like; 40 or 41 of the 50 seeds were perfect, so the median
// reads 1.00, and the ratchet's own five seeds lost one frame of twenty.
// The 11% itself was not reproduced on any of the three paths.
//
// It is a sweep for a person to read, off unless STERNA_ERRORFLOOR is set,
// and it asserts nothing: the ratchet's rule is that nothing gets worse
// unannounced, and this is the figure to announce a floor with.
func TestErrorFloorAtTwoHundredFrames(t *testing.T) {
	if os.Getenv("STERNA_ERRORFLOOR") == "" {
		t.Skip("set STERNA_ERRORFLOOR=1 to count 200 frames a point where the ratchet counts 20")
	}
	// cmd/sterna's evalPayload, which this package cannot import.
	payload := func(seed int64) []byte {
		b := make([]byte, 64)
		x := uint32(seed*2654435761 + 1) //nolint:gosec // the ratchet's own generator, wrapping as it does
		for i := range b {
			x = x*1664525 + 1013904223
			b[i] = byte(x >> 24)
		}
		return b
	}
	const seeds, framesPerSeed = 50, 4
	paths := []struct {
		name   string
		prof   *Profile
		lo, hi float64
	}{
		{"anyradio, flat", AnyRadio, 0, 0},
		{"anyradio, 300-3000 Hz", AnyRadio, 300, 3000},
		{"dataport, 300-3000 Hz", DataPort, 300, 3000},
	}
	for _, path := range paths {
		for _, mode := range []string{"QAM16-3/4", "QAM64-1/2", "QAM64-3/4"} {
			w, err := NewWaveformProfile(mode, path.prof)
			if err != nil {
				t.Fatal(err)
			}
			for _, snr := range []float64{18, 25, 40} {
				lost, first20, perfect := 0, 0, 0
				for s := 1; s <= seeds; s++ {
					ok := 0
					for f := 0; f < framesPerSeed; f++ {
						seed := int64(s*1000 + f)
						sent := payload(seed)
						pcm, err := w.Modulate(sent)
						if err != nil {
							t.Fatal(err)
						}
						// evalPad's 50 ms ahead and 150 ms behind.
						padded := append(append(make([]int16, 2400), pcm...), make([]int16, 7200)...)
						cfg := channel.Config{SNRdB: snr, ClockPPM: 120, EVMFloorDB: 28, Seed: seed,
							PassbandLowHz: path.lo, PassbandHighHz: path.hi}
						for _, got := range feed(w.NewRx(), channel.New(cfg, sampleRate).Apply(padded), 4800) {
							if bytes.Equal(got, sent) {
								ok++
							}
						}
					}
					lost += framesPerSeed - ok
					if s <= 5 {
						first20 += framesPerSeed - ok
					}
					if ok == framesPerSeed {
						perfect++
					}
				}
				n := float64(seeds * framesPerSeed)
				p := float64(lost) / n
				// The 95% interval: the normal approximation where frames
				// were lost, and where none were the rate at which n clean
				// frames would still turn up one time in twenty.
				lo, hi := max(0, p-1.96*math.Sqrt(p*(1-p)/n)), p+1.96*math.Sqrt(p*(1-p)/n)
				if lost == 0 {
					lo, hi = 0, 1-math.Pow(0.05, 1/n)
				}
				median := "1.00"
				if perfect*2 < seeds {
					median = "under 1.00"
				}
				t.Logf("%-22s %-9s %2.0f dB: %3d of %d frames lost, %4.1f%% (95%%: %.1f to %.1f); the ratchet's own 20 lost %d; "+
					"%d of %d seeds perfect, so the median seed reads %s",
					path.name, mode, snr, lost, int(n), 100*p, 100*lo, 100*hi, first20, perfect, seeds, median)
			}
		}
	}
}
