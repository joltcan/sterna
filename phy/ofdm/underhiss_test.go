package ofdm

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// A frame that shares a look with hiss louder than itself.
//
// Acquisition judges a lag against the loudest level its audio holds for a
// preamble's length, and with the squelch open that level is the hiss
// whenever one look holds a preamble's length of it beside the frame.
// TestAKeyupInARegionThatBeganInHiss reaches that by handing a keyup over
// whole. A capture backend's 100 ms chunks reach it too, at the other end of
// the keyup: when the carrier drops within 20 ms of the last frame and the
// receiving radio does not mute, the look that first holds the whole frame
// holds 80 ms or more of returned hiss with it. The modem unkeys 30 ms after
// its last sample (TXTail), before the radio has taken its own time.
//
// Measured 2026-12-27 at birch's levels (frames -52 dBFS over a carrier at
// -61) over twenty alignments, frames delivered of 40 before the receiver
// looked under a region's own level and after, by how far the hiss stood
// over the frames:
//
//	                                             0, 6 dB   7      8 to 30
//	hiss 1 s ahead, the keyup in one call         40, 40   0, 40   0, 40
//	hiss both sides, the keyup in one call        40, 40   0, 40   0, 40
//	hiss back 10 ms after, 100 ms chunks          40, 40  39, 40  20, 40
//	hiss back 10 ms after, 256-sample periods     40, 40  40, 40  40, 40
//	hiss ahead, one call, frames 20 Hz off        40, 40  40, 40   0 or 1, 40 (39 at 8)
//
// The 256-sample row is the control SPEC 20.9.1 item 5 asks for: the same
// audio, and the old receiver's answer depended on how it was sliced. The
// last row is there because precorrectCFO has a level test of its own,
// 13 dB under the loudest window, which the same hiss fails the same frames
// on; a stretch looked at by itself goes through both.
//
// Not covered, and still lost: frames 20 Hz off with less than a preamble's
// length of hiss in their look. In 400 ms periods with the hiss back 280 ms
// after the frames, 20 of 40 were lost from 16 dB under the hiss down,
// before and after alike. The hiss there is too short to be the level
// syncCandidates judges by, so nothing is looked at under it, and it is
// still the loudest window precorrectCFO judges by.
func TestAFrameThatSharesALookWithHiss(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six alignments on one goroutine; the plain suite runs it")
	}
	w, want, clean := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const frame, carrier, mute = -52.0, -61.0, -92.0
	var offset [][]int16
	for _, f := range clean {
		pad := append(append(make([]int16, ms(50)), f...), make([]int16, ms(50))...)
		offset = append(offset, channel.New(channel.Config{NoNoise: true, FreqOffsetHz: 20}, sampleRate).Apply(pad))
	}
	const (
		ahead = iota // 1 s of hiss, then the keyup in one call
		both         // the same, and 1 s of hiss after it in the same call
		after        // the hiss back tailMs after the last frame, streamed
	)
	cases := []struct {
		how           int
		over          float64 // dB of hiss over the frames
		tailMs, chunk int
		frames        [][]int16
	}{
		{ahead, 7, 0, 0, clean}, {ahead, 9, 0, 0, clean}, {ahead, 22, 0, 0, clean},
		{both, 22, 0, 0, clean},
		{after, 22, 0, 4800, clean}, {after, 22, 10, 4800, clean}, {after, 22, 20, 4800, clean},
		{after, 9, 10, 4800, clean},
		{after, 22, 10, 256, clean},
		{ahead, 22, 0, 0, offset},
	}
	for _, c := range cases {
		delivered, out, sent := 0, 0, 0
		for a := 0; a < 6; a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			if got := feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800); len(got) != 0 {
				t.Fatalf("the radio's mute decoded as %d frames", len(got))
			}
			hiss := frame + c.over
			keyup := levelAt(rng, ms(430), carrier)
			for i, f := range c.frames {
				if i > 0 {
					keyup = append(keyup, levelAt(rng, ms(50), carrier)...)
				}
				keyup = append(keyup, onCarrier(rng, f, frame, carrier)...)
			}
			var got [][]byte
			switch c.how {
			case after:
				keyup = append(keyup, levelAt(rng, ms(c.tailMs), carrier)...)
				keyup = append(keyup, levelAt(rng, 3*sampleRate, hiss)...)
				got = feed(rx, keyup, c.chunk)
			default:
				keyup = append(keyup, levelAt(rng, ms(230), carrier)...)
				if c.how == both {
					keyup = append(keyup, levelAt(rng, ms(1000), hiss)...)
				}
				keyup = append(keyup, levelAt(rng, ms(900), mute)...)
				got = feed(rx, levelAt(rng, ms(1000), hiss), 4800)
				got = append(got, rx.Process(keyup)...)
				got = append(got, feed(rx, levelAt(rng, sampleRate, mute), 4800)...)
			}
			delivered += inOrder(got, want)
			out += len(got)
			sent += len(want)
		}
		what := fmt.Sprintf("hiss %.0f dB over the frames, ", c.over)
		switch c.how {
		case ahead:
			what += "1 s of it ahead of a keyup handed over in one call"
		case both:
			what += "1 s of it either side of a keyup, in one call"
		case after:
			what += fmt.Sprintf("back %d ms after the last frame, in %d-sample chunks", c.tailMs, c.chunk)
		}
		if &c.frames[0][0] == &offset[0][0] {
			what += ", the frames 20 Hz off"
		}
		t.Logf("%s: %d of %d frames", what, delivered, sent)
		if delivered != sent || out != sent {
			t.Errorf("%s: %d of %d frames in order, %d delivered", what, delivered, sent, out)
		}
	}
}

// Hiss that changes level, and nothing else, decodes as nothing and counts
// nothing.
//
// Looking under a region's own level means looking at more audio than
// before whenever nothing decodes, and a station idling on an open squelch
// decodes nothing all day. Steps of level are what make a region with
// something under its level: a squelch opening and closing, a volume knob,
// a carrier that quiets the hiss with nothing on it. Measured 2026-12-27
// over five seeds of 30 s each, before and after: no frame, no failed
// header and no undecodable frame in any of these, in 256-sample periods,
// 100 ms chunks or one call, for either profile.
func TestHissThatChangesLevelDecodesAsNothing(t *testing.T) {
	ms := func(n int) int { return n * sampleRate / 1000 }
	scenes := []struct {
		name string
		make func(rng *rand.Rand) []int16
	}{
		{"hiss stepping through -30, -40, -50 and -60 dBFS every 500 ms", func(rng *rand.Rand) []int16 {
			var air []int16
			for i := 0; len(air) < 10*sampleRate; i++ {
				air = append(air, levelAt(rng, ms(500), -30-10*float64(i%4))...)
			}
			return air
		}},
		{"four squelch openings: 1 s of hiss, 430 ms of bare carrier, 1 s of mute", func(rng *rand.Rand) []int16 {
			var air []int16
			for i := 0; i < 4; i++ {
				air = append(air, levelAt(rng, ms(1000), -30)...)
				air = append(air, levelAt(rng, ms(430), -61)...)
				air = append(air, levelAt(rng, ms(1000), -92)...)
			}
			return air
		}},
	}
	for _, p := range []*Profile{AnyRadio, DataPort} {
		w, err := NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range scenes {
			for _, chunk := range []int{4800, 0} {
				rng := rand.New(rand.NewSource(1))
				rx := w.NewRx()
				feed(rx, levelAt(rng, 3*sampleRate, -92), 4800)
				air := s.make(rng)
				c := chunk
				if c == 0 {
					c = len(air)
				}
				got := feed(rx, air, c)
				if len(got) != 0 || rx.HeaderFails() != 0 || rx.Undecoded() != 0 {
					t.Errorf("%s, %s, in %d-sample chunks (0 is one call): %d frames, %d failed headers, %d undecodable",
						p.Name(), s.name, chunk, len(got), rx.HeaderFails(), rx.Undecoded())
				}
			}
		}
	}
}

// A stretch under a region's level that stops at louder audio makes no
// appointment for more of itself.
//
// A pending scan that reads a header whose frame runs past the audio it has
// leaves an appointment for the frame's stated end, and until then the scan
// does not mark the region searched. In a stretch that stops short of the
// region's end the audio past the stretch has arrived already: the
// appointment was met on the next look, made again, and every look read the
// whole growing region from where the marker had stopped. debug/2048.wav is
// 31 s of a waveform this receiver does not decode, one region from start to
// end, and the anyradio receiver took 151 s over it in 100 ms chunks, with
// an appointment more than a second overdue at 208 of its looks; 2 s, and
// none, before stretches were looked at and since they stopped making
// appointments they cannot keep.
func TestAStretchUnderARegionsLevelMakesNoAppointmentItCannotKeep(t *testing.T) {
	path := "../../debug/2048.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (recording not in this checkout; see docs/TESTING.md, Recordings)", path, err)
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	overdue := 0
	for i := 0; i+4800 <= len(pcm); i += 4800 {
		if got := rx.Process(pcm[i : i+4800]); len(got) != 0 {
			t.Fatalf("%d frames from a waveform that is not this one", len(got))
		}
		if heard := int64(i + 4800); rx.pendingNeed > 0 && rx.pendingNeed <= heard-sampleRate {
			overdue++
		}
	}
	if overdue != 0 {
		t.Errorf("an appointment for audio that arrived more than a second before stood at %d looks; "+
			"each of them reads the region again from where the scan last marked it", overdue)
	}
}
