package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/joltcan/sterna/channel"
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
// Held to the stated end, as the gate first was (1e2b65f), the short frame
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
// gate has no part in it. At 8403a87 each dip of two symbols or more lost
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
				chunks := []int{4800}
				if off%4 == 0 {
					chunks = append(chunks, len(air))
				}
				for _, chunk := range chunks {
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

// A frame can be under the gate and be read all the same, and then it is the
// hearing of it that holds the gate, not the level coming back. Here a
// 440-octet BPSK-1/2 frame falls 26 dB for 48 symbols, a second, to 4 dB over
// the floor and 9 under the gate, and in the middle of that is gone altogether
// for twelve: it is heard up to the hole, and again from eight symbols behind
// it, and the gate has to stay open until then. With a bodyHole of 12 one of
// the 24 is delivered.
func TestAFrameHeardUnderTheGateHoldsIt(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide}[:sweep(3)] {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(440, 7)
		frame, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off < 8; off++ {
			rng := rand.New(rand.NewSource(int64(90 + off)))
			f := onCarrier(rng, frame, -30, -200)
			dip := rampLen + (4+10+off)*symLen
			for i := range f[dip : dip+48*symLen] {
				f[dip+i] /= 20
			}
			clear(f[dip+18*symLen : dip+30*symLen])
			air := levelAt(rng, len(f)+4*sampleRate, -60)
			for i, v := range f {
				air[2*sampleRate+off*311+i] += v
			}
			rx := w.NewRx()
			got := feed(rx, air, 4800)
			if len(got) != 1 || !bytes.Equal(got[0], p) || rx.Undecoded() != 0 {
				t.Errorf("%s, from body symbol %d: %d frames delivered and Undecoded %d, want the one sent and 0", prof.name, 10+off, len(got), rx.Undecoded())
			}
		}
	}
}

// A frame that dips and then cannot be decoded is given up once, with the
// carrier still up behind it. Its retry has failed and its hold is gone, so
// the gate closes at the dip after all, and the settled look at the part
// before it reads a header whose frame runs past the end once more. That
// frame has had its look at the whole: reopened for it again, the region
// would be read again in every call while the carrier stays up, which with
// nothing behind the frame is what is counted here: 41 regions offered for 2 s
// of carrier, and 5 with the frame given up once.
func TestAFrameThatFailsBehindADipIsNotReopened(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	frame, err := w.Modulate(payload(440, 7))
	if err != nil {
		t.Fatal(err)
	}
	next := payload(40, 8)
	last, err := w.Modulate(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []int{256, 4800, 60 * sampleRate} {
		rng := rand.New(rand.NewSource(6))
		f := onCarrier(rng, frame, -25, -200)
		dip := rampLen + (4+12)*symLen
		clear(f[dip : dip+10*symLen])
		// The rest of the body keeps its pilots and loses its data to a
		// second dip where no quiet shows: noise at the frame's own level.
		for i, v := range levelAt(rng, 20*symLen, -25) {
			f[dip+24*symLen+i] = v
		}
		air := levelAt(rng, 2*sampleRate, -92)
		air = append(air, f...)
		air = append(air, levelAt(rng, sampleRate, -35)...) // the carrier, over the gate
		air = append(air, onCarrier(rng, last, -25, -200)...)
		air = append(air, levelAt(rng, 2*sampleRate, -92)...)
		rx := w.NewRx()
		got := feed(rx, air, chunk)
		if len(got) != 1 || !bytes.Equal(got[0], next) || rx.Undecoded() != 1 {
			t.Errorf("%d-sample chunks: %d frames delivered and Undecoded %d, want the one behind the lost frame and 1", chunk, len(got), rx.Undecoded())
		}

		alone := append(levelAt(rng, 2*sampleRate, -92), f...)
		alone = append(alone, levelAt(rng, 2*sampleRate, -35)...)
		alone = append(alone, levelAt(rng, 2*sampleRate, -92)...)
		rx = w.NewRx()
		if got := feed(rx, alone, max(chunk, 4800)); len(got) != 0 || rx.Undecoded() != 1 || rx.Bursts() > 6 {
			t.Errorf("%d-sample chunks, a carrier and no frame behind it: %d frames delivered, Undecoded %d and %d regions offered, want 0, 1 and 6 at the most",
				max(chunk, 4800), len(got), rx.Undecoded(), rx.Bursts())
		}
	}
}

// mixedScene is six frames of one profile at chance modes, sizes and levels
// from -35 to -20 dBFS over a chance floor, a chance silence of up to half a
// second behind each. Half of them are whole, a quarter are cut off within
// their first twenty body symbols and a quarter dip for up to 24 symbols.
func mixedScene(t *testing.T, seed int64) (prof *Profile, air []int16, whole, damaged [][]byte) {
	t.Helper()
	rng := rand.New(rand.NewSource(9000 + seed))
	prof = []*Profile{AnyRadio, DataPort, DataPortWide}[rng.Intn(3)]
	base := []float64{-92, -60, -40}[rng.Intn(3)]
	air = levelAt(rng, 2*sampleRate, -92)
	air = append(air, levelAt(rng, sampleRate, base)...)
	for k := 0; k < 6; k++ {
		w, err := NewWaveformProfile([]string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM16-3/4"}[rng.Intn(4)], prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(20+rng.Intn(400), seed*10+int64(k))
		f, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		f = onCarrier(rng, f, -35+15*rng.Float64(), -200)
		switch rng.Intn(4) {
		case 0:
			f = f[:min(len(f), rampLen+(4+rng.Intn(20))*symLen)]
			damaged = append(damaged, p)
		case 1:
			a := rng.Intn(len(f))
			b := min(len(f), a+rng.Intn(24)*symLen)
			d := []float64{0, 0.05, 0.1}[rng.Intn(3)]
			for i := a; i < b; i++ {
				f[i] = int16(float64(f[i]) * d)
			}
			damaged = append(damaged, p)
		default:
			whole = append(whole, p)
		}
		under := levelAt(rng, len(f), base)
		for i := range f {
			under[i] += f[i]
		}
		air = append(air, under...)
		air = append(air, levelAt(rng, rng.Intn(sampleRate/2), []float64{base, base, -92, -45}[rng.Intn(4)])...)
	}
	return prof, append(air, levelAt(rng, 2*sampleRate, base)...), whole, damaged
}

// A whole frame among cut and faded ones is delivered, and nothing is that
// was not sent. While the gate is held for a frame that stopped, the frame
// behind it shares a region with it, and if it is more than 6 dB the quieter
// it is reached only by the descent under that region's level.
//
// Three of these scenes each lost a whole frame to the hold as it was first
// joined to the appointments, where 8403a87 delivered it (2026-12-29, 750
// scenes in 100 ms chunks and in one call). In scene 163 the look stopped at
// the header of the frame that had stopped, read once more, and never got
// under it (waitedFor). In scene 4 the hold bridged the silence behind the
// cut frame up to the next one for good, though the cut one was not heard
// again (holdGate). In scene 677 a frame cut five symbols short decoded, and
// the scan went on at the end it stated, past the start of the next
// (heardTo). The others are the first few of the 750.
func TestWholeFramesAmongDamagedOnesAreDelivered(t *testing.T) {
	for _, seed := range []int64{4, 163, 677, 1, 2, 3, 5, 6}[:sweep(8)] {
		prof, air, whole, damaged := mixedScene(t, seed)
		for _, chunk := range []int{4800, len(air)} {
			if chunk > 4800 && seed != 4 {
				continue // one look over everything loses quiet frames beside loud ones (SPEC 20.9.2)
			}
			w, err := NewWaveformProfile("QPSK-1/2", prof)
			if err != nil {
				t.Fatal(err)
			}
			got := feed(w.NewRx(), air, chunk)
			n := 0
			for _, f := range got {
				same := func(p []byte) bool { return bytes.Equal(p, f) }
				if slices.ContainsFunc(whole, same) {
					n++
				} else if !slices.ContainsFunc(damaged, same) {
					t.Errorf("scene %d on %s, %d-sample chunks: %d octets delivered that were not sent", seed, prof.name, chunk, len(f))
				}
			}
			if n != len(whole) {
				t.Errorf("scene %d on %s, %d-sample chunks: %d of %d whole frames delivered", seed, prof.name, chunk, n, len(whole))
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
// without the header (measured at 8403a87).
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

// The hold ends at the stated end, however well the body was heard: with the
// whole of a frame arrived and silence behind it, holdGate bridges the last
// block of the frame at the most and none of the silence. Quiet of the 50 ms
// between two frames bridged there would put the next station's frame in the
// same look, where one carrier offset is taken for both.
func TestTheHoldEndsAtTheStatedEnd(t *testing.T) {
	const step = 256
	w, err := NewWaveformProfile("BPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	frame, err := w.Modulate(payload(200, 7))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(5))
	air := append(levelAt(rng, 2*sampleRate, -92), onCarrier(rng, frame, -25, -200)...)
	rx := w.NewRx()
	feed(rx, air[:len(air)-2*symLen], 1024)
	if len(rx.appts) != 1 {
		t.Fatalf("%d appointments two symbols before the frame's end, want 1", len(rx.appts))
	}
	for _, v := range append(air[len(air)-2*symLen:], levelAt(rng, sampleRate, -92)...) {
		rx.buf = append(rx.buf, float64(v))
	}
	a := &rx.appts[0]
	on := make([]bool, len(rx.buf)/step)
	rx.holdGate(on, step)
	if a.body.heard < a.body.nsym {
		t.Fatalf("%d of %d symbols heard; the scene shows nothing", a.body.heard, a.body.nsym)
	}
	last := -1
	for i, v := range on {
		if v {
			last = i
		}
	}
	if end := int(a.need-rx.base) / step; last > end || last < end-1 {
		t.Errorf("the gate is held to block %d, and the frame's stated end is in block %d", last, end)
	}
}

// A body that has been unheard for longer than a frame survives is lost, and
// what comes after it does not bring it back, however much audio one call
// reads. Here it is the frame's own body that comes back, 24 symbols later.
// On the air it is whatever follows a cut frame: among sixty of them in one
// call, eight symbols here and there read clear, the gate was held on them
// for up to 41 s, and Undecoded read 77 (2026-12-29).
func TestALostBodyIsNotHeardAgain(t *testing.T) {
	w, err := NewWaveformProfile("BPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	frame, err := w.Modulate(payload(440, 7))
	if err != nil {
		t.Fatal(err)
	}
	const before = 16 // body symbols ahead of the hole
	for _, c := range []struct {
		hole int
		back bool
	}{{12, true}, {24, false}} {
		rng := rand.New(rand.NewSource(5))
		f := append([]int16(nil), frame...)
		hole := rampLen + (4+before)*symLen
		clear(f[hole : hole+c.hole*symLen])
		air := append(levelAt(rng, 2*sampleRate, -60), onCarrier(rng, f, -25, -60)...)
		rx := w.NewRx()
		feed(rx, air[:2*sampleRate+hole-2*symLen], 1024)
		if len(rx.appts) != 1 {
			t.Fatalf("%d appointments ahead of the hole, want 1", len(rx.appts))
		}
		for _, v := range air[2*sampleRate+hole-2*symLen:] {
			rx.buf = append(rx.buf, float64(v))
		}
		a := &rx.appts[0]
		end := rx.holdEnd(a, len(rx.buf))
		if back := end == a.need; back != c.back {
			t.Errorf("a hole of %d symbols, read in one go: %d of %d symbols heard and held to the stated end %v, want %v",
				c.hole, a.body.heard, a.body.nsym, back, c.back)
		}
	}
}

// A frame near the gate whose own ramp and preamble dip under it, and whose body
// has a hole it does not survive, is read as one region and counted once.
func TestADipInThePreambleIsNotWhereTheHeldGateCloses(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	frame, err := w.Modulate(payload(1024, 7))
	if err != nil {
		t.Fatal(err)
	}
	for k := range sweep(16) {
		rng := rand.New(rand.NewSource(int64(40 + k)))
		f := append([]int16(nil), frame...)
		a := rampLen + (4+8+k)*symLen
		clear(f[a : a+12*symLen])
		air := levelAt(rng, len(f)+5*sampleRate, -40)
		for i, v := range onCarrier(rng, f, -25, -200) {
			air[2*sampleRate+k*311+i] += v
		}
		for _, chunk := range []int{4800, len(air)} {
			rx := w.NewRx()
			if got := feed(rx, air, chunk); len(got) != 0 || rx.Undecoded() != 1 {
				t.Errorf("placement %d, %d-sample chunks: %d frames delivered and Undecoded %d, want 0 and 1", k, chunk, len(got), rx.Undecoded())
			}
		}
	}
}

// stationFrame is p on a sender hz off the receiver's carrier, at -27 dBFS.
func stationFrame(t *testing.T, rng *rand.Rand, prof *Profile, mode string, p []byte, hz float64) []int16 {
	t.Helper()
	w, err := NewWaveformProfile(mode, prof)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	f, err := w.Modulate(p)
	if err != nil {
		t.Fatal(err)
	}
	return channel.New(channel.Config{NoNoise: true, Seed: 1, FreqOffsetHz: hz}, sampleRate).Apply(onCarrier(rng, f, -27, -200))
}

// A frame that comes up out of a fade, 14 dB down at its first symbol and at
// its full level from the thirtieth, is delivered. Its header is read while
// the look is short; when the whole of it is there its sync symbol is more
// than 6 dB under the level of the look, and the search refuses it
// (syncCandidates), so it is tried where the header was read (tryKnown).
func TestAFrameWhoseStartCameInAFadeIsDelivered(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide}[:sweep(3)] {
		for k := range sweep(8) {
			rng := rand.New(rand.NewSource(int64(30 + k)))
			p := payload(440, int64(k))
			f := stationFrame(t, rng, prof, "BPSK-1/2", p, 0)
			for i := range min(len(f), 30*symLen) {
				f[i] = int16(float64(f[i]) * math.Pow(10, -14*(1-float64(i)/(30*symLen))/20))
			}
			air := levelAt(rng, 4*sampleRate+k*600+len(f), -60)
			for i, v := range f {
				air[2*sampleRate+k*600+i] += v
			}
			w, _ := NewWaveformProfile("QPSK-1/2", prof)
			rx := w.NewRx()
			if got := feed(rx, air, 4800); len(got) != 1 || !bytes.Equal(got[0], p) || rx.Undecoded() != 0 {
				t.Errorf("%s, placement %d: %d frames delivered and Undecoded %d, want the one sent and 0", prof.name, k, len(got), rx.Undecoded())
			}
		}
	}
}

// A look takes one carrier offset for all the audio in it, and the frame
// whose stated end it was made for may not be the one it takes it from. A
// frame 20 Hz off with another station's on frequency 2 to 50 ms behind it is
// delivered all the same, because its header look had the offset (tryKnown).
// Before that, in 80 pairs, 34 of the first frames were delivered in 100 ms
// periods and none in periods of a second; the second always was.
func TestTheNextStationsOffsetDoesNotCostTheFrameBeforeIt(t *testing.T) {
	for _, gap := range []int{2, 12, 50} {
		for k := range sweep(6) {
			rng := rand.New(rand.NewSource(int64(900 + k)))
			first, second := payload(476, int64(k)), payload(489, int64(100+k))
			air := levelAt(rng, 2*sampleRate+k*311, -92)
			air = append(air, stationFrame(t, rng, AnyRadio, "QPSK-1/2", first, -20)...)
			air = append(air, levelAt(rng, gap*48, -92)...)
			air = append(air, stationFrame(t, rng, AnyRadio, "BPSK-1/2", second, 0)...)
			air = append(air, levelAt(rng, 2*sampleRate, -92)...)
			w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
			for _, chunk := range []int{4800, sampleRate} {
				rx := w.NewRx()
				got := feed(rx, air, chunk)
				if len(got) != 2 || !bytes.Equal(got[0], first) || !bytes.Equal(got[1], second) || rx.Undecoded() != 0 {
					t.Errorf("%d ms apart, placement %d, %d-sample chunks: %d frames delivered and Undecoded %d, want both and 0",
						gap, k, chunk, len(got), rx.Undecoded())
				}
			}
		}
	}
}

// When the frame the gate was held for has failed, the gate closes where that
// frame stopped after all, and the whole frame of another station 50 ms behind
// it, on another carrier offset, is looked at by itself and delivered.
//
// Two ways it was lost. Behind a frame that stopped seven symbols short, held
// to its stated end, it was consumed with the region whenever one call brought
// both (consumeRegion). Behind one that stopped early it began inside the hold,
// the looks at the two together took the offset of the first, and the scan's
// marker was past it when the hold ran out (scanAfresh). There the look that
// ended the first frame's region did not find its header again either, and the
// frame, read by the looks before, went uncounted (passAppointments). In one
// call it still does: the only look at it takes the second station's offset
// and never reads its header, so that case is run in short periods.
func TestAFrameBehindAHeldOneThatFailedIsLookedAtAlone(t *testing.T) {
	for _, c := range []struct {
		prof            *Profile
		cutMode, mode   string
		cutLen, n, kept int // octets of the two, and body symbols the first one sent
		cutHz, hz       float64
		chunks          []int
	}{
		{DataPortWide, "QAM16-3/4", "QPSK-3/4", 715, 57, 19, -20, 15, []int{4800, 10 * sampleRate}},
		{DataPort, "QPSK-3/4", "QPSK-3/4", 775, 493, 6, 0, -20, []int{256, 4800}},
	} {
		for k := range sweep(8) {
			rng := rand.New(rand.NewSource(int64(70 + k)))
			cut := stationFrame(t, rng, c.prof, c.cutMode, payload(c.cutLen, 1), c.cutHz)
			want := payload(c.n, int64(k))
			air := levelAt(rng, 2*sampleRate+k*311, -92)
			air = append(air, cut[:rampLen+(4+c.kept)*symLen]...)
			air = append(air, levelAt(rng, 50*48, -92)...)
			air = append(air, stationFrame(t, rng, c.prof, c.mode, want, c.hz)...)
			air = append(air, levelAt(rng, 2*sampleRate, -92)...)
			w, _ := NewWaveformProfile("QPSK-1/2", c.prof)
			for _, chunk := range c.chunks {
				rx := w.NewRx()
				got := feed(rx, air, chunk)
				if len(got) != 1 || !bytes.Equal(got[0], want) || rx.Undecoded() != 1 {
					t.Errorf("%s, first frame %d symbols long, placement %d, %d-sample chunks: %d frames delivered and Undecoded %d, want the whole one and 1",
						c.prof.name, c.kept, k, chunk, len(got), rx.Undecoded())
				}
			}
		}
	}
}

// Two frames that stopped, the second 4.5 dB the louder, are two undecodable
// frames also when one look holds both. The first is noted for reopening at
// the region's level and met again in the stretch under the second (the two
// lines overlap, see underLevelFraction), which counted it as cut besides:
// Undecoded 3.
func TestACutFrameIsCountedOnceUnderALouderOne(t *testing.T) {
	for k := range sweep(4) {
		rng := rand.New(rand.NewSource(int64(20 + k)))
		air := levelAt(rng, 2*sampleRate+k*311, -92)
		for i, db := range []float64{-24.5, -20} {
			f := stationFrame(t, rng, DataPort, "QPSK-1/2", payload(819, int64(i)), 0)
			air = append(air, onCarrier(rng, f[:rampLen+(4+16)*symLen], db, -200)...)
			air = append(air, levelAt(rng, 12*48, -92)...)
		}
		air = append(air, levelAt(rng, 2*sampleRate, -92)...)
		w, _ := NewWaveformProfile("QPSK-1/2", DataPort)
		for _, chunk := range []int{4800, len(air)} {
			rx := w.NewRx()
			if got := feed(rx, air, chunk); len(got) != 0 || rx.Undecoded() != 2 {
				t.Errorf("placement %d, %d-sample chunks: %d frames delivered and Undecoded %d, want 0 and 2", k, chunk, len(got), rx.Undecoded())
			}
		}
	}
}

// A frame that stopped two symbols into its body, first met by a look that
// already held the quiet behind it, does not take the next station's frame
// with it. That frame is 50 ms behind, on another offset, and begins inside
// the hold: until the hold runs out every look takes the stopped frame's offset
// and does not find it. Then the gate has to close at the quiet, though one
// buried symbol allowed for and one clear by chance put the point the body was
// last heard at behind it (holdGate; 3 of these 16 were lost), and the scan has
// to start afresh there (scanAfresh; the same 3).
func TestAFrameBehindAHeldOneIsFoundWhenTheHoldRunsOut(t *testing.T) {
	for k := range sweep(16) {
		rng := rand.New(rand.NewSource(int64(70 + k)))
		first, want := payload(76, 3), payload(493, int64(k))
		air := levelAt(rng, 2*sampleRate+k*300, -92)
		air = append(air, stationFrame(t, rng, DataPort, "BPSK-1/2", first, 15)...)
		air = append(air, levelAt(rng, 5*48, -92)...)
		air = append(air, stationFrame(t, rng, DataPort, "QPSK-3/4", payload(775, 1), 0)[:rampLen+(4+2)*symLen]...)
		air = append(air, levelAt(rng, 50*48, -92)...)
		slow := channel.New(channel.Config{NoNoise: true, Seed: 1, ClockPPM: -1000}, sampleRate)
		air = append(air, slow.Apply(stationFrame(t, rng, DataPort, "QPSK-3/4", want, -20))...)
		air = append(air, levelAt(rng, 2*sampleRate, -92)...)
		w, _ := NewWaveformProfile("QPSK-1/2", DataPort)
		rx := w.NewRx()
		if got := feed(rx, air, 4800); len(got) != 2 || !bytes.Equal(got[0], first) || !bytes.Equal(got[1], want) || rx.Undecoded() != 1 {
			t.Errorf("placement %d: %d frames delivered and Undecoded %d, want the two whole ones and 1", k, len(got), rx.Undecoded())
		}
	}
}

// Undecoded never reads more than the frames that were lost, however the
// looks fall. In these scenes one look counted a frame and another came to it
// again: the region was reopened for a cut frame behind it, or a quieter frame
// ahead of it decoded in the same look (takeBack). Over 1800 mixes, each sliced
// three ways, it was over in 126 cells at 8403a87 and is in none.
func TestALostFrameIsCountedOnceHoweverManyLooksComeToIt(t *testing.T) {
	for _, seed := range []int64{54, 628, 664, 734}[:sweep(4)] {
		prof, air, whole, damaged := mixedScene(t, seed)
		for _, chunk := range []int{4800, len(air)} {
			w, err := NewWaveformProfile("QPSK-1/2", prof)
			if err != nil {
				t.Fatal(err)
			}
			rx := w.NewRx()
			got := feed(rx, air, chunk)
			if lost := len(whole) + len(damaged) - len(got); rx.Undecoded() > lost {
				t.Errorf("scene %d on %s, %d-sample chunks: Undecoded %d and %d frames lost", seed, prof.name, chunk, rx.Undecoded(), lost)
			}
		}
	}
}

// The frame of a header alone is not tried where the header was read: its
// body was not heard, and a demodulation of the length it states, up to 52 s,
// would find nothing. The retry of a dead header costs what a search costs.
// Here the hiss that follows the header is 15 dB over it, so that the search at
// its stated end refuses it and only that rule keeps it from being tried.
func TestAHeaderAloneIsNotTriedWhereItWasRead(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		frame, err := w.Modulate(payload(440, 1))
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewSource(5))
		air := levelAt(rng, 2*sampleRate, -92)
		air = append(air, onCarrier(rng, frame[:rampLen+(4+4)*symLen], -35, -200)...)
		air = append(air, levelAt(rng, len(frame)+3*sampleRate, -20)...)
		rx := w.NewRx()
		stood, known := false, 0
		for i := 0; i < len(air); i += 4800 {
			rx.Process(air[i:min(len(air), i+4800)])
			stood = stood || len(rx.appts) > 0
			known += len(rx.lookKnown)
		}
		if !stood || known != 0 {
			t.Errorf("%s: an appointment stood: %v; frames tried where their header was read: %d, want one and none", prof.name, stood, known)
		}
	}
}

// stationMix is five frames of one profile, each of a station of its own: at
// chance modes, sizes and levels, up to 20 Hz off and up to 1800 ppm fast or
// slow, 2 to 300 ms apart. About half are whole, the others cut off within
// thirty body symbols or dipped for 2 to 15.
func stationMix(t *testing.T, seed int64) (prof *Profile, air []int16, whole, damaged [][]byte) {
	t.Helper()
	rng := rand.New(rand.NewSource(77000 + seed))
	prof = []*Profile{AnyRadio, DataPort, DataPortWide}[rng.Intn(3)]
	base := []float64{-92, -60, -40}[rng.Intn(3)]
	air = levelAt(rng, 2*sampleRate, -92)
	air = append(air, levelAt(rng, sampleRate, base)...)
	for k := range 5 {
		w, err := NewWaveformProfile([]string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM16-3/4", "QPSK-3/4"}[rng.Intn(5)], prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(20+rng.Intn(900), seed*10+int64(k))
		f, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		nsym := (len(f)-2*rampLen)/symLen - 4
		f = onCarrier(rng, f, -35+15*rng.Float64(), -200)
		kind := rng.Intn(4)
		switch kind {
		case 0:
			f = f[:min(len(f), rampLen+(4+rng.Intn(30))*symLen)]
		case 1:
			a := rampLen + (4+rng.Intn(max(1, nsym)))*symLen
			b := min(len(f), a+(2+rng.Intn(14))*symLen)
			d := []float64{0, 0.03, 0.1}[rng.Intn(3)]
			for i := a; i < b; i++ {
				f[i] = int16(float64(f[i]) * d)
			}
		}
		f = channel.New(channel.Config{NoNoise: true, Seed: 1,
			ClockPPM:     []float64{0, 1800, -1800, 600, -1000}[rng.Intn(5)],
			FreqOffsetHz: []float64{0, 0, 15, -20}[rng.Intn(4)]}, sampleRate).Apply(f)
		under := levelAt(rng, len(f), base)
		for i := range f {
			under[i] += f[i]
		}
		air = append(air, under...)
		if kind >= 2 {
			whole = append(whole, p)
		} else {
			damaged = append(damaged, p)
		}
		gap := []int{2, 5, 12, 22, 50, 50, 300}[rng.Intn(7)] * sampleRate / 1000
		air = append(air, levelAt(rng, gap, []float64{base, base, -92}[rng.Intn(3)])...)
	}
	return prof, append(air, levelAt(rng, 2*sampleRate, base)...), whole, damaged
}

// Scenes of several stations that each lose a whole frame, or miscount a lost
// one, when one rule of the receiver is taken out; which is named beside it.
// They are picked out of 900 such mixes (2026-12-29), where in 100 ms chunks
// 2209 of the 2281 whole frames are delivered, and at 8403a87 2061. undecoded
// is what the receiver counted then, never more than the frames lost.
func TestStationsCloseTogetherAreHeardAndCounted(t *testing.T) {
	const oneCall = 0
	scenes := []struct {
		seed      int64
		chunk     int
		undecoded int
		rule      string
	}{
		{212, 4800, 1, "a known frame is tried when no start is found behind it (decodeBurst)"},
		{280, 4800, 1, "a known frame is tried where its header was read (tryKnown)"},
		{352, 4800, 1, "a look passes over the header of a frame it waits for (waitedFor)"},
		{505, 1067, 1, "a known frame may still want its last window (demodKnown)"},
		{779, 4800, 1, "the scan starts afresh where a region ended (scanAfresh)"},
		{162, 4800, 1, "a frame passed by a settled look without a verdict is counted (passAppointments)"},
		{576, oneCall, 1, "a frame noted for reopening has had its look's verdict (decodeSpan)"},
		{700, oneCall, 2, "a frame the scan has not passed is not counted yet (takeBack in consumeRegion)"},
	}
	for _, c := range scenes[:sweep(len(scenes))] {
		prof, air, whole, damaged := stationMix(t, c.seed)
		w, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		chunk := c.chunk
		if chunk == oneCall {
			chunk = len(air)
		}
		rx := w.NewRx()
		n, lost := 0, len(whole)+len(damaged)
		for _, f := range feed(rx, air, chunk) {
			same := func(p []byte) bool { return bytes.Equal(p, f) }
			if slices.ContainsFunc(whole, same) {
				n++
			} else if !slices.ContainsFunc(damaged, same) {
				t.Errorf("scene %d: %d octets delivered that were not sent", c.seed, len(f))
			}
			lost--
		}
		if n != len(whole) || rx.Undecoded() != c.undecoded || rx.Undecoded() > lost {
			t.Errorf("scene %d on %s, %d-sample chunks: %d of %d whole frames delivered, %d of all lost and Undecoded %d, want every whole one and %d; %s",
				c.seed, prof.name, chunk, n, len(whole), lost, rx.Undecoded(), c.undecoded, c.rule)
		}
	}
}
