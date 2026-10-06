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

// A floor carried across Reset has missed what our own transmission left on
// the channel. With the squelch open it was learned from hiss, and the audio
// that would have brought it down — the radio's receive mute while we were
// keyed — is exactly what the capture loop drops. The fall cap then held it
// to 6 dB a call, and in quiet the tracker runs only every second 100 ms
// chunk: 30 dB/s, against hiss that sits 27-61 dB above the keyed floor, the
// mute and the quieted carrier that follow it.

// levelAt is Gaussian noise at a level in dBFS: hiss, a quieted carrier, a
// radio's keyed floor or its receive mute, at the figures the recording
// measured after the receive highpass. Seeded by the caller, so a failure
// reproduces.
func levelAt(rng *rand.Rand, n int, dbfs float64) []int16 {
	sd := 32768 * math.Pow(10, dbfs/20)
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(math.Round(rng.NormFloat64() * sd))
	}
	return out
}

// onCarrier lays a modulated frame over a quieted carrier's residual noise,
// scaled so the frame alone measures dbfs.
func onCarrier(rng *rand.Rand, frame []int16, dbfs, carrier float64) []int16 {
	var acc float64
	for _, s := range frame {
		acc += float64(s) * float64(s)
	}
	g := 32768 * math.Pow(10, dbfs/20) / math.Sqrt(acc/float64(len(frame)))
	out := levelAt(rng, len(frame), carrier)
	for i, s := range frame {
		out[i] += int16(math.Round(g * float64(s)))
	}
	return out
}

// A reply to this station's own transmission must be gated even when the
// floor was learned from hiss before it keyed.
//
// On the air (2026-09-26, run g2m, the caller's first CONNACK) the caller's
// receiver started into open-squelch hiss at -30 dBFS and learned its floor
// there, -32.7. It then keyed twice. The live loop never offers what it
// dequeues while keyed, and Reset keeps the floor, so the receiver resumed at
// 9.4 s gating against hiss that was no longer there: its own keyed floor at
// -83 dBFS, 0.1 s of -91 as the radio came back to receive, then the far
// station's quieted carrier at -57 and its CONNACK at -51, starting 0.68 s
// after the resume. The floor walked down -38.7, -44.8, -50.8 and reached
// -62.8 only after the sync had gone; the few blocks that cleared the
// threshold then made a run too short to be a frame and were consumed, the
// rest was released as quiet, and the burst counter never moved — the
// station logged gate_floor -44.8 dBFS, bursts 0, and the call cost a retry.
// The decode of the whole recording, which hears the mute, delivered the
// CONNACK at 10.4 s.
//
// Two shapes: the recorded one, and a prompter reply — the far carrier up
// 20 ms into our mute and the frame 0.5 s later — where the carrier is most
// of the first window the tracker sees and only a few blocks of mute lie
// under it. Measured before the fix: lost at all ten alignments of both.
// Letting the floor fall at once only when most of the window lay below the
// cap still lost the second at nine of ten.
func TestAReplyAfterOurOwnTransmissionIsGatedThoughTheFloorCameFromHiss(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0x3c}, 24) // a CONNACK's size: 313 ms at this rung
	frame, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	const chunk = 4800
	ms := func(n int) int { return n * sampleRate / 1000 }
	for _, shape := range []struct {
		name          string
		keyed, mute   int // ms of our own keyed floor, then of receive mute
		carrierBefore int // ms of far carrier before the frame
	}{
		{"as recorded", 420, 100, 100},
		{"a prompter reply", 0, 20, 500},
	} {
		for a := 0; a < sweep(10); a++ {
			what := fmt.Sprintf("%s, chunk grid moved %d samples", shape.name, a*480)
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			if got := feed(rx, levelAt(rng, 3*sampleRate, -30), chunk); len(got) != 0 {
				t.Fatalf("the hiss decoded as %d frames", len(got))
			}
			if f, _ := rx.Floor(); 20*math.Log10(f) > -30 || 20*math.Log10(f) < -36 {
				t.Fatalf("the floor learned from -30 dBFS hiss is %.1f dBFS: this test is not starting where the recording did", 20*math.Log10(f))
			}
			rx.Reset() // our transmission: what was dequeued while keyed is gone

			var air []int16
			air = append(air, levelAt(rng, ms(shape.keyed)+a*480, -83)...)
			air = append(air, levelAt(rng, ms(shape.mute), -91)...)
			air = append(air, levelAt(rng, ms(shape.carrierBefore), -57)...)
			air = append(air, onCarrier(rng, frame, -51, -57)...)
			end := len(air)
			air = append(air, levelAt(rng, sampleRate, -57)...)

			var got [][]byte
			at := -1
			for i := 0; i < len(air); i += chunk {
				out := rx.Process(air[i:min(i+chunk, len(air))])
				if len(out) > 0 && at < 0 {
					at = min(i+chunk, len(air))
				}
				got = append(got, out...)
			}
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				f, _ := rx.Floor()
				t.Errorf("%s: delivered %d frames (bursts %d, floor %.1f dBFS), want the one sent",
					what, len(got), rx.Bursts(), 20*math.Log10(f))
				continue
			}
			if late := at - end; late > 2*chunk {
				t.Errorf("%s: delivered %.2f s after the frame ended, want within two chunks", what, float64(late)/sampleRate)
			}
		}
	}
}

// The exception to the fall cap, one call at a time: the first look after a
// Reset is believed outright, only the first, and it still cannot learn a
// dropout.
func TestTheFirstLookAfterResetIsBelievedOnce(t *testing.T) {
	window := func(quiet int, level float64) []float64 {
		b := make([]float64, 45)
		for i := range b {
			b[i] = 341.0
			if i < quiet {
				b[i] = level
			}
		}
		return b // sorted, as trackFloor receives it
	}

	r := newReceiver(AnyRadio)
	r.learned, r.floor = true, 300.0
	r.Reset()
	r.trackFloor(window(5, 1.0), 1)
	if r.floor != 1.0 {
		t.Errorf("the first look after Reset moved the floor from 300 to %g, want the 1.0 it observed", r.floor)
	}
	r.floor = 300.0
	r.trackFloor(window(5, 1.0), 1)
	if want := 300.0 / floorFallMax; r.floor != want {
		t.Errorf("the second look after Reset moved the floor from 300 to %g, want the fall capped at %g", r.floor, want)
	}

	// Without a Reset nothing changes: the cap is for exactly this minority.
	r = newReceiver(AnyRadio)
	r.learned, r.floor = true, 300.0
	r.trackFloor(window(5, 1.0), 1)
	if want := 300.0 / floorFallMax; r.floor != want {
		t.Errorf("five quiet blocks with no Reset moved the floor from 300 to %g, want the fall capped at %g", r.floor, want)
	}

	// A dropout straight after a Reset is still not the channel: blocks
	// under floorObsMin never reach the observation.
	r = newReceiver(AnyRadio)
	r.learned, r.floor = true, 300.0
	r.Reset()
	r.trackFloor(window(30, 0.001), 1)
	if r.floor < 300.0 {
		t.Errorf("a dropout as the first look after Reset moved the floor from 300 to %g", r.floor)
	}
}

// The same on the capture itself: the caller's receiver on 2026-09-26
// (birch, Digirig, squelch open, alder answering at TXDelay 500 ms). The
// fixture is two cuts on the capture's own 4800-sample grid: 2.0 s of the
// hiss before the caller's first keyup (5.4-7.4 s), and 1.6 s from the first
// chunk the live receiver was handed after that keyup (9.4-11.0 s). Reset
// goes between them, where the live loop called it. In the second cut the
// radio's receive mute runs to 9.96, its receive audio returns as a
// full-scale step at 9.98, and the CONNACK's sync is at 10.077, 313 ms long,
// at -51 dBFS in band. Live, and in this replay before the fix, the floor was
// still 6 dB a call down from the hiss when the frame came and nothing was
// delivered; the whole-file decode delivers it at 10.4 s.
func TestConnackAfterTheCallersFirstKeyupOnAir(t *testing.T) {
	const path = "../../debug/ofdm-connack-after-first-keyup-20260926.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	const split = 2 * sampleRate
	if len(pcm) != split+16*4800 {
		t.Fatalf("%s holds %d samples, want %d", path, len(pcm), split+16*4800)
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	if got := feed(rx, pcm[:split], 4800); len(got) != 0 {
		t.Fatalf("the hiss before the keyup decoded as %d frames", len(got))
	}
	rx.Reset()
	const connack = "bd1f4f" // leading bytes of the payload's SHA-256
	delivered := -1.0
	for i := split; i+4800 <= len(pcm); i += 4800 {
		for _, f := range rx.Process(pcm[i : i+4800]) {
			sum := sha256.Sum256(f)
			if h := hex.EncodeToString(sum[:3]); h != connack || delivered >= 0 {
				t.Fatalf("delivered an unexpected %d-byte frame (sha256 %s...)", len(f), h)
			}
			delivered = 9.4 + float64(i+4800-split)/sampleRate
		}
	}
	if delivered < 0 {
		t.Fatal("the CONNACK was not delivered: the floor learned from the hiss before our keyup gated it as quiet")
	}
	if delivered > 10.6 {
		t.Fatalf("the CONNACK came out at %.1f s, want by 10.6 (it ends at 10.38)", delivered)
	}
}
