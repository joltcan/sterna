package ofdm

import (
	"math"
	"testing"

	"sterna/channel"
)

// The reported SNR does not track the channel, and this test exists to pin
// that down rather than to bless it.
//
// Applying a known SNR to the burst alone and asking the receiver what it sees:
//
//	applied     6    12    18    24    30 dB
//	BPSK-1/2 16.0  21.0  24.4  25.8  26.3
//	QAM64-3/4   -  22.4  28.1  33.1  36.5
//
// Three faults. It over-reports by about 10 dB at the low end. It compresses:
// 24 dB of real change becomes 10 dB of reported change for BPSK. And it is
// density-dependent — a 10 dB spread between constellations on an identical
// channel.
//
// **A correct estimator would track the applied SNR within a few dB and give
// the same answer for every mode, because the channel does not know what
// constellation is being sent through it.** This one cannot be used to
// characterise a link or to choose a mode, which matters because the
// EGPRS-style rate control in research Part VII is designed to do exactly that
// from this number, and because two conclusions about the bench link were built
// on it and had to be retracted.
//
// The test asserts the *current* behaviour so the suite stays green and so that
// fixing the estimator trips it. When it fails, read this comment: the fix is
// to make it agree with the applied SNR, and the assertions below should then
// be replaced with that.
func TestEstimatorIsNotYetTrustworthy(t *testing.T) {
	report := func(mode string, snr float64) (float64, bool) {
		w, err := NewWaveform(mode)
		if err != nil {
			t.Fatal(err)
		}
		var sum float64
		n := 0
		for i := 0; i < 6; i++ {
			ch := channel.New(channel.Config{SNRdB: snr, Seed: int64(i + 1)}, sampleRate)
			p := payload(w.MaxPayload()-13, int64(i))
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			// The channel goes on the burst alone. applyNoise scales to the
			// power of whatever it is handed, so padding first and applying
			// after understates the noise by however much silence is in the
			// buffer — which cost one wrong reading of this very table.
			dirty := ch.Apply(pcm)
			s := make([]int16, 0, len(dirty)+sampleRate)
			s = append(s, make([]int16, sampleRate/2)...)
			s = append(s, dirty...)
			s = append(s, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			if got := rx.Process(s); len(got) > 0 {
				sum += rx.SNR()
				n++
			}
		}
		if n == 0 {
			return 0, false
		}
		return sum / float64(n), true
	}

	// It saturates: a large increase in the real channel barely moves it.
	lo, ok1 := report("BPSK-1/2", 18)
	hi, ok2 := report("BPSK-1/2", 30)
	if !ok1 || !ok2 {
		t.Fatal("BPSK-1/2 failed to decode on a clean channel")
	}
	if hi-lo > 6 {
		t.Errorf("BPSK-1/2 reported %.1f dB at 18 and %.1f at 30 — a %.1f dB response "+
			"to a 12 dB change. If the estimator was fixed, update this test", lo, hi, hi-lo)
	}

	// It disagrees with itself across densities on the same channel.
	bpsk, _ := report("BPSK-1/2", 24)
	qam, ok := report("QAM64-3/4", 24)
	if !ok {
		t.Fatal("QAM64-3/4 failed to decode on a clean channel")
	}
	if math.Abs(qam-bpsk) < 4 {
		t.Errorf("BPSK reported %.1f dB and QAM64-3/4 %.1f on the same channel — "+
			"they now agree, so the estimator may be fixed; update this test", bpsk, qam)
	}
}
