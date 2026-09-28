package ofdm

import (
	"bytes"

	"testing"
)

// What the radio does around its own transmission, modelled exactly.
//
// On air, an acknowledgement is lost a large fraction of the time while the
// same burst sent to a station that never transmits decodes 10/10. The only
// code that behaves differently around one's own transmission is in
// internal/radio: while transmitting it *discards* captured chunks outright
// (radio.go:157, a bare `continue`) and then calls Rx.Reset() once the
// transmission ends — and Reset empties the buffer.
//
// That matters here because the burst gate derives its noise floor from a
// 20th-percentile of its own buffer. Straight after a Reset that buffer holds
// almost nothing, so a burst arriving before enough quiet has accumulated is
// measured against a floor computed largely from the burst itself.
//
// Dire Wolf solves the same problem the other way and it is worth recording
// why: demod_mute_input() sets `sam = 0` and keeps feeding every sample
// through the demodulator (src/demod.c, added in 1.7). It never drops samples,
// never stops calling the demodulator, and has no reset at all. The stream
// stays continuous; only its content is silenced.
func TestReplyDecodesAtEveryTurnaroundDelay(t *testing.T) {
	w, err := NewWaveform("BPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}

	noise := newFloorNoise(w, t)
	const chunk = 4800 // 100 ms, as the ALSA backend delivers it

	// The reply lands somewhere in this range in practice: the far end needs a
	// quiet tail to finish decoding, then keys and waits out its TXDelay.
	delays := []int{50, 100, 150, 200, 300, 400, 500, 700, 1000}
	trials := sweep(10)

	var worst struct {
		delay, decoded int
	}
	worst.decoded = trials + 1

	for _, delayMS := range delays {
		decoded := 0
		for i := 0; i < trials; i++ {
			rx := w.NewRx()

			// Idle channel before we say anything.
			feed(rx, noise(sampleRate/2), chunk)

			// We transmit for about a second. internal/radio discards every
			// captured chunk for that whole time, so the receiver sees no
			// samples at all — the stream loses a second of time rather than
			// a second of content.
			rx.Reset()

			// The gap before the reply starts, then the reply itself.
			feed(rx, noise(sampleRate*delayMS/1000), chunk)

			ack := payload(13, int64(i))
			pcm, err := w.Modulate(ack)
			if err != nil {
				t.Fatal(err)
			}
			bed := noise(len(pcm))
			for j := range pcm {
				pcm[j] += bed[j]
			}

			var got [][]byte
			got = append(got, feed(rx, pcm, chunk)...)
			got = append(got, feed(rx, noise(sampleRate/2), chunk)...)

			for _, f := range got {
				if bytes.Equal(f, ack) {
					decoded++
					break
				}
			}
		}
		t.Logf("reply %4d ms after our transmission: %2d/%d decoded", delayMS, decoded, trials)
		if decoded < worst.decoded {
			worst.delay, worst.decoded = delayMS, decoded
		}
	}

	if worst.decoded < trials {
		t.Errorf("a reply %d ms after our own transmission decoded only %d/%d — "+
			"discarding audio while transmitting and then resetting the receiver "+
			"leaves it unable to gate a burst that arrives too soon after",
			worst.delay, worst.decoded, trials)
	}
}

// feed hands samples to the receiver the way a sound card delivers them.
func feed(rx *Rx, samples []int16, chunk int) [][]byte {
	var out [][]byte
	for i := 0; i < len(samples); i += chunk {
		out = append(out, rx.Process(samples[i:min(i+chunk, len(samples))])...)
	}
	return out
}

// newFloorNoise returns a generator for a receiver noise floor 40 dB below the
// waveform's own output — a little worse than the bench pair measures.
//
// Deterministic, and deliberately not math/rand: no seed to explain and the
// same stream on every machine, which is what a failure needs to be reported.
func newFloorNoise(w *Waveform, t *testing.T) func(n int) []int16 {
	t.Helper()
	probe, err := w.Modulate(payload(w.MaxPayload(), 1))
	if err != nil {
		t.Fatal(err)
	}
	var acc float64
	for _, s := range probe {
		acc += float64(s) * float64(s)
	}
	rms := 0.0
	if len(probe) > 0 {
		rms = sqrt(acc / float64(len(probe)))
	}
	level := rms / 100

	var lcg uint64 = 0x2545F4914F6CDD1D
	return func(n int) []int16 {
		out := make([]int16, n)
		for i := range out {
			lcg = lcg*6364136223846793005 + 1442695040888963407
			a := float64(int16(lcg>>32)) / 32768
			b := float64(int16(lcg>>48)) / 32768
			out[i] = int16((a + b) * level)
		}
		return out
	}
}

func sqrt(x float64) float64 {
	if x <= 0 {
		return 0
	}
	g := x
	for i := 0; i < 40; i++ {
		g = 0.5 * (g + x/g)
	}
	return g
}
