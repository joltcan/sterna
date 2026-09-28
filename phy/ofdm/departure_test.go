package ofdm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// The symmetric gate (see departureRatio), from nothing but the modulator and
// Gaussian noise at the levels birch's recording of 2026-09-28 (idkeyup,
// m2g-1) measured after the receive highpass, in 20 ms windows: hiss at -30
// dBFS, the caller's quieted carrier at -61, its frames at -52, the radio's
// receive mute at -92. levelAt and onCarrier are floorfall_test.go's.

// quietedKeyup is one keyup as a station with its squelch open hears it:
// the far carrier quieting its hiss for lead ms, the frames over that carrier
// 50 ms apart (InterFrameGap), the carrier for tail ms more, then the radio's
// receive mute as the carrier drops, then the hiss again. It returns the audio
// and where each frame ends in it.
func quietedKeyup(rng *rand.Rand, frames [][]int16, hiss, carrier, frame, mute float64, lead, tail int) ([]int16, []int) {
	ms := func(n int) int { return n * sampleRate / 1000 }
	var air []int16
	var ends []int
	air = append(air, levelAt(rng, ms(lead), carrier)...)
	for i, f := range frames {
		if i > 0 {
			air = append(air, levelAt(rng, ms(50), carrier)...)
		}
		air = append(air, onCarrier(rng, f, frame, carrier)...)
		ends = append(ends, len(air))
	}
	air = append(air, levelAt(rng, ms(tail), carrier)...)
	air = append(air, levelAt(rng, ms(900), mute)...)
	air = append(air, levelAt(rng, sampleRate, hiss)...)
	return air, ends
}

// idAndConnect is the caller's first keyup since 2381a42: its station ID and
// its CONNECT, 23 bytes each, at the calling rung.
func idAndConnect(t *testing.T) (*Waveform, [][]byte, [][]int16) {
	t.Helper()
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23)}
	var pcm [][]int16
	for _, p := range want {
		f, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		pcm = append(pcm, f)
	}
	return w, want, pcm
}

// hearFirstKeyup feeds a receiver hiss until its floor has been learned from
// it, then the keyup, in capture-sized chunks with the grid moved by shift,
// and reports every frame delivered and the sample count at which each came
// out.
func hearFirstKeyup(t *testing.T, w *Waveform, rng *rand.Rand, hiss float64, air []int16, shift int) (*Rx, [][]byte, []int) {
	t.Helper()
	const chunk = 4800
	rx := w.NewRx()
	idle := levelAt(rng, 3*sampleRate+shift, hiss)
	if got := feed(rx, idle, chunk); len(got) != 0 {
		t.Fatalf("the hiss decoded as %d frames", len(got))
	}
	if f, _ := rx.Floor(); math.Abs(20*math.Log10(f)-hiss) > 6 {
		t.Fatalf("the floor learned from %.0f dBFS hiss is %.1f dBFS: this test is not starting where the recording did", hiss, 20*math.Log10(f))
	}
	var got [][]byte
	var at []int
	for i := 0; i < len(air); i += chunk {
		e := min(i+chunk, len(air))
		for _, f := range rx.Process(air[i:e]) {
			got = append(got, f)
			at = append(at, e)
		}
	}
	return rx, got, at
}

// wantInOrderAndPrompt checks that got is want, once each and in order, and
// that each frame came out within two capture chunks of its end.
func wantInOrderAndPrompt(t *testing.T, what string, rx *Rx, want, got [][]byte, at, ends []int) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = bytes.Equal(got[i], want[i])
	}
	if !ok {
		f, _ := rx.Floor()
		t.Errorf("%s: delivered %d frames (bursts %d, floor %.1f dBFS), want the %d sent, once each and in order",
			what, len(got), rx.Bursts(), 20*math.Log10(f), len(want))
		return
	}
	for i := range want {
		if late := at[i] - ends[i]; late > 2*4800 {
			t.Errorf("%s: frame %d delivered %.2f s after it ended, want within two chunks", what, i, float64(late)/sampleRate)
		}
	}
}

// The first keyup a station hears after idling in open-squelch hiss must be
// decoded, though it arrives far under the floor the hiss taught it.
//
// Shaped on birch's capture of 2026-09-28 (idkeyup/m2g-1, Digirig, squelch
// open): hiss at -30 dBFS, the caller's carrier quieting it to -61 about
// 430 ms before its ID and CONNECT at -52, the carrier to 230 ms past them,
// then the receive mute at -92 and the hiss again. The floor learned from
// the hiss put the threshold over 30 dB above the frames, and it fell only
// 6 dB a call while they arrived: live and in the decode of the whole
// recording the keyup was not heard, and the call went through only on the
// CONNECT retried five seconds later. Measured before the fix: both frames
// lost at all ten alignments.
func TestTheFirstKeyupHeardOverHissIsDecoded(t *testing.T) {
	w, want, frames := idAndConnect(t)
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 1)))
		air, ends := quietedKeyup(rng, frames, -30, -61, -52, -92, 430, 230)
		rx, got, at := hearFirstKeyup(t, w, rng, -30, air, a*480)
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// At the other end of the same link the far modulation arrives LEVEL with the
// hiss, above the departure band. Shaped on alder's captures (AIOC, squelch
// open): hiss at -36 dBFS, carrier at -55, modulation at -36. These frames
// were gated before the symmetric gate only because the floor had fallen
// onto the carrier during the lead, and they must still be — which is why
// the floor goes on learning from departures (see departureRatio).
func TestAKeyupModulatedAtTheHissLevelIsStillDecoded(t *testing.T) {
	w, want, frames := idAndConnect(t)
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 11)))
		air, ends := quietedKeyup(rng, frames, -36, -55, -36, -88, 500, 200)
		rx, got, at := hearFirstKeyup(t, w, rng, -36, air, a*480)
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// A frame between the departure band and the threshold must not be consumed
// while the floor is still falling towards it: frames 6 dB under -30 dBFS
// hiss, over a -60 carrier, 200 ms after it quieted the hiss. With the band
// alone — its blocks gated, nothing between it and the threshold — the ID
// was lost at eight alignments of ten, and at three the CONNECT, which the
// old gate delivered. Before the fix the ID was lost at every alignment here
// and the CONNECT at one of ten.
func TestAFrameBetweenTheBandAndTheThresholdIsDecoded(t *testing.T) {
	w, want, frames := idAndConnect(t)
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 1)))
		air, ends := quietedKeyup(rng, frames, -30, -60, -36, -91, 200, 200)
		rx, got, at := hearFirstKeyup(t, w, rng, -30, air, a*480)
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// A radio that does not mute when the far carrier drops goes straight from
// the quieted carrier back to its hiss. Nothing then takes the floor under
// the carrier as a mute does, and before the symmetric gate the floor stayed
// on the carrier, where frames 9 dB over it never cleared the threshold: not
// one of these keyups was delivered, first or later. The opening is held
// while a departure is in the window, and the carrier in front of the hiss
// stays in it, so every keyup is heard.
func TestARadioThatDoesNotMuteKeepsHearingKeyups(t *testing.T) {
	w, _, frames := idAndConnect(t)
	const chunk = 4800
	ms := func(n int) int { return n * sampleRate / 1000 }
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 31)))
		air := levelAt(rng, 3*sampleRate+a*480, -30)
		var ends []int
		var want [][]byte
		for k := 0; k < 3; k++ {
			air = append(air, levelAt(rng, ms(430), -61)...)
			for i, f := range frames {
				if i > 0 {
					air = append(air, levelAt(rng, ms(50), -61)...)
				}
				air = append(air, onCarrier(rng, f, -52, -61)...)
				ends = append(ends, len(air))
			}
			want = append(want, bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23))
			air = append(air, levelAt(rng, ms(230), -61)...)
			air = append(air, levelAt(rng, 3*sampleRate, -30)...) // no mute
		}
		rx := w.NewRx()
		var got [][]byte
		var at []int
		for i := 0; i < len(air); i += chunk {
			e := min(i+chunk, len(air))
			for _, f := range rx.Process(air[i:e]) {
				got = append(got, f)
				at = append(at, e)
			}
		}
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// A squelch closed mid-run: the hiss gives way to the radio's own noise at
// -92 dBFS for good, and a keyup follows 0.3, 1 or 2 s after the close, then
// another two seconds later. The silence is not a departure — it lies under
// departureSilence — so the floor falls onto it as it always did and the band
// closes behind it; but while the floor is still on its way down, the line
// the band is measured from stays where the hiss put it (see followIdle), so
// a keyup that arrives before the floor has got there is a departure.
// Measured before the fix: a keyup 0.3 s after the close lost both its frames
// at every alignment, and one a second after it lost a frame at two
// alignments of ten — as it still did with the symmetric gate while that
// line followed the floor down.
func TestASquelchClosedMidRunIsFollowed(t *testing.T) {
	w, _, frames := idAndConnect(t)
	const chunk = 4800
	ms := func(n int) int { return n * sampleRate / 1000 }
	for _, after := range []int{300, 1000, 2000} {
		for a := 0; a < sweep(10); a++ {
			rng := rand.New(rand.NewSource(int64(1000*a + 7)))
			air := levelAt(rng, 3*sampleRate+a*480, -30)
			air = append(air, levelAt(rng, ms(after), -92)...) // the squelch closes
			var ends []int
			var want [][]byte
			for k := 0; k < 2; k++ {
				air = append(air, levelAt(rng, ms(400), -57)...)
				for i, f := range frames {
					if i > 0 {
						air = append(air, levelAt(rng, ms(50), -57)...)
					}
					air = append(air, onCarrier(rng, f, -51, -57)...)
					ends = append(ends, len(air))
				}
				want = append(want, bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23))
				air = append(air, levelAt(rng, ms(200), -57)...)
				air = append(air, levelAt(rng, ms(2000), -92)...)
			}
			rx := w.NewRx()
			var got [][]byte
			var at []int
			for i := 0; i < len(air); i += chunk {
				e := min(i+chunk, len(air))
				for _, f := range rx.Process(air[i:e]) {
					got = append(got, f)
					at = append(at, e)
				}
			}
			wantInOrderAndPrompt(t, fmt.Sprintf("%d ms after the close, chunk grid moved %d samples", after, a*480), rx, want, got, at, ends)
			if f, _ := rx.Floor(); 20*math.Log10(f) > -85 {
				t.Errorf("%d ms after the close, chunk grid moved %d samples: the floor ended at %.1f dBFS, not on the closed squelch's -92", after, a*480, 20*math.Log10(f))
			}
		}
	}
}

// A squelch that closes onto exact digital silence — an interface that
// delivers zeros rather than its own noise — leaves the floor nothing to
// learn from: zeros are not a measurement (floorObsMin), so the floor holds
// where the hiss put it. The first keyup over that silence is a departure
// from the hiss, and during it the floor falls onto its carrier. The line
// the band is measured from must not follow it there once the keyup has gone
// (see followIdle): the next keyup's carrier would be level with it, its
// frames 6 dB over the carrier and 7 dB under the threshold. Measured before
// that hold: the old gate delivered one frame of these forty, and the
// symmetric gate delivered the first keyup and lost all or part of the second
// at every alignment.
func TestAKeyupAfterTheSquelchClosedOntoZerosIsDecoded(t *testing.T) {
	w, _, frames := idAndConnect(t)
	const chunk = 4800
	ms := func(n int) int { return n * sampleRate / 1000 }
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 41)))
		air := levelAt(rng, 3*sampleRate+a*480, -30)
		air = append(air, make([]int16, ms(1000))...) // the squelch closes
		var ends []int
		var want [][]byte
		for k := 0; k < 2; k++ {
			air = append(air, levelAt(rng, ms(400), -57)...)
			for i, f := range frames {
				if i > 0 {
					air = append(air, levelAt(rng, ms(50), -57)...)
				}
				air = append(air, onCarrier(rng, f, -51, -57)...)
				ends = append(ends, len(air))
			}
			want = append(want, bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23))
			air = append(air, levelAt(rng, ms(200), -57)...)
			air = append(air, make([]int16, ms(2000))...)
		}
		rx := w.NewRx()
		var got [][]byte
		var at []int
		for i := 0; i < len(air); i += chunk {
			e := min(i+chunk, len(air))
			for _, f := range rx.Process(air[i:e]) {
				got = append(got, f)
				at = append(at, e)
			}
		}
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// A radio whose receive mute, as the far carrier drops, sits under what the
// floor can measure: -100 dBFS, below floorObsMin. The floor fell onto the
// carrier during the keyup, the mute is no measurement to take it lower, and
// the hiss after it is louder than the threshold, so the floor stays on the
// carrier; every later keyup then arrives level with it, its frames 9 dB over
// the carrier and 4 under the threshold. The mute is the chain's own silence,
// so the line the band is measured from holds at the hiss through it (see
// followIdle) and each later carrier is a departure again. Measured before
// the fix: 17 of these 60 frames delivered. With the symmetric gate while
// that line followed the floor down: 31, the first keyup at every alignment
// but at some alignments not the later frames the old gate had delivered.
func TestKeyupsAfterAMuteUnderTheMeasurableFloorAreDecoded(t *testing.T) {
	w, _, frames := idAndConnect(t)
	const chunk = 4800
	ms := func(n int) int { return n * sampleRate / 1000 }
	for a := 0; a < sweep(10); a++ {
		rng := rand.New(rand.NewSource(int64(a + 51)))
		air := levelAt(rng, 3*sampleRate+a*480, -30)
		var ends []int
		var want [][]byte
		for k := 0; k < 3; k++ {
			air = append(air, levelAt(rng, ms(430), -61)...)
			for i, f := range frames {
				if i > 0 {
					air = append(air, levelAt(rng, ms(50), -61)...)
				}
				air = append(air, onCarrier(rng, f, -52, -61)...)
				ends = append(ends, len(air))
			}
			want = append(want, bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23))
			air = append(air, levelAt(rng, ms(230), -61)...)
			air = append(air, levelAt(rng, ms(800), -100)...) // the mute
			air = append(air, levelAt(rng, 3*sampleRate, -30)...)
		}
		rx := w.NewRx()
		var got [][]byte
		var at []int
		for i := 0; i < len(air); i += chunk {
			e := min(i+chunk, len(air))
			for _, f := range rx.Process(air[i:e]) {
				got = append(got, f)
				at = append(at, e)
			}
		}
		wantInOrderAndPrompt(t, fmt.Sprintf("chunk grid moved %d samples", a*480), rx, want, got, at, ends)
	}
}

// The same on the captures themselves: birch on 2026-09-28 (idkeyup, runs
// m2g-1 and m2g-2; Digirig, squelch open, alder calling). Each fixture is
// 6.0-10.6 s of birch's capture, and each holds the caller's first keyup, its
// ID and CONNECT together, heard over hiss at -30 dBFS:
//
//   - m2g-1: the carrier quieting the hiss to -61 from 8.15, the ID and
//     CONNECT at -52 from 8.58 to 9.25, the carrier to 9.48, a receive
//     transient and the radio's mute at -92 to 10.34, then the hiss again.
//   - m2g-2: the carrier at -60 from 7.9, the ID and CONNECT at -52 from 8.32
//     to 8.99, the carrier to 9.2, the mute at -92 to 10.1, then the hiss.
//
// Live, and in the decode of each whole recording before the fix, nothing
// was delivered from either keyup; each call went through on the CONNECT
// retried five seconds later (14.3 and 13.9 s).
func TestTheFirstKeyupOverHissOnAir(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		want map[string]string // SHA-256 prefixes of the payloads
		by   float64           // capture seconds: the keyup's end and two chunks
	}{
		{"../../debug/ofdm-first-keyup-over-hiss-20260928.wav",
			map[string]string{"3ba0eeadc9e5": "ID", "eec149211c63": "CONNECT"}, 9.45},
		{"../../debug/ofdm-first-keyup-over-hiss-2-20260928.wav",
			map[string]string{"553ae53ae2d7": "ID", "bc8530b19704": "CONNECT"}, 9.2},
	} {
		pcm, err := readWAVForTest(c.path)
		if err != nil {
			t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", c.path, err)
		}
		if len(pcm) != 46*4800 {
			t.Fatalf("%s holds %d samples, want %d", c.path, len(pcm), 46*4800)
		}
		for _, shift := range []int{0, 1200, 2400, 3600}[:sweep(4)] {
			rx := w.NewRx()
			delivered := map[string]float64{}
			for i := 0; i < len(pcm); {
				e := min(i+4800, len(pcm))
				if i == 0 && shift > 0 {
					e = shift
				}
				for _, f := range rx.Process(pcm[i:e]) {
					sum := sha256.Sum256(f)
					h := hex.EncodeToString(sum[:6])
					if _, ok := c.want[h]; !ok {
						t.Fatalf("%s, grid moved %d: delivered an unexpected %d-byte frame (sha256 %s...)", c.path, shift, len(f), h)
					}
					if _, dup := delivered[h]; dup {
						t.Fatalf("%s, grid moved %d: delivered the %s twice", c.path, shift, c.want[h])
					}
					delivered[h] = 6.0 + float64(e)/sampleRate
				}
				i = e
			}
			for h, name := range c.want {
				at, ok := delivered[h]
				switch {
				case !ok:
					f, _ := rx.Floor()
					t.Errorf("%s, grid moved %d: the %s was not delivered (bursts %d, floor %.1f dBFS)", c.path, shift, name, rx.Bursts(), 20*math.Log10(f))
				case at > c.by:
					t.Errorf("%s, grid moved %d: the %s came out at %.2f s, want by %.2f", c.path, shift, name, at, c.by)
				}
			}
		}
	}
}
