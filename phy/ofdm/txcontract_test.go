package ofdm

import (
	"math"
	"testing"
)

// testPayload is n octets that are not all alike, so no symbol of the burst
// is a degenerate one.
func testPayload(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i*37 + 11)
	}
	return p
}

// FrameDuration is the airtime of what Modulate produces: phy.Modem says so,
// and the link layer plans with the figure. It decides how many frames fit a
// transmission, whether a step down the ladder still fits the transmit-time
// budget, and when an acknowledgement is overdue. (The limit itself is
// enforced on the modulated samples, so a wrong figure cannot hold the
// transmitter keyed; it plans batches that are then refused, and mistimes
// retransmissions.)
//
// Nothing compared the two. The assertions on FrameDuration were "positive",
// "shrinks stepping up" and "under two seconds", and a figure that left out
// three of the four preamble symbols, 65 ms a frame, passed the tree.
//
// Every profile at every rung, at the payload sizes either side of a block
// boundary and at the largest; then down the ladder from each profile's top
// rung, where the block count stays and the mode moves. Compared in samples,
// to within one: the duration goes through a float and is cut to a
// nanosecond.
func TestFrameDurationIsTheModulatedLength(t *testing.T) {
	check := func(w *Waveform, n int) {
		t.Helper()
		pcm, err := w.Modulate(testPayload(n))
		if err != nil {
			t.Errorf("%s, %d octets: %v", w.Name(), n, err)
			return
		}
		claimed := w.FrameDuration(n).Seconds() * 48000
		if math.Abs(claimed-float64(len(pcm))) > 1 {
			t.Errorf("%s, %d octets: FrameDuration says %v, which is %.1f samples; Modulate produced %d",
				w.Name(), n, w.FrameDuration(n), claimed, len(pcm))
		}
	}
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{1, 32, 33, w.MaxPayload()} {
				check(w, n)
			}
		}
		w, err := NewWaveformProfile(Modes[len(Modes)-1].Name, p)
		if err != nil {
			t.Fatal(err)
		}
		for w.StepDown() {
			check(w, 33)
			check(w, w.MaxPayload())
		}
	}
}

// Every burst is scaled so its largest sample is 13000, about -8 dBFS. That
// is the level every station's drive and -txgain setting have been set
// against, on the air, by ear at the far end: a station cannot hear its own
// overdeviation. Nothing held it. Raised to 20000, 3.7 dB hotter into every
// transmitter's audio input at its existing gain, the tree passed.
//
// The number is written out here and not taken from the constant, so that
// changing the constant is a decision somebody has to make twice.
func TestABurstPeaksAtTheLevelStationsAreSetAgainst(t *testing.T) {
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{1, w.MaxPayload()} {
				pcm, err := w.Modulate(testPayload(n))
				if err != nil {
					t.Fatal(err)
				}
				peak := 0
				for _, v := range pcm {
					if a := int(v); a > peak {
						peak = a
					} else if -a > peak {
						peak = -a
					}
				}
				if peak != 13000 {
					t.Errorf("%s, %d octets: the burst peaks at %d, want 13000", w.Name(), n, peak)
				}
			}
		}
	}
}
