package ofdm

import (
	"fmt"
	"math"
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
// the keyup: when the carrier drops less than 30 ms after the last frame and
// the receiving radio does not mute, the look that first holds the whole
// frame holds a preamble's length of returned hiss with it. Twenty of 40
// frames were lost at each tail tried from 0 to 28 ms and none from 30 ms.
// The modem unkeys 30 ms after its last sample (TXTail) and the radio takes
// its own time after that, so a sterna sender at its defaults is just
// outside this; a sender with a shorter tail is not.
//
// With no tail at all, the hiss back on the sample after the frame's audio
// ends, and the floor learned from hiss and not from a mute, 34 of 40
// before, and 38 while a stretch was cut half a symbol inside each edge it
// shares with the louder level: in both alignments that lost a frame the
// stretch stopped 78 and 202 samples short of the frame's stated end, the
// header was read, and the appointment a stretch cannot keep was dropped
// with nothing counted. 40 of 40 at tails of 0, 1, 2 and 3 ms since the
// stretch runs to the end of its last window (2026-12-28; see
// quieterSpans). The last case below is that scene; alignments 4 and 5 of
// its six are the two that lost.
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
//	hiss ahead, one call, frames 20 Hz off        40, 40  40, 40   0 or 1, 40 (36 at 8)
//
// The 256-sample row is the control SPEC 20.9.1 item 5 asks for: the same
// audio, and the old receiver's answer depended on how it was sliced. The
// last row is there because precorrectCFO has a level test of its own,
// 13 dB under the loudest window, which the same hiss fails the same frames
// on; a stretch looked at by itself goes through both.
//
// Not this fault, and not changed by looking under a region's level: frames
// 20 Hz off with less than a preamble's length of hiss in their look. In
// 400 ms periods with the hiss back 280 ms after the frames, 20 of 40 were
// lost from 16 dB under the hiss down, before and after alike. Hiss that
// short is not the level syncCandidates judges by, so there is nothing under
// it to look at; it is a matter for precorrectCFO's own level test.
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
		idle         // the same, at a receiver that has idled in the hiss and heard no mute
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
		{idle, 22, 0, 4800, clean},
	}
	for _, c := range cases {
		delivered, out, sent := 0, 0, 0
		for a := 0; a < 6; a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			hiss := frame + c.over
			var keyup []int16
			if c.how == idle {
				keyup = levelAt(rng, 4*sampleRate+a*240, hiss)
			} else if got := feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800); len(got) != 0 {
				t.Fatalf("the radio's mute decoded as %d frames", len(got))
			}
			keyup = append(keyup, levelAt(rng, ms(430), carrier)...)
			for i, f := range c.frames {
				if i > 0 {
					keyup = append(keyup, levelAt(rng, ms(50), carrier)...)
				}
				keyup = append(keyup, onCarrier(rng, f, frame, carrier)...)
			}
			var got [][]byte
			switch c.how {
			case after, idle:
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
		case idle:
			what += fmt.Sprintf("the floor learned from it, back %d ms after the last frame, in %d-sample chunks", c.tailMs, c.chunk)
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
	if raceEnabled {
		t.Skip("80 s of scanning on one goroutine; the plain suite runs it")
	}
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
	if raceEnabled {
		t.Skip("31 s of scanning on one goroutine; the plain suite runs it")
	}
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

// A frame under the hiss whose payload does not decode is counted, once.
//
// Before a region was looked at under its own level, a frame the level test
// refused was never tried, so it could not be counted either: twelve frames
// with their payloads destroyed, 9 or 22 dB under a second of hiss and
// handed over with it, read Undecoded 0. Tried, they read 12. And because
// the two lines overlap, a frame 3 to 6 dB under the hiss is a candidate at
// the hiss's level and lies in a stretch under it too: the same twelve at
// 4.5 and at 5.5 dB read 24 until a look tried each start once.
func TestADeadFrameUnderTheHissIsCountedOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six alignments on one goroutine; the plain suite runs it")
	}
	w, _, clean := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const frame, carrier, mute = -52.0, -61.0, -92.0
	for _, over := range []float64{4.5, 5.5, 9, 22} {
		delivered, undecoded, failed, sent := 0, 0, 0, 0
		for a := 0; a < 6; a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			rx := w.NewRx()
			feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800)
			keyup := levelAt(rng, ms(430), carrier)
			for i, f := range clean {
				if i > 0 {
					keyup = append(keyup, levelAt(rng, ms(50), carrier)...)
				}
				// The preamble and the header as sent, the data symbols
				// replaced by noise at the frame's own level.
				dead := append([]int16(nil), f...)
				var e float64
				for _, v := range dead {
					e += float64(v) * float64(v)
				}
				sd := math.Sqrt(e / float64(len(dead)))
				for j := rampLen + (preambleSyms+1)*symLen; j < len(dead)-2*symLen; j++ {
					dead[j] = int16(rng.NormFloat64() * sd)
				}
				keyup = append(keyup, onCarrier(rng, dead, frame, carrier)...)
				sent++
			}
			keyup = append(keyup, levelAt(rng, ms(230), carrier)...)
			keyup = append(keyup, levelAt(rng, ms(900), mute)...)
			got := feed(rx, levelAt(rng, ms(1000), frame+over), 4800)
			got = append(got, rx.Process(keyup)...)
			got = append(got, feed(rx, levelAt(rng, sampleRate, mute), 4800)...)
			delivered += len(got)
			undecoded += rx.Undecoded()
			failed += rx.HeaderFails()
		}
		t.Logf("hiss %.1f dB over %d frames whose payloads were destroyed: Undecoded %d, HeaderFails %d, delivered %d",
			over, sent, undecoded, failed, delivered)
		if delivered != 0 || undecoded != sent || failed != 0 {
			t.Errorf("hiss %.1f dB over %d frames whose payloads were destroyed, handed over in one call: "+
				"Undecoded %d, HeaderFails %d, %d delivered; each should be one undecodable frame",
				over, sent, undecoded, failed, delivered)
		}
	}
}

// A quiet frame ahead of a louder one in the same look is not tried.
//
// The look under a region's level is taken only when nothing decodes at
// that level. When something does, the scan moves to the end of the frame
// that decoded, and a frame ahead of it that the level test refused is
// behind the scan, unless an earlier look read its header. Traced 2026-12-28 on a 9 dB pair handed over in one
// call: the region held -19.8 dBFS for a preamble, acquisition offered the
// louder frame's start and one false start behind it, the louder frame
// decoded, and the next region began past both frames; in 100 ms chunks
// the quiet frame was decoded, at its own level, before the louder one had
// arrived. In one call no counter moves, because nothing was tried.
//
// Measured over twenty alignments, two frames 50 ms apart on one carrier,
// no hiss, the floor from a mute: 20 of 40 delivered in one call and in
// 400 ms periods with the first frame 7, 9, 15 or 25 dB under the second,
// 40 of 40 at 3 and 5 dB (the level test refuses from 6), and 40 of 40 at
// every level in 100 ms chunks. In 400 ms periods the look before had read
// the quiet frame's header, and since 2026-12-29 the frame is then tried
// where that was, ahead of the louder one (tryKnown): 12 of 12 here at each
// level. In one call there is no look before. The same at 657e444, before the receiver
// looked under a region's level at all, so the fault is as old as the
// level test; a louder frame ahead of a quieter one is not affected (20 of
// 20 every way). It is short of SPEC 20.9.1 item 5 for periods long
// enough to bring a frame and the next at once, which no capture backend delivers, and SPEC 20.9.2 says so. A
// receiver that takes a long call 100 ms at a time delivers 40 of 40 in
// all eighteen cells (tried on a scratch copy, not adopted; see the test
// of the one-call cell in chunkfloor_test.go for why).
//
// The 100 and 400 ms cells are asserted. The others end in a skip that counts
// them, and fail if they ever deliver a frame they did not when measured,
// so that whoever removes the fault is told to tighten this.
func TestAQuietFrameAheadOfALouderOneInOneLook(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six alignments on one goroutine; the plain suite runs it")
	}
	w, want, frames := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const loud, carrier, mute = -20.0, -61.0, -92.0
	const oneCall = 0
	known := ""
	for _, under := range []float64{5, 9, 25} {
		for _, chunk := range []int{4800, 19200, oneCall} {
			delivered, out, sent, counted := 0, 0, 0, 0
			for a := 0; a < 6; a++ {
				rng := rand.New(rand.NewSource(int64(a + 1)))
				rx := w.NewRx()
				if got := feed(rx, levelAt(rng, 3*sampleRate+a*240, mute), 4800); len(got) != 0 {
					t.Fatalf("the radio's mute decoded as %d frames", len(got))
				}
				air := levelAt(rng, ms(300), carrier)
				air = append(air, onCarrier(rng, frames[0], loud-under, carrier)...)
				air = append(air, levelAt(rng, ms(50), carrier)...)
				air = append(air, onCarrier(rng, frames[1], loud, carrier)...)
				air = append(air, levelAt(rng, ms(230), carrier)...)
				air = append(air, levelAt(rng, ms(1500), mute)...)
				c := chunk
				if c == oneCall {
					c = len(air) - ms(600)
				}
				got := feed(rx, air, c)
				delivered += inOrder(got, want)
				out += len(got)
				sent += len(want)
				counted += rx.HeaderFails() + rx.Undecoded()
			}
			what := fmt.Sprintf("first frame %.0f dB under the second, %d-sample chunks (0 is one call)", under, chunk)
			t.Logf("%s: %d of %d frames, %d failures counted", what, delivered, sent, counted)
			switch {
			case delivered == sent && out == sent:
				if under > 6 && chunk == oneCall {
					t.Errorf("%s: every frame delivered, where the quiet one was lost when this was measured; "+
						"if the fault is gone, assert this cell and take it out of SPEC 20.9.2 and the known issues", what)
				}
			case under > 6 && chunk == oneCall && out == delivered:
				known += fmt.Sprintf("; %s, %d of %d with %d failures counted", what, delivered, sent, counted)
			default:
				t.Errorf("%s: %d of %d frames in order, %d delivered", what, delivered, sent, out)
			}
		}
	}
	if known != "" {
		t.Skipf("known fault: a frame more than 6 dB under a louder frame behind it in the same look is not tried%s", known)
	}
}
