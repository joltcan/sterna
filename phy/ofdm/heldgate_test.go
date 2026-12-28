package ofdm

import (
	"bytes"
	"math"
	"math/rand"
	"testing"
)

// nulledFrame is a QPSK-1/2 anyradio frame of 21 bytes, the size of a
// CONNECT, whose level dips to a hundredth and back in the middle of its
// payload as a 3 Hz flat fade takes it, over the -60 dBFS floor of a sound
// card, with a second of that floor before and after. cut, when positive,
// silences the transmission from that sample of the frame on.
func nulledFrame(t *testing.T, seed int64, cut int) (payload []byte, pcm []int16) {
	t.Helper()
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	payload = []byte("a frame with a null..")
	tx, err := w.Modulate(payload)
	if err != nil {
		t.Fatal(err)
	}
	const null, period = 9000, 16000.0 // the dip's deepest sample; 3 Hz at 48 kHz
	rng := rand.New(rand.NewSource(seed))
	pcm = make([]int16, 48000+len(tx)+48000)
	for i := range pcm {
		v := rng.NormFloat64() * 0.001 * 32767
		if k := i - 48000; k >= 0 && k < len(tx) && (cut <= 0 || k < cut) {
			v += float64(tx[k]) * (1 - 0.99*(1+math.Cos(2*math.Pi*float64(k-null)/period))/2)
		}
		pcm[i] = int16(math.Round(v))
	}
	return payload, pcm
}

// A frame whose level dips under the gate for longer than the gate bridges
// is still one frame: its header has said how long it is. The gate used to
// end the burst at the dip, the part before it was demodulated as a
// truncated frame and consumed, and a frame whose code carries it across the
// dip was lost, at every chunking. See holdGate.
func TestADipInsideAFrameDoesNotEndItsBurst(t *testing.T) {
	payload, pcm := nulledFrame(t, 1, 0)
	for _, chunk := range []int{256, 1024, 4800} {
		for _, lead := range []int{0, 1500, 3100} {
			w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
			rx := w.NewRx()
			var got [][]byte
			in := pcm[lead:]
			for lo := 0; lo < len(in); lo += chunk {
				got = append(got, rx.Process(in[lo:min(lo+chunk, len(in))])...)
			}
			if len(got) != 1 || !bytes.Equal(got[0], payload) {
				t.Errorf("%d-sample chunks, %d samples in: %d frames delivered, want the one sent (undecoded %d, header fails %d)",
					chunk, lead, len(got), rx.Undecoded(), rx.HeaderFails())
			} else if rx.Undecoded() != 0 {
				t.Errorf("%d-sample chunks, %d samples in: a delivered frame also counted undecoded %d times",
					chunk, lead, rx.Undecoded())
			}
		}
	}
}

// A transmission that really stops inside a frame is still counted, once, as
// a frame whose header decoded and whose payload did not: holding the gate
// for the frame's stated length moves that verdict to the frame's end, it
// does not lose it or double it.
func TestATruncatedFrameIsStillCountedOnce(t *testing.T) {
	_, pcm := nulledFrame(t, 1, 7*symLen)
	for _, chunk := range []int{256, 1024, 4800} {
		w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
		rx := w.NewRx()
		n := 0
		for lo := 0; lo < len(pcm); lo += chunk {
			n += len(rx.Process(pcm[lo:min(lo+chunk, len(pcm))]))
		}
		if n != 0 || rx.Undecoded() != 1 {
			t.Errorf("%d-sample chunks: %d frames delivered and %d counted undecoded, want 0 and 1", chunk, n, rx.Undecoded())
		}
	}
}

// truncatedThenShort is a QPSK-1/2 frame of the largest payload that stops seven symbols
// in, and a 21-byte frame that starts 20 symbols after the long one did,
// inside the span the long frame's header states, over the card floor. It
// reports where the long frame starts, where its header says it ends and
// where the short frame ends.
func truncatedThenShort(t *testing.T) (short []byte, pcm []int16, longStart, longEnd, shortEnd int) {
	t.Helper()
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	long, err := w.Modulate(bytes.Repeat([]byte("long frame, cut. "), 300)[:w.MaxPayload()])
	if err != nil {
		t.Fatal(err)
	}
	short = []byte("the frame behind it..")
	stx, err := w.Modulate(short)
	if err != nil {
		t.Fatal(err)
	}
	longStart = 48000
	longEnd = longStart + len(long)
	at := longStart + 20*symLen
	shortEnd = at + len(stx)
	if shortEnd >= longEnd {
		t.Fatalf("the short frame ends at %d, past the long frame's stated end %d", shortEnd, longEnd)
	}
	rng := rand.New(rand.NewSource(2))
	pcm = make([]int16, longEnd+96000)
	for i := range pcm {
		v := rng.NormFloat64() * 0.001 * 32767
		if k := i - longStart; k >= 0 && k < 7*symLen {
			v += float64(long[k])
		}
		if k := i - at; k >= 0 && k < len(stx) {
			v += float64(stx[k])
		}
		pcm[i] = int16(math.Round(v))
	}
	return short, pcm, longStart, longEnd, shortEnd
}

// What holding the gate costs, pinned so that it is known: a frame that
// starts inside the span a truncated frame's header stated is delivered when
// that span has arrived, not at its own end, because the scan's next look at
// a held burst is at the held frame's stated end, as it already is in a
// burst that never goes quiet. It is delivered, once, and the truncated frame
// is counted, once.
func TestAFrameInsideATruncatedFramesSpanWaitsForItsEnd(t *testing.T) {
	short, pcm, _, longEnd, shortEnd := truncatedThenShort(t)
	for _, chunk := range []int{256, 1024, 4800} {
		w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
		rx := w.NewRx()
		n, at := 0, 0
		for lo := 0; lo < len(pcm); lo += chunk {
			hi := min(lo+chunk, len(pcm))
			for _, f := range rx.Process(pcm[lo:hi]) {
				if !bytes.Equal(f, short) {
					t.Fatalf("%d-sample chunks: delivered a frame that was not sent whole", chunk)
				}
				n, at = n+1, hi
			}
		}
		if n != 1 || rx.Undecoded() != 1 {
			t.Errorf("%d-sample chunks: the short frame delivered %d times and %d counted undecoded, want 1 and 1", chunk, n, rx.Undecoded())
			continue
		}
		t.Logf("%d-sample chunks: short frame ended at %.2f s, the long frame's stated end is %.2f s, delivered at %.2f s",
			chunk, float64(shortEnd)/48000, float64(longEnd)/48000, float64(at)/48000)
		if late := at - longEnd; late > chunk+8*symLen {
			t.Errorf("%d-sample chunks: delivered %d samples after the span it waited for had arrived", chunk, late)
		}
	}
}

// A Reset inside a held frame's span, as the station's own keyup makes one,
// does not lose the count of the frame whose header was read.
func TestATruncatedFrameIsCountedAcrossAReset(t *testing.T) {
	_, pcm, longStart, _, _ := truncatedThenShort(t)
	for _, chunk := range []int{256, 1024, 4800} {
		w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
		rx := w.NewRx()
		stop := longStart + 15*symLen // the transmission has stopped and the region settled
		for lo := 0; lo < stop; lo += chunk {
			rx.Process(pcm[lo:min(lo+chunk, stop)])
		}
		rx.Reset()
		if u := rx.Undecoded(); u != 1 {
			t.Errorf("%d-sample chunks: Undecoded() = %d after the Reset, want 1", chunk, u)
		}
	}
}
