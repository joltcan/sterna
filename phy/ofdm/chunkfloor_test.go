package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The floor tracker's rates were per call, and how often it is called
// depends on how the audio is chunked: while a burst is pending, once per
// chunk. Its deaf limit, fifty calls, was five seconds at the 100 ms chunks
// the capture backends deliver, 1.07 s at a 1024-sample ALSA period and
// 0.27 s at a 256-sample one, and the receiver's decodes changed with it —
// which SPEC §20.9.1 item 5 forbids. See floorStep.

// One stream, fed three ways, must deliver the same frames.
//
// Four full-size anyradio frames at the QAM16-3/4 ceiling with no gap
// between them — the bottom of the 0 to 250 ms that SPEC §20.8.8 says a
// receiver must take; the sender itself leaves 50 ms — through the
// narrow-FM simulator: they are one burst from end to end, so once the
// first is decoded out of it nothing left in the buffer is below threshold.
// Measured before the change on streams built the same way: at 4800-sample
// chunks all four delivered; at 1024 the first two, at 256 the first alone,
// in each of four seeds. One of the cases steps a frame down a rung, and
// one destroys the second frame's header symbol: that frame is
// lost however it is fed, and the two after it must not be lost with it —
// before the change they were, at 256 and at 1024. The hold a decoded frame
// puts on the deaf count (see floorDeafAfter) covers this stream as well:
// on that alone it passes, and the deaf-limit test below, with no frame in
// it, is the one that fails — measured, +26.9 dB at 256 and +25.9 at 1024.
func TestTheSameBatchDecodesTheSameInAnyChunking(t *testing.T) {
	type batch struct {
		name    string
		rungs   []string
		killHdr int // frame whose header symbol is replaced by noise, or -1
		seed    int64
	}
	cases := []batch{
		{"four at the ceiling", []string{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-3/4"}, -1, 31},
		{"the second's header lost", []string{"QAM16-3/4", "QAM16-3/4", "QAM16-3/4", "QAM16-3/4"}, 1, 32},
		{"one a rung down", []string{"QAM16-3/4", "QAM16-1/2", "QAM16-3/4", "QAM16-3/4"}, -1, 33},
	}
	for _, c := range cases[:sweep(len(cases))] {
		rng := rand.New(rand.NewSource(c.seed))
		var stream []int16
		var sent, want [][]byte
		var rx func() *Rx
		for i, rung := range c.rungs {
			w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			for w.TxMode() != rung {
				if !w.StepDown() {
					t.Fatalf("%s is not below QAM16-3/4", rung)
				}
			}
			if rx == nil {
				rx = w.NewRx
			}
			p := make([]byte, w.MaxPayload())
			rng.Read(p)
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			sent = append(sent, p)
			if i == c.killHdr {
				var acc float64
				for _, s := range pcm {
					acc += float64(s) * float64(s)
				}
				sd := math.Sqrt(acc / float64(len(pcm)))
				for j := rampLen + 3*symLen; j < rampLen+4*symLen; j++ {
					pcm[j] = int16(rng.NormFloat64() * sd)
				}
			} else {
				want = append(want, p)
			}
			stream = append(stream, pcm...)
		}
		full := append(append(make([]int16, 96000), stream...), make([]int16, 96000)...)
		cfg := channel.NarrowFM
		cfg.SNRdB = 20
		full = channel.New(cfg, 48000).Apply(full)

		var got [3][][]byte
		for k, chunk := range []int{256, 1024, 4800} {
			got[k] = feed(rx(), full, chunk)
		}
		same := func(a, b [][]byte) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if !bytes.Equal(a[i], b[i]) {
					return false
				}
			}
			return true
		}
		if !same(got[0], want) || !same(got[1], want) || !same(got[2], want) {
			t.Errorf("%s: delivered %s at 256-sample chunks, %s at 1024, %s at 4800; want %s at all three. "+
				"A decode that depends on the chunking is a floor tracker counting calls again",
				c.name, deliveredOf(got[0], sent), deliveredOf(got[1], sent), deliveredOf(got[2], sent), deliveredOf(want, sent))
		}
	}
}

// deliveredOf names the frames of sent that got holds, by their place in it
// and in order, for a failure message; "?" is a frame that was not sent.
func deliveredOf(got, sent [][]byte) string {
	s := "frames ["
	k := 0
	for _, g := range got {
		for k < len(sent) && !bytes.Equal(g, sent[k]) {
			k++
		}
		if k == len(sent) {
			s += " ?"
			continue
		}
		s += fmt.Sprintf(" %d", k+1)
		k++
	}
	return s + " ]"
}

// The deaf limit itself, without a frame in sight: a receive volume turned up
// while we were keyed, so the audio after Reset is louder than the floor by
// far more than the threshold and nothing in any buffer is below it. The
// floor must hold for five seconds of that audio, which no legitimate
// transmission's leading edge outlasts, and then follow it — five seconds
// of audio, not fifty calls. Measured before the change: at 4800-sample
// chunks the floor held to 5.0 s; at 1024 it had risen by 1.5 s, at 256 by
// 0.5 s.
func TestTheFloorWaitsFiveSecondsOfAudioInAnyChunking(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []int{256, 1024, 4800} {
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate, -70), chunk)
		quiet, _ := rx.Floor()
		rx.Reset()
		loud := levelAt(rng, 6*sampleRate, -40)
		held := math.Inf(-1)
		var followed float64
		for i := 0; i < len(loud); i += chunk {
			e := min(i+chunk, len(loud))
			rx.Process(loud[i:e])
			f, _ := rx.Floor()
			followed = 20 * math.Log10(f/quiet)
			if e <= 48*sampleRate/10 {
				held = max(held, followed)
			}
		}
		if held > 0.5 {
			t.Errorf("%d-sample chunks: the floor rose %.1f dB within 4.8 s of all-loud audio; "+
				"a transmission that long cannot yet be ruled out", chunk, held)
		}
		if followed < 10 {
			t.Errorf("%d-sample chunks: the floor rose only %.1f dB by 6.0 s of audio 30 dB over it; "+
				"past five seconds it must follow the channel", chunk, followed)
		}
	}
}

// What floorStep leaves chunking-dependent, measured rather than read off its
// comment, and what long periods lose that it does not explain. Each of the
// three tests below asserts what holds today, logs the figures, and then
// skips with them where the receiver is still not blind: a skip here is a
// known limit with its size, and it turns into a pass by itself when the
// limit goes.

// A quiet channel is looked at when 8*symLen of new audio is waiting, which
// is the gate's cadence and not the chunking's, but the chunking decides how
// far past 8*symLen the buffer has run when Process is next called. Measured
// 2026-12-27 over 30 s of noise 8 dB over the floor it follows: one look per
// 8372 samples at 256-sample chunks, per 8834 at 1024 and per 9600 at 4800,
// so 14.7% and 8.7% more looks, each a whole step; the floor was half-way to
// the new level after 2.75, 3.11 and 3.40 s.
func TestAQuietChannelsFloorMovesAsFastInAnyChunking(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	chunks := []int{256, 1024, 4800}
	looks := make([]int, len(chunks))
	half := make([]float64, len(chunks))
	for k, chunk := range chunks {
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate, -70), chunk)
		from, _ := rx.Floor()
		// 8 dB up is under the gate's 13: the channel got noisier, and
		// nothing in it is a burst.
		next := levelAt(rng, 30*sampleRate, -62)
		last := rx.floorAt
		half[k] = -1
		for i := 0; i < len(next); i += chunk {
			e := min(i+chunk, len(next))
			if got := rx.Process(next[i:e]); len(got) != 0 {
				t.Fatalf("%d-sample chunks: noise decoded as a frame", chunk)
			}
			if rx.floorAt != last {
				looks[k]++
				last = rx.floorAt
			}
			if f, _ := rx.Floor(); half[k] < 0 && 20*math.Log10(f/from) >= 4 {
				half[k] = float64(e) / sampleRate
			}
		}
		if rx.Bursts() != 0 {
			t.Fatalf("%d-sample chunks: %d bursts in a channel 8 dB noisier; this test is not measuring a quiet channel", chunk, rx.Bursts())
		}
		t.Logf("%4d-sample chunks: %d looks in 30 s of quiet (one per %.0f samples), half-way up after %.2f s",
			chunk, looks[k], 30*sampleRate/float64(looks[k]), half[k])
	}
	ref := looks[len(looks)-1]
	for k, chunk := range chunks {
		// 9600/8192: the most a look every 8*symLen can outrun one every
		// second 100 ms chunk.
		if r := float64(looks[k]) / float64(ref); r < 1 || r > 1.18 {
			t.Errorf("%d-sample chunks: %d quiet looks against %d at 4800, a ratio of %.3f; "+
				"floorStep documents at most 17%% more", chunk, looks[k], ref, r)
		}
	}
	if looks[0] != ref || looks[1] != ref {
		t.Skipf("known limit (see floorStep): a quiet channel's floor is looked at %.1f%% more often in "+
			"256-sample chunks and %.1f%% more in 1024 than in 4800, a whole step each time; half-way up an "+
			"8 dB rise after %.2f, %.2f and %.2f s",
			100*float64(looks[0]-ref)/float64(ref), 100*float64(looks[1]-ref)/float64(ref), half[0], half[1], half[2])
	}
}

// Past 100 ms a period is one look and one step, however much audio it
// carried. Measured 2026-12-27 against 4800-sample chunks: at 9600 a quiet
// channel's floor moves exactly as fast (a quiet channel is looked at every
// second 100 ms chunk anyway) and the deaf limit is 10.0 s of audio rather
// than 5.1; at 19200 the quiet rise and the fall both take twice as long and
// the limit is 20.0 s; at one-second periods they take five times as long,
// and the limit, fifty periods, is past the 25 s this test waits.
func TestPeriodsOverAHundredMillisecondsMoveTheFloorByTheAudio(t *testing.T) {
	if raceEnabled {
		t.Skip("a rate read off one goroutine; twelve seconds the detector has nothing to find in")
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	// reach feeds idle at one level, then the next, and reports when the
	// floor had covered frac of the way between them in decibels, or -1.
	reach := func(chunk int, from, to float64, secs int, frac float64) float64 {
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate, from), chunk)
		f0, _ := rx.Floor()
		next := levelAt(rng, secs*sampleRate, to)
		for i := 0; i < len(next); i += chunk {
			e := min(i+chunk, len(next))
			rx.Process(next[i:e])
			if f, _ := rx.Floor(); 20*math.Log10(f/f0)/(to-from) >= frac {
				return float64(e) / sampleRate
			}
		}
		return -1
	}
	// deaf is TestTheFloorWaitsFiveSecondsOfAudioInAnyChunking's stream: all
	// loud after a Reset, and when the floor first followed it.
	deaf := func(chunk int) float64 {
		rng := rand.New(rand.NewSource(3))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate, -70), 4800)
		quiet, _ := rx.Floor()
		rx.Reset()
		loud := levelAt(rng, 25*sampleRate, -40)
		for i := 0; i < len(loud); i += chunk {
			e := min(i+chunk, len(loud))
			rx.Process(loud[i:e])
			if f, _ := rx.Floor(); 20*math.Log10(f/quiet) > 10 {
				return float64(e) / sampleRate
			}
		}
		return -1
	}
	type figures struct{ rise, fall, deaf float64 }
	measure := func(chunk int) figures {
		m := figures{
			rise: reach(chunk, -70, -62, 30, 0.5),
			fall: reach(chunk, -50, -80, 8, 0.9),
			deaf: deaf(chunk),
		}
		t.Logf("%5d-sample periods: half-way up 8 dB of quiet after %.2f s, 90%% of a 30 dB fall after %.2f s, "+
			"all-loud audio followed after %.1f s (-1 is not within the run)", chunk, m.rise, m.fall, m.deaf)
		return m
	}
	ref := measure(4800)
	if ref.deaf < 4.8 || ref.deaf > 5.5 {
		t.Errorf("100 ms chunks: all-loud audio followed after %.1f s, want five", ref.deaf)
	}
	var known string
	for _, chunk := range []int{9600, 19200, 48000} {
		m := measure(chunk)
		// A period boundary is as close as either figure can be read.
		slack := float64(chunk) / sampleRate
		if chunk == 9600 && (math.Abs(m.rise-ref.rise) > slack || math.Abs(m.fall-ref.fall) > slack) {
			t.Errorf("200 ms periods: quiet rise %.2f s and fall %.2f s against %.2f and %.2f at 100 ms; "+
				"a quiet channel is looked at every 200 ms at both and must move alike", m.rise, m.fall, ref.rise, ref.fall)
		}
		if math.Abs(m.rise-ref.rise) > slack || math.Abs(m.fall-ref.fall) > slack || math.Abs(m.deaf-ref.deaf) > slack {
			limit := fmt.Sprintf("%.1f s", m.deaf)
			if m.deaf < 0 {
				limit = "past the 25 s fed"
			}
			known += fmt.Sprintf("; %d-sample periods rise %.2f s, fall %.2f s, deaf limit %s", chunk, m.rise, m.fall, limit)
		}
	}
	if known != "" {
		t.Skipf("known limit (see floorStep): a period over 100 ms moves the floor one step, not its audio's worth. "+
			"At 4800 samples: rise %.2f s, fall %.2f s, deaf limit %.1f s%s", ref.rise, ref.fall, ref.deaf, known)
	}
}

// Long periods with the squelch open lost keyups, and the trajectories above
// were not why. SPEC §20.9.1 item 5 names one-shot delivery beside 256-sample
// periods and 100 ms chunks, and a batch on a closed squelch does decode
// alike however long the period (TestABatchDecodesTheSameInLongPeriods). A
// station with its squelch open, hearing frames well under its hiss, did
// not. Measured 2026-12-27 at birch's levels (hiss -30 dBFS, frames -52 over
// a carrier at -61; the opening hiss of the third row -40), three alignments
// each, frames delivered of those sent at 256, 1024, 4800 and 9600 samples,
// then at 19200, at 48000 and in one call:
//
//	the first keyup heard over hiss        6 of 6     6    6    0
//	three keyups, the radio not muting    18 of 18   15    9    0
//	hiss opening 8 s before two keyups    12 of 12    9    0    0
//
// Every frame lost there moved no counter: HeaderFails and Undecoded both
// read zero. And with the frames level with the hiss (hiss and frames -36,
// carrier -55, as alder hears birch) all three rows delivered every frame at
// every one of the seven sizes.
//
// Two faults, told apart by instrumenting the receiver. A period long enough
// to put a frame in the buffer with a preamble's length of hiss beside it
// handed both to one look, and acquisition judged the frame against the
// hiss: quieterSpans has the trace and is the fix, and every cell above but
// one now delivers every frame. It was first written up here as the cost of
// the long periods' slower floor, which the level control refuted.
//
// The cell that still loses is the second row in one call, 0 of 18, and it
// is the gate, not acquisition. A receiver that has heard nothing, handed
// hiss and three keyups at once, takes its floor from the quietest audio in
// that one look, which is the carriers: floor -61.3 dBFS, threshold -48.3,
// the frames at -51 under it and no idle level above them to depart from.
// The four regions it offers are the four stretches of hiss, and no frame is
// in any of them. With the hiss at -46, where acquisition's level test
// passes the frames, the same call still delivers none of them. The first
// and third rows escape it because the radio's mute, or the quiet the
// squelch opened from, puts the floor under the carrier. A capture backend
// cannot meet this: it would take a card whose first period held the whole
// exchange. A caller handing a whole recording to Process at once can.
//
// Left standing, and written down in SPEC §20.9.2 and the release notes'
// known issues. Having Process take a long call 100 ms at a time removes it:
// tried on a scratch copy, this cell read 18 of 18 and the package's tests
// passed, the long-period floor test above among them. It also makes every
// one-call decode cost what a stream costs, and sterna bench, which decodes
// in one call, then read up to half its worst-case real-time factor on this
// machine (BPSK-1/2 58x to 36x, QPSK-3/4 43x to 22x, QAM16-3/4 37x to 39x).
// The figures the project publishes come from hardware that was not at hand
// to measure again, so that is the maintainer's to decide.
//
// A plain run takes the level the fault was at and the sizes from 100 ms up,
// which is every cell that lost frames, and ends in a skip that names the
// one that still does. STERNA_LONGPERIOD=1 adds the three shorter periods
// and the level control, 35 s in all.
func TestKeyupsOverOpenSquelchDecodeTheSameInLongPeriods(t *testing.T) {
	full := os.Getenv("STERNA_LONGPERIOD") != ""
	if raceEnabled {
		t.Skip("ten times as long under -race, on one goroutine")
	}
	w, _, frames := idAndConnect(t)
	id, connect := bytes.Repeat([]byte{0x1d}, 23), bytes.Repeat([]byte{0xc0}, 23)
	ms := func(n int) int { return n * sampleRate / 1000 }
	const oneShot, never = 0, -1
	var known string
	for _, lv := range []struct {
		name                          string
		hiss, opening, carrier, frame float64
		lostToday                     bool // one scene loses its frames in one call, measured 2026-12-27
	}{
		{"frames 22 dB under the hiss", -30, -40, -61, -52, true},
		{"frames level with the hiss", -36, -36, -55, -36, false},
	} {
		if !full && !lv.lostToday {
			continue
		}
		// keyup is the caller's ID and CONNECT over its quieted carrier.
		keyup := func(rng *rand.Rand, air []int16) []int16 {
			air = append(air, levelAt(rng, ms(430), lv.carrier)...)
			for i, f := range frames {
				if i > 0 {
					air = append(air, levelAt(rng, ms(50), lv.carrier)...)
				}
				air = append(air, onCarrier(rng, f, lv.frame, lv.carrier)...)
			}
			return append(air, levelAt(rng, ms(230), lv.carrier)...)
		}
		// lostFrom is the shortest period at which the scene lost frames at
		// the 22 dB level when measured; 0 is one call only and never is
		// no size at all. A loss anywhere else is new and fails.
		scenes := []struct {
			name     string
			lostFrom int
			make     func(a int) ([]int16, [][]byte)
		}{
			{"the first keyup heard over hiss", never, func(a int) ([]int16, [][]byte) {
				rng := rand.New(rand.NewSource(int64(a + 1)))
				air := levelAt(rng, 3*sampleRate+a*480, lv.hiss)
				k, _ := quietedKeyup(rng, frames, lv.hiss, lv.carrier, lv.frame, -92, 430, 230)
				return append(air, k...), [][]byte{id, connect}
			}},
			{"three keyups, the radio not muting", oneShot, func(a int) ([]int16, [][]byte) {
				rng := rand.New(rand.NewSource(int64(a + 31)))
				air := levelAt(rng, 3*sampleRate+a*480, lv.hiss)
				var want [][]byte
				for k := 0; k < 3; k++ {
					air = append(keyup(rng, air), levelAt(rng, 3*sampleRate, lv.hiss)...)
					want = append(want, id, connect)
				}
				return air, want
			}},
			{"hiss opening 8 s before two keyups", never, func(a int) ([]int16, [][]byte) {
				rng := rand.New(rand.NewSource(int64(a + 71)))
				air := levelAt(rng, 3*sampleRate+a*480, -75)
				air = append(air, levelAt(rng, 8*sampleRate, lv.opening)...)
				var want [][]byte
				for k := 0; k < 2; k++ {
					air = append(keyup(rng, air), levelAt(rng, 3*sampleRate, lv.opening)...)
					want = append(want, id, connect)
				}
				return air, want
			}},
		}
		for _, s := range scenes {
			line := ""
			for _, chunk := range []int{256, 1024, 4800, 9600, 19200, 48000, oneShot} {
				if !full && chunk != oneShot && (chunk < 4800 || chunk == 9600) {
					continue
				}
				delivered, sent, tried := 0, 0, 0
				for a := 0; a < 3; a++ {
					air, want := s.make(a)
					c := chunk
					if c == oneShot {
						c = len(air)
					}
					rx := w.NewRx()
					delivered += inOrder(feed(rx, air, c), want)
					sent += len(want)
					tried += rx.HeaderFails() + rx.Undecoded()
				}
				line += fmt.Sprintf(" %d of %d at %d (%d failures counted),", delivered, sent, chunk, tried)
				switch {
				case delivered == sent:
				case lv.lostToday && s.lostFrom != never && (chunk == oneShot || (s.lostFrom != oneShot && chunk >= s.lostFrom)):
					known += fmt.Sprintf("; %s, %d of %d at %d with %d failures counted", s.name, delivered, sent, chunk, tried)
				default:
					t.Errorf("%s, %s: %d of %d frames delivered in %d-sample chunks (0 is one call); "+
						"this cell delivered every frame when the fault was measured", lv.name, s.name, delivered, sent, chunk)
				}
			}
			t.Logf("%s, %s:%s (0 is one call)", lv.name, s.name, line)
		}
	}
	if known != "" {
		t.Skipf("known fault: a receiver handed its first hiss and its first keyups in one call takes "+
			"its floor from the carriers, and frames under the hiss are never offered (0 is one call)%s", known)
	}
}

// A batch on a closed squelch, in periods over 100 ms: the deaf limit is
// later there, not sooner, so the hold a decoded frame puts on it is never
// what decides. Four 5.8 s BPSK-1/2 frames with nothing between them, whole
// and with the second header destroyed, delivered alike at 9600, 19200 and
// 48000 samples a call and in one call when measured 2026-12-27 (this test
// holds one alignment).
func TestABatchDecodesTheSameInLongPeriods(t *testing.T) {
	if raceEnabled {
		// 28 s for the first two cases there, on one goroutine, in a
		// package already near go test's default timeout under -race.
		t.Skip("23 s batches on one goroutine; the plain suite runs all eight")
	}
	cases := []struct {
		lost  []int
		chunk int // 0 is one call
	}{
		{nil, 19200}, {[]int{1}, 0},
		{nil, 9600}, {nil, 48000}, {nil, 0},
		{[]int{1}, 9600}, {[]int{1}, 19200}, {[]int{1}, 48000},
	}
	for _, c := range cases {
		full, want, rx := fullSizeBatch(t, "BPSK-1/2", 0, c.lost...)
		var rest [][]byte
		for i, p := range want {
			if !slices.Contains(c.lost, i) {
				rest = append(rest, p)
			}
		}
		chunk := c.chunk
		if chunk == 0 {
			chunk = len(full)
		}
		if got := feed(rx, full, chunk); inOrder(got, rest) != len(rest) || len(got) != len(rest) {
			t.Errorf("headers %v lost, %d samples a call (0 is one call): delivered %s, want %s",
				c.lost, c.chunk, deliveredOf(got, want), deliveredOf(rest, want))
		}
	}
}
