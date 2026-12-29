package ofdm

import (
	"bytes"
	"fmt"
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
// for a frame that may only have faded puts that verdict off, it does not
// lose it or double it.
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

// A frame that starts inside the span a truncated frame's header stated is
// delivered when it ends, not when that span has arrived: the truncated
// frame's body is not heard, so it holds neither the scan nor, for longer
// than a frame survives, the gate. It is delivered, once, and the truncated
// frame is counted, once.
//
// Held to the stated end, as the gate first was (3104f80), the short frame
// came out 0.17 s after its own end in 256- and 1024-sample chunks and
// 0.25 s after it in 100 ms ones, when the stated end had come.
func TestAFrameInsideATruncatedFramesSpanIsDeliveredWhenItEnds(t *testing.T) {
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
		if late := at - shortEnd; late > chunk+streamRetryGrowth {
			t.Errorf("%d-sample chunks: delivered %d samples after it ended", chunk, late)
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

// A dip no longer than a frame survives does not cost it the frame under a
// closed squelch, where it takes the level under the gate: with the body cut
// down to the floor for up to twelve symbols at rate 1/2 and eight at 3/4, a
// frame is delivered wherever the dip falls against the blocks its body is
// listened to in, and in one call as in 100 ms chunks. That is what the
// frame's code does with the same holes under open-squelch hiss, where the
// gate has no part in it. At de8c7c5 each dip of two symbols or more lost
// it: 0 of 16 in every cell of the longer table this is a part of.
//
// A dip of twenty symbols, which no frame survives, is one undecodable
// frame.
func TestADipNoLongerThanAFrameSurvivesIsBridged(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over eight offsets on one goroutine; the plain suite runs it")
	}
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		for _, c := range []struct {
			mode   string
			octets int
			dip    int
			want   int
		}{{"BPSK-1/2", 440, 12, 1}, {"QAM16-3/4", 1024, 8, 1}, {"BPSK-1/2", 440, 20, 0}} {
			w, err := NewWaveformProfile(c.mode, prof)
			if err != nil {
				t.Fatal(err)
			}
			w.SetPayloadBlocks(maxFrameBlocks)
			p := payload(c.octets, 7)
			frame, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off < 8; off++ {
				rng := rand.New(rand.NewSource(int64(40 + off)))
				f := append([]int16(nil), frame...)
				a := rampLen + (4+8+off)*symLen
				clear(f[a:min(len(f), a+c.dip*symLen)])
				air := levelAt(rng, len(f)+4*sampleRate, -60)
				at := 2*sampleRate + off*311
				for i, v := range onCarrier(rng, f, -25, -200) {
					air[at+i] += v
				}
				for _, chunk := range []int{4800, len(air)} {
					rx := w.NewRx()
					got := feed(rx, air, chunk)
					if len(got) != c.want || c.want == 1 && !bytes.Equal(got[0], p) {
						t.Errorf("%s %s, a dip of %d symbols from body symbol %d, %d-sample chunks: %d frames delivered, want %d",
							prof.name, c.mode, c.dip, 8+off, chunk, len(got), c.want)
					}
					if rx.Undecoded() != 1-c.want {
						t.Errorf("%s %s, a dip of %d symbols from body symbol %d, %d-sample chunks: Undecoded %d, want %d",
							prof.name, c.mode, c.dip, 8+off, chunk, rx.Undecoded(), 1-c.want)
					}
				}
			}
		}
	}
}

// A header for the longest frame there is, sent into a closed squelch with
// a few symbols of a body and nothing after them, holds the gate for as long
// as a fade could last and no longer: bodyHole symbols past the last that was
// heard, where its own statement is 52 s on anyradio.
func TestAHeaderAloneDoesNotHoldTheGate(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		frame, err := w.Modulate(payload(maxFrameBytes, 1))
		if err != nil {
			t.Fatal(err)
		}
		for _, kept := range []int{4, 23} {
			for _, chunk := range []int{256, 4800} {
				rng := rand.New(rand.NewSource(7))
				air := levelAt(rng, 6*sampleRate, -92)
				cut := 2 * sampleRate
				for _, v := range onCarrier(rng, frame[:rampLen+(4+kept)*symLen], -25, -200) {
					air[cut] += v
					cut++
				}
				rx := w.NewRx()
				until := 0
				for i := 0; i < len(air); i += chunk {
					hi := min(len(air), i+chunk)
					if got := rx.Process(air[i:hi]); len(got) != 0 {
						t.Fatalf("%s: a header alone was delivered as a frame", prof.name)
					}
					if len(rx.appts) > 0 {
						until = hi
					}
				}
				what := fmt.Sprintf("%s, a header and %d symbols of a %.0f s frame, %d-sample chunks", prof.name, kept, w.FrameDuration(maxFrameBytes).Seconds(), chunk)
				t.Logf("%s: the gate stood open for %.2f s after them", what, float64(until-cut)/sampleRate)
				// The body counts as heard for a symbol past the cut, because one
				// buried symbol is allowed for, and for another when the noise of
				// one behind it reads clear, as a fifth of them do on anyradio.
				if limit := (bodyHole+3)*symLen + chunk; until-cut > limit {
					t.Errorf("%s: the gate stood open %d samples after them, want %d at the most", what, until-cut, limit)
				}
				if rx.Undecoded() != 1 {
					t.Errorf("%s: Undecoded %d, want 1", what, rx.Undecoded())
				}
			}
		}
	}
}

// Nor does it hold the floor. After a transmission of the station's own the
// buffer holds no quiet, the header arrives, its frame does not, and the
// channel has stepped 47 dB up for good: the floor follows it as soon as it
// does with no such header, to within the fade the frame is allowed. Held to
// the stated end it came after 56.6 s on anyradio and 41.8 s on dataport, 5.0
// without the header (measured at de8c7c5).
func TestAHeaderAloneDoesNotHoldTheFloor(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		frame, err := w.Modulate(payload(maxFrameBytes, 1))
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 4*sampleRate, -92), 4800)
		rx.Reset()
		before := rx.floor
		air := levelAt(rng, 8*sampleRate, -45)
		for i, v := range onCarrier(rng, frame[:rampLen+8*symLen], -25, -200) {
			air[i] += v
		}
		followed, stood := -1.0, false
		for i := 0; i < len(air); i += 4800 {
			rx.Process(air[i : i+4800])
			stood = stood || len(rx.appts) > 0
			if followed < 0 && rx.floor > 100*before {
				followed = float64(i+4800) / sampleRate
			}
		}
		t.Logf("%s: the floor followed after %.1f s", prof.name, followed)
		if !stood {
			t.Errorf("%s: no appointment was made; the scene shows nothing", prof.name)
		}
		if followed < 0 || followed > 6 {
			t.Errorf("%s: the floor followed the louder channel after %.1f s (-1 is never), want within 6", prof.name, followed)
		}
	}
}
