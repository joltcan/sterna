package ofdm

import (
	"bytes"
	"math"
	"testing"
)

// The rapid-turnaround test above puts *digital silence* between bursts, and
// that is not what a radio delivers. A receiver hears its own noise floor
// continuously — squelch tail, receiver hiss, the sound card's own floor — so
// "quiet" is never zero, and the gate's threshold is a percentile of whatever
// is in the buffer rather than a comparison against nothing.
//
// A zero-filled gap is also uniquely forgiving: the 20th-percentile floor
// collapses to the 1e-9 clamp, so the threshold sits far below any real signal
// and every burst clears it. Put a genuine floor there and the same gate has to
// work for its living. That difference is exactly the kind of thing that passes
// in a test and stalls on a cable.
//
// This also runs long enough to expose accumulation. A transfer that moves a
// few frames and then dies looks like state that degrades, so the test asserts
// on the receiver's own buffer as well as on the frames: nothing may grow
// without bound while audio keeps arriving.
func TestLongExchangeOverANoiseFloor(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}

	// Burst amplitude first, so the floor can be set relative to it rather than
	// to a guessed absolute number.
	probe, err := w.Modulate(payload(w.MaxPayload(), 1))
	if err != nil {
		t.Fatal(err)
	}
	var acc float64
	for _, s := range probe {
		acc += float64(s) * float64(s)
	}
	burstRMS := math.Sqrt(acc / float64(len(probe)))

	// 40 dB below the signal. The bench pair measures 49 dB between a -14 dBFS
	// signal and a -63 dBFS floor, so this is a little worse than the real link
	// and far better than the waveform's limit.
	noiseRMS := burstRMS / 100

	// A deterministic LCG rather than math/rand: no import, no seed to explain,
	// and the same stream on every machine and every run, which is what a
	// failure needs to be reproducible.
	var lcg uint64 = 0x2545F4914F6CDD1D
	noise := func(n int) []int16 {
		out := make([]int16, n)
		for i := range out {
			lcg = lcg*6364136223846793005 + 1442695040888963407
			// Two 16-bit draws summed: triangular, close enough to a floor and
			// nothing like a tone.
			a := float64(int16(lcg>>32)) / 32768
			b := float64(int16(lcg>>48)) / 32768
			out[i] = int16((a + b) * noiseRMS)
		}
		return out
	}

	const exchanges = 40
	var stream []int16
	var want [][]byte
	stream = append(stream, noise(sampleRate/4)...)
	for i := 0; i < exchanges; i++ {
		// A full-size data frame one way, then a short frame for the ack back.
		for _, n := range []int{w.MaxPayload(), 16} {
			p := payload(n, int64(i*2+n))
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			// The far end is not transmitting while this burst is on the air,
			// but the receiver's own front end still contributes its floor.
			bed := noise(len(pcm))
			for j := range pcm {
				pcm[j] += bed[j]
			}
			stream = append(stream, pcm...)
			want = append(want, p)
			stream = append(stream, noise(sampleRate*200/1000)...)
		}
	}
	stream = append(stream, noise(sampleRate*400/1000)...)

	rx := w.NewRx()
	var got [][]byte
	const chunk = 4800 // 100 ms, as the ALSA backend delivers it
	worstBuf := 0
	for i := 0; i < len(stream); i += chunk {
		got = append(got, rx.Process(stream[i:min(i+chunk, len(stream))])...)
		if len(rx.buf) > worstBuf {
			worstBuf = len(rx.buf)
		}
	}

	if len(got) != len(want) {
		t.Errorf("decoded %d frames of %d over a noise floor", len(got), len(want))
	}
	for i := range got {
		if i < len(want) && !bytes.Equal(got[i], want[i]) {
			t.Errorf("frame %d decoded but does not match what was sent", i)
			break
		}
	}

	// The receiver trims to the tail of the last burst it finished with, so the
	// working set is a few frames however long the session runs. A buffer that
	// tracks the whole stream means the gate stopped advancing, which is the
	// shape of a transfer that dies partway: every later Process call then
	// rescans everything heard since, and a Pi falls behind and stays behind.
	// Three of the longest bursts is the bound: one being received, one held as
	// the tail after a trim, and one of slack for where the chunks fall. It is
	// expressed against the burst rather than as a constant so that a mode with
	// longer frames does not silently need the number edited.
	if limit := 3 * len(probe); worstBuf > limit {
		t.Errorf("receive buffer reached %d samples (%.1fs) against a %d-sample burst; it is tracking the whole stream, not the current burst",
			worstBuf, float64(worstBuf)/sampleRate, len(probe))
	}
}
