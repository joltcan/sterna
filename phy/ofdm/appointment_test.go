package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/channel"
)

// sentFrame is a frame laid into a scene: its payload and the sample its
// audio ends at.
type sentFrame struct {
	p   []byte
	end int
}

// hearScene feeds air to rx in chunks and judges what came out against what
// was sent: how many of the frames sent were delivered in order, how many
// payloads were delivered that were never sent or were delivered twice, and
// for each frame sent how long after its end it was delivered, read at the
// end of the chunk that delivered it: never when it was not, and a little
// under zero when it decoded before the last of its ramp had arrived.
func hearScene(rx *Rx, air []int16, chunk int, want []sentFrame) (ordered, strangers int, late []float64) {
	late = make([]float64, len(want))
	for i := range late {
		late[i] = never
	}
	var got [][]byte
	for i := 0; i < len(air); i += chunk {
		hi := min(i+chunk, len(air))
		for _, f := range rx.Process(air[i:hi]) {
			got = append(got, f)
			known := false
			for j := range want {
				if bytes.Equal(f, want[j].p) && late[j] == never {
					late[j] = float64(hi-want[j].end) / sampleRate
					known = true
					break
				}
			}
			if !known {
				strangers++
			}
		}
	}
	ps := make([][]byte, len(want))
	for i := range want {
		ps[i] = want[i].p
	}
	return inOrder(got, ps), strangers, late
}

// never is hearScene's delay for a frame that was not delivered.
const never = -1000.0

// mix adds frame to air at sample at, halved, and returns where it ends.
func mix(air []int16, at int, frame []int16) int {
	for i, v := range frame {
		air[at+i] += v / 2
	}
	return at + len(frame)
}

// A header that announces the longest frame there is, with nothing behind it
// or with a body that stops, holds the scan only for as long as a body is
// heard. On each profile, under an open squelch, the frames that follow are
// delivered as promptly as they are with no such header before them.
//
// The header is the first four symbols of a 4095-octet BPSK-1/2 frame: 52 s
// on anyradio, 37 s on dataport, 19 s on dataport-wide. Sent alone it is a
// header on purpose; with 4 or 23 body symbols behind it, it is a frame whose
// carrier went. Five 40-octet QPSK-1/2 frames follow, the first 100 ms after
// the cut and each of the others half a second after the one before.
//
// The bound, and where it comes from. The body is judged in blocks of eight
// symbols (bodyBlock), so a body that stops reads absent at the end of the
// block it stops in, or of the next one when it stops in a block's last
// symbol: at most nine symbols, 196 ms, after the cut. A look comes every
// eight symbols of audio (streamRetryGrowth) at the end of the chunk that
// brings them, so the scan is going again 174 ms and a chunk after that, and
// from then on a frame is delivered at the first look after its end, as it
// is with no header before it. In 100 ms chunks that makes 0.47 s from the
// cut to the scan and 0.28 s from a frame's end to its delivery; the test
// allows 0.6 s for the frame that starts 100 ms after the cut and 0.3 s for
// the ones that follow, and holds the scene without any header to the same.
//
// Not covered, because nothing here mends it: a sender who goes on sending
// the body's pilots is heard, and holds the scan for as long as he sends
// them (see appointment).
func TestAHeaderForTheLongestFrameHoldsTheScanOnlyWhileItsBodyIsHeard(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		long, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		long.SetPayloadBlocks(maxFrameBlocks)
		whole, err := long.Modulate(payload(maxFrameBytes, 1))
		if err != nil {
			t.Fatal(err)
		}
		short, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		for _, kept := range []int{-1, 4, 0, 23}[:sweep(4)] { // body symbols behind the header; -1 is no header at all
			for _, chunk := range []int{4800, 256, 1024}[:sweep(3)] {
				// The interface's silence, then hiss at -35 dBFS for good:
				// one region that never settles. Frames stand 10 dB over it.
				rng := rand.New(rand.NewSource(3))
				air := append(make([]int16, 4*sampleRate), levelAt(rng, 9*sampleRate, -35)...)
				at := 4*sampleRate + 2400 + rampLen + 27*symLen
				what := fmt.Sprintf("%s, %d-sample chunks, no header", prof.name, chunk)
				if kept >= 0 {
					n := rampLen + (4+kept)*symLen
					at = mix(air, 4*sampleRate+2400, whole[:n])
					what = fmt.Sprintf("%s, %d-sample chunks, behind a header for a %.0f s frame and %d symbols of its body",
						prof.name, chunk, long.FrameDuration(maxFrameBytes).Seconds(), kept)
				}
				var want []sentFrame
				at += sampleRate / 10
				for k := 0; k < 5; k++ {
					p := append([]byte{byte(k)}, payload(39, 2)...)
					frame, err := short.Modulate(p)
					if err != nil {
						t.Fatal(err)
					}
					end := mix(air, at, frame)
					want = append(want, sentFrame{p, end})
					at = end + sampleRate/2
				}
				rx := short.NewRx()
				ordered, strangers, late := hearScene(rx, air, chunk, want)
				t.Logf("%s: %d of %d delivered, each this long after its end: %.2f s; Undecoded %d, HeaderFails %d",
					what, ordered, len(want), late, rx.Undecoded(), rx.HeaderFails())
				if strangers != 0 {
					t.Errorf("%s: %d payloads delivered that were not sent, or sent once and delivered twice", what, strangers)
				}
				if ordered != len(want) {
					t.Errorf("%s: %d of the %d frames sent were delivered in order", what, ordered, len(want))
				}
				for k, l := range late {
					if limit := map[bool]float64{true: 0.6, false: 0.3}[k == 0]; l > limit {
						t.Errorf("%s: frame %d came out %.2f s after its end, want it within %.1f s", what, k, l, limit)
					}
				}
				wantUndecoded := 0
				if kept >= 0 {
					wantUndecoded = 1
				}
				if rx.Undecoded() != wantUndecoded || rx.HeaderFails() != 0 {
					t.Errorf("%s: Undecoded %d and HeaderFails %d, want %d and 0: the frame whose header was read and whose payload never came is counted once",
						what, rx.Undecoded(), rx.HeaderFails(), wantUndecoded)
				}
			}
		}
	}
}

// Headers alone, one after another, do not pile up.
//
// Each header read for a frame that does not follow leaves an appointment
// standing to its stated end, and each of those is listened for on every
// look and retried at its end over the whole stated length. Forty headers
// for the longest frame, 100 ms apart, are forty of them unless something
// bounds the list (maxAppointments). The frames that follow the last header
// come out as promptly as behind one header, and the list never holds more
// than its bound. A header that got an appointment is counted as a frame
// whose payload never came, once. Not every header gets one: a look makes
// one appointment, for the frame whose stated end comes first, and the scan
// moves on past any other header it read, so 19 of the 40 are counted here
// on either profile.
func TestHeadersAloneDoNotPileUp(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		long, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		long.SetPayloadBlocks(maxFrameBlocks)
		whole, err := long.Modulate(payload(maxFrameBytes, 1))
		if err != nil {
			t.Fatal(err)
		}
		short, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		const headers = 40
		rng := rand.New(rand.NewSource(3))
		air := append(make([]int16, 4*sampleRate), levelAt(rng, 10*sampleRate, -35)...)
		at := 4*sampleRate + 2400
		for k := 0; k < headers; k++ {
			mix(air, at, whole[:rampLen+4*symLen])
			at += sampleRate / 10
		}
		var want []sentFrame
		for k := 0; k < 3; k++ {
			p := append([]byte{byte(k)}, payload(39, 2)...)
			frame, err := short.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			end := mix(air, at, frame)
			want = append(want, sentFrame{p, end})
			at = end + sampleRate/2
		}
		rx := short.NewRx()
		most := 0
		var got [][]byte
		late := make([]float64, len(want))
		for i := 0; i < len(air); i += 4800 {
			for _, f := range rx.Process(air[i : i+4800]) {
				got = append(got, f)
				for j := range want {
					if bytes.Equal(f, want[j].p) {
						late[j] = float64(i+4800-want[j].end) / sampleRate
					}
				}
			}
			most = max(most, len(rx.appts))
		}
		ps := [][]byte{want[0].p, want[1].p, want[2].p}
		what := fmt.Sprintf("%s, three frames behind %d headers for a %.0f s frame, 100 ms apart", prof.name, headers, long.FrameDuration(maxFrameBytes).Seconds())
		t.Logf("%s: %d of %d delivered, each this long after its end: %.2f s; at most %d appointments stood; Undecoded %d, HeaderFails %d",
			what, inOrder(got, ps), len(want), late, most, rx.Undecoded(), rx.HeaderFails())
		if len(got) != len(want) || inOrder(got, ps) != len(want) {
			t.Errorf("%s: %d frames delivered, %d of the %d sent in order", what, len(got), inOrder(got, ps), len(want))
		}
		for k, l := range late {
			if l > 0.3 {
				t.Errorf("%s: frame %d came out %.2f s after its end, want it within 0.3 s", what, k, l)
			}
		}
		if most > maxAppointments {
			t.Errorf("%s: %d appointments stood at once, want no more than %d", what, most, maxAppointments)
		}
		if most < maxAppointments {
			t.Errorf("%s: at most %d appointments stood; the scene does not reach the bound of %d and shows nothing about it", what, most, maxAppointments)
		}
		if u := rx.Undecoded(); u < headers/4 || u > headers {
			t.Errorf("%s: Undecoded %d, want one for each header that got an appointment, which is a quarter of the %d at the least and never more than all", what, u, headers)
		}
	}
}

// An appointment does not outlive the keyup it was made in.
//
// With the squelch closed a keyup ends in the radio's mute, its region
// settles and the settled pass gives its verdict. Until 2026-12-28 that pass
// left the appointment standing, and the streaming decode of the NEXT keyup
// was switched off until the stated end: the frames of a keyup that came 2 s
// after a cut header for a 4095-octet BPSK-1/2 frame were not delivered as
// each ended but together, when their own keyup ended and its region
// settled. Measured then on four QAM16-3/4 frames of 440 octets in one
// keyup, each frame's delay after its own end: 3.68, 2.58, 1.48 and 0.38 s
// on anyradio, where the first comes out after 0.05 s with no header before
// it. An acknowledgement asked for by the first of those frames is 3.6 s
// late.
func TestAHeaderLeftBehindByAKeyupDoesNotDelayTheNext(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		long, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		long.SetPayloadBlocks(maxFrameBlocks)
		whole, err := long.Modulate(payload(maxFrameBytes, 1))
		if err != nil {
			t.Fatal(err)
		}
		data, err := NewWaveformProfile("QAM16-3/4", prof)
		if err != nil {
			t.Fatal(err)
		}
		data.SetPayloadBlocks(maxFrameBlocks)
		for _, withHeader := range []bool{false, true} {
			const mute, carrier, level = -92.0, -45.0, -25.0
			rng := rand.New(rand.NewSource(3))
			air := levelAt(rng, 4*sampleRate, mute)
			what := prof.name + ", a keyup of four frames out of the mute"
			if withHeader {
				// A keyup of its own: the carrier, the header and eight
				// symbols of the body, and the mute again.
				air = append(air, levelAt(rng, 9600, carrier)...)
				air = append(air, onCarrier(rng, whole[:rampLen+12*symLen], level, carrier)...)
				what += fmt.Sprintf(", 2 s after a keyup that ended eight symbols into a %.0f s frame", long.FrameDuration(maxFrameBytes).Seconds())
			}
			air = append(air, levelAt(rng, 2*sampleRate, mute)...)
			air = append(air, levelAt(rng, 9600, carrier)...)
			var want []sentFrame
			for k := 0; k < 4; k++ {
				p := payload(440, int64(10+k))
				f, err := data.Modulate(p)
				if err != nil {
					t.Fatal(err)
				}
				air = append(air, onCarrier(rng, f, level, carrier)...)
				want = append(want, sentFrame{p, len(air)})
				air = append(air, levelAt(rng, 2400, carrier)...)
			}
			air = append(air, levelAt(rng, 9600, carrier)...)
			air = append(air, levelAt(rng, 3*sampleRate, mute)...)
			rx := data.NewRx()
			ordered, strangers, late := hearScene(rx, air, 4800, want)
			t.Logf("%s: %d of %d delivered, each this long after its end: %.2f s; Undecoded %d", what, ordered, len(want), late, rx.Undecoded())
			if strangers != 0 || ordered != len(want) {
				t.Errorf("%s: %d of %d delivered in order and %d payloads that were not sent", what, ordered, len(want), strangers)
			}
			for k, l := range late {
				if l > 0.3 {
					t.Errorf("%s: frame %d came out %.2f s after its end, want each within 0.3 s", what, k, l)
				}
			}
		}
	}
}

// fadeCases are the fades TestALongFrameThroughAFadeIsDeliveredAsOftenAsBefore
// puts in a frame's body: the length of each hole in symbols, and how many of
// its six placements the frame was delivered in at 92136f4, before the scan
// went on behind an appointment, on anyradio, dataport and dataport-wide
// (measured 2026-12-28, the same seeds).
var fadeCases = []struct {
	mode   string
	octets int
	holes  []int
	before [3]int
}{
	{"BPSK-1/2", 440, []int{12}, [3]int{6, 6, 6}},
	{"BPSK-1/2", 440, []int{16}, [3]int{0, 0, 0}},
	{"BPSK-1/2", 440, []int{10, 10}, [3]int{6, 6, 6}},
	{"QAM16-3/4", 2048, []int{8, 8}, [3]int{6, 5, 0}},
}

// A frame that fades and comes back is not given up while it is faded.
//
// Listening for an appointed frame's body lets the scan go on when the body
// is not heard, and a body in a deep fade is not heard. The appointment
// stands all the same, so the frame is retried at its stated end and decodes
// if its code carries it across the hole: rate 1/2 carries a hole of twelve
// symbols and never one of sixteen, rate 3/4 one of eight (measured
// 2026-12-28). What the fade costs now is the scan of the audio behind the
// header while the body is away, which finds nothing.
//
// Each frame stands 10 dB over open-squelch hiss and has its holes cut down
// to the hiss, one hole or two in the one frame, at six placements, and a
// short frame follows it. The count per case is held to what 92136f4
// delivered on the same seeds; a count over it is reported, not failed.
// Measured both ways on eight cases, these four and holes of 8 and of 6 and
// 6 symbols in the BPSK-1/2 frame and of 8 and of 4 and 4 in the QAM16-3/4
// one: the same count in all 24 cells, before and after.
func TestALongFrameThroughAFadeIsDeliveredAsOftenAsBefore(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six placements on one goroutine; the plain suite runs it")
	}
	const hissDB = -35.0
	for pi, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		tail, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range fadeCases {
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
			after := payload(40, 8)
			last, err := tail.Modulate(after)
			if err != nil {
				t.Fatal(err)
			}
			nsym := w.nSymbolsFor(c.octets)
			total := 0
			for _, h := range c.holes {
				total += h
			}
			if total+8*len(c.holes) >= nsym {
				continue // a frame too short on this profile to hold the holes apart
			}
			delivered, followed := 0, 0
			for k := 0; k < 6; k++ {
				rng := rand.New(rand.NewSource(int64(40 + k)))
				f := onCarrier(rng, frame, hissDB+10, -200)
				// The holes share out the body's symbols that are not hole,
				// the gaps before and between them moving with k.
				free := nsym - total
				at := free * (k%3 + 1) / (4 * len(c.holes))
				for _, h := range c.holes {
					a := rampLen + (4+at)*symLen
					for i := a; i < a+h*symLen && i < len(f); i++ {
						f[i] = 0
					}
					at += h + max(8, free/(2*len(c.holes)))
				}
				air := append(make([]int16, 4*sampleRate), levelAt(rng, len(f)+4*sampleRate, hissDB)...)
				start := 4*sampleRate + 2400 + k*211
				for i, v := range f {
					air[start+i] += v
				}
				end := start + len(f)
				g := onCarrier(rng, last, hissDB+10, -200)
				for i, v := range g {
					air[end+sampleRate/2+i] += v
				}
				want := []sentFrame{{p, end}, {after, end + sampleRate/2 + len(g)}}
				rx := w.NewRx()
				_, strangers, late := hearScene(rx, air, 4800, want)
				if strangers != 0 {
					t.Errorf("%s %s %d octets, holes of %v symbols, placement %d: %d payloads delivered that were not sent", prof.name, c.mode, c.octets, c.holes, k, strangers)
				}
				if late[0] != never {
					delivered++
				}
				if late[1] != never {
					followed++
				}
			}
			what := fmt.Sprintf("%s %s, %d octets in %d body symbols, holes of %v symbols", prof.name, c.mode, c.octets, nsym, c.holes)
			t.Logf("%s: delivered in %d of 6 placements (%d before); the frame after it in %d of 6", what, delivered, c.before[pi], followed)
			if delivered < c.before[pi] {
				t.Errorf("%s: delivered in %d of 6 placements, and in %d before the scan went on behind an appointment", what, delivered, c.before[pi])
			}
			if followed != 6 {
				t.Errorf("%s: the frame half a second after it was delivered in %d of 6", what, followed)
			}
		}
	}
}

// Frames of one keyup a few milliseconds apart come out as they did.
//
// Each frame of a keyup makes an appointment and is listened for, and the
// next frame's sync symbol begins a few milliseconds after the last body
// symbol the listening reads. The scan's marker therefore stops short of the
// last block heard (bodyHeard), and a frame delivered clears the marker as
// before. Four 200-octet QPSK-1/2 frames at each gap, over open-squelch hiss
// and on a carrier out of the mute, in 256-sample periods and 100 ms chunks,
// three seeds a cell: every cell delivers what 92136f4 delivered, which is
// every frame, and each frame within 0.3 s of its end. Measured both ways
// with gaps of 3, 5, 10 and 22 ms and five seeds: 20 of 20 in each of the 48
// cells, before and after.
func TestFramesAFewMillisecondsApartComeOutAsBefore(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over three seeds on one goroutine; the plain suite runs it")
	}
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		for _, open := range []bool{true, false} {
			for _, gapMS := range []int{3, 10} {
				for _, chunk := range []int{256, 4800} {
					delivered, sent, slow := 0, 0, 0
					worst := 0.0
					for seed := int64(0); seed < 3; seed++ {
						rng := rand.New(rand.NewSource(100 + seed))
						idle, carrier, level := -92.0, -45.0, -25.0
						if open {
							idle, carrier = -35, -35
						}
						air := levelAt(rng, 4*sampleRate, -92)
						air = append(air, levelAt(rng, 2*sampleRate+int(seed)*333, idle)...)
						air = append(air, levelAt(rng, 9600, carrier)...)
						var want []sentFrame
						for k := 0; k < 4; k++ {
							p := payload(200, 10*seed+int64(k))
							f, err := w.Modulate(p)
							if err != nil {
								t.Fatal(err)
							}
							air = append(air, onCarrier(rng, f, level, carrier)...)
							want = append(want, sentFrame{p, len(air)})
							air = append(air, levelAt(rng, gapMS*sampleRate/1000, carrier)...)
						}
						air = append(air, levelAt(rng, 9600, carrier)...)
						air = append(air, levelAt(rng, 3*sampleRate, idle)...)
						ordered, strangers, late := hearScene(w.NewRx(), air, chunk, want)
						if strangers != 0 {
							t.Errorf("%s, open squelch %v, %d ms apart, %d-sample chunks, seed %d: %d payloads delivered that were not sent",
								prof.name, open, gapMS, chunk, seed, strangers)
						}
						delivered += ordered
						sent += len(want)
						for _, l := range late {
							if l > 0.3 {
								slow++
							}
							worst = max(worst, l)
						}
					}
					what := fmt.Sprintf("%s, open squelch %v, four frames %d ms apart, %d-sample chunks", prof.name, open, gapMS, chunk)
					t.Logf("%s: %d of %d delivered in order, %d later than 0.3 s after their end (the latest %.2f s)", what, delivered, sent, slow, worst)
					if delivered != sent || slow != 0 {
						t.Errorf("%s: %d of %d delivered in order, %d of them later than 0.3 s after their end", what, delivered, sent, slow)
					}
				}
			}
		}
	}
}

// The listening hears a body that is there, off frequency and off the clock,
// and misses one that is not.
//
// bodyHeard reads the body with what the header look measured and nothing
// else: the carrier offset that look took out, mixed out of each window
// (fftShifted), and a timing track of its own. A body read as absent while
// it is arriving costs scans, and a body read as present after it has gone
// is the deafness the listening is there to end, so both are held here for
// each profile at the offsets the specification asks a receiver to take
// (SPEC 20.9.1 items 7 and 8) and past them: a 440-octet BPSK-1/2 frame at
// 15 dB, whole and cut off after forty symbols of its body, in 1024-sample
// periods so that nearly every block's verdict is seen as it is given.
// Measured also at -20 Hz, at +1000 and +1800 ppm and at 12 Hz with -1800
// ppm, all in 256-sample periods: no verdict absent on a whole body in any of
// the 27 cells, and every cut body absent for good 0.32 s after the cut.
//
// Whole: the frame is delivered and no block of it reads absent. Cut: the
// body reads absent within nine symbols and a look of the cut, which is the
// bound TestAHeaderForTheLongestFrameHoldsTheScanOnlyWhileItsBodyIsHeard
// rests on, and reads so from then on.
func TestTheBodyIsHeardOffFrequencyAndOffTheClock(t *testing.T) {
	paths := []channel.Config{
		{FreqOffsetHz: -20, ClockPPM: 1000},
		{ClockPPM: -1800},
		{FreqOffsetHz: 40},
		{},
		{FreqOffsetHz: 20},
	}
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		want := payload(440, 5)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		const kept, period = 40, 1024
		for _, path := range paths[:sweep(len(paths))] {
			path.SNRdB, path.Seed = 15, 1
			for _, cut := range []bool{false, true} {
				// The interface's silence, then the path's noise for good,
				// as under an open squelch: a region that does not end where
				// the body does.
				const lead = 4 * sampleRate
				air := append(make([]int16, sampleRate), pcm...)
				air = append(air, make([]int16, 2*sampleRate)...)
				air = append(make([]int16, lead), channel.New(path, sampleRate).Apply(air)...)
				cutAt := len(air)
				if cut {
					cutAt = lead + sampleRate + rampLen + (4+kept)*symLen
					noise := levelAt(rand.New(rand.NewSource(9)), len(air), rmsDBFS(air[lead:lead+sampleRate/2]))
					copy(air[cutAt:], noise[cutAt:])
				}
				what := fmt.Sprintf("%s, %+.0f Hz and %+.0f ppm", prof.name, path.FreqOffsetHz, path.ClockPPM)
				rx := w.NewRx()
				var got [][]byte
				blocks, absent, judged := 0, 0, 0
				absentFrom := -1
				for i := 0; i < len(air); i += period {
					got = append(got, rx.Process(air[i:min(i+period, len(air))])...)
					if len(rx.appts) != 1 || rx.appts[0].body == nil {
						continue
					}
					b := rx.appts[0].body
					if b.judged == judged {
						continue
					}
					judged = b.judged
					blocks++
					if b.absent {
						absent++
						if absentFrom < 0 {
							absentFrom = i + period
						}
					} else {
						absentFrom = -1
					}
				}
				if !cut {
					t.Logf("%s: the frame delivered %d times, %d of %d verdicts on its body absent", what, len(got), absent, blocks)
					if len(got) != 1 || !bytes.Equal(got[0], want) {
						t.Errorf("%s: %d frames delivered, want the one sent", what, len(got))
					}
					if absent != 0 || blocks < w.nSymbolsFor(len(want))/bodyBlock/2 {
						t.Errorf("%s: %d of %d verdicts on a body that was arriving read absent, of %d blocks in the frame",
							what, absent, blocks, w.nSymbolsFor(len(want))/bodyBlock)
					}
					continue
				}
				after := float64(absentFrom-cutAt) / sampleRate
				t.Logf("%s, cut off %d symbols into its body: %d of %d verdicts absent, and absent for good %.2f s after the cut", what, kept, absent, blocks, after)
				if len(got) != 0 {
					t.Errorf("%s, cut off: %d frames delivered", what, len(got))
				}
				// Nine symbols to the end of the block that shows it, eight
				// more to the look that reads it, and a period.
				if limit := float64(17*symLen+period) / sampleRate; absentFrom < 0 || after > limit {
					t.Errorf("%s, cut off %d symbols into its body: the body read absent for good %.2f s after the cut (a negative figure is never), want it within %.2f s",
						what, kept, after, limit)
				}
			}
		}
	}
}

// rmsDBFS is the level of x in dBFS.
func rmsDBFS(x []int16) float64 {
	var acc float64
	for _, v := range x {
		acc += float64(v) * float64(v)
	}
	return 10 * math.Log10(acc/float64(len(x))/(32768*32768))
}

// Of a long BPSK-1/2 frame and a short QPSK-1/2 one that collide, one is
// delivered, as before; which one has changed where the later frame is only a
// little stronger.
//
// A frame delivered from inside the stated span of an appointed frame ends
// that frame's appointment (passAppointments): the scan resumes at the
// delivered frame's end, behind the appointed frame's start. Before the scan
// went on behind an appointment, the later frame was not looked at until the
// earlier one's stated end, so the earlier one was retried first and, where
// its code carried it across the collision, delivered.
//
// Two stations at once: a 13-octet QPSK-1/2 frame laid over the body of a
// 440-octet BPSK-1/2 frame at six placements. Frames delivered of six, long
// then short, at 92136f4 and now, on anyradio, dataport and dataport-wide
// (2026-12-28):
//
//	short frame level with the long   6 0, 6 0   6 0, 6 0   6 0, 6 0
//	3 dB over it                      6 0, 3 3   6 0, 2 4   6 0, 5 1
//	18 dB over it                     0 6, 0 6   0 6, 0 6   0 6, 0 6
//
// and the same before and after 6 dB under it and 6 and 10 dB over it. With
// a 13-octet QAM16-3/4 frame for the short one the long frame was delivered
// as often before as after at every level, and the short one in one
// placement more (dataport, 10 dB over: 3, then 4); at 6 and 10 dB over
// neither was delivered in 33 of the 36 placements, then 32. So the test
// holds, for the QPSK-1/2 frame, what both have in common: one of the two in
// every placement, the frame half a second after them always, and nothing
// that was not sent.
func TestOfTwoFramesThatCollideOneIsDelivered(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over six placements on one goroutine; the plain suite runs it")
	}
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		long, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		long.SetPayloadBlocks(maxFrameBlocks)
		short, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		under, over, after := payload(440, 7), payload(13, 8), payload(13, 9)
		lf, err := long.Modulate(under)
		if err != nil {
			t.Fatal(err)
		}
		sf, err := short.Modulate(over)
		if err != nil {
			t.Fatal(err)
		}
		af, err := short.Modulate(after)
		if err != nil {
			t.Fatal(err)
		}
		for _, overDB := range []float64{3, 18} {
			gotLong, gotShort, gotAfter := 0, 0, 0
			const trials = 6
			what := fmt.Sprintf("%s, a QPSK-1/2 frame of %d symbols %.0f dB over the body of a long one",
				prof.name, 4+short.nSymbolsFor(len(over)), overDB)
			for k := 0; k < trials; k++ {
				// Hiss at -50 dBFS under an open squelch, the long frame
				// 15 dB over it.
				rng := rand.New(rand.NewSource(int64(60 + k)))
				air := append(make([]int16, 4*sampleRate), levelAt(rng, len(lf)+5*sampleRate, -50)...)
				start := 4*sampleRate + 2400 + k*211
				for i, v := range onCarrier(rng, lf, -35, -200) {
					air[start+i] += v
				}
				end := start + len(lf)
				at := start + rampLen + (4+20+7*k)*symLen + 300
				for i, v := range onCarrier(rng, sf, -35+overDB, -200) {
					air[at+i] += v
				}
				for i, v := range onCarrier(rng, af, -35, -200) {
					air[end+sampleRate/2+i] += v
				}
				want := []sentFrame{{under, end}, {over, at + len(sf)}, {after, end + sampleRate/2 + len(af)}}
				_, strangers, late := hearScene(long.NewRx(), air, 4800, want)
				if strangers != 0 {
					t.Errorf("%s, placement %d: %d payloads delivered that were not sent", what, k, strangers)
				}
				if late[0] != never {
					gotLong++
				}
				if late[1] != never {
					gotShort++
				}
				if late[2] != never {
					gotAfter++
				}
				if late[0] == never && late[1] == never {
					t.Errorf("%s, placement %d: neither of the two colliding frames was delivered", what, k)
				}
			}
			t.Logf("%s, %d placements: the long frame delivered in %d, the short one in %d, the frame after them in %d",
				what, trials, gotLong, gotShort, gotAfter)
			if gotAfter != trials {
				t.Errorf("%s: the frame half a second after the collision was delivered in %d of %d", what, gotAfter, trials)
			}
		}
	}
}

// The longest single call to Process over two recordings, in the 100 ms
// chunks a station's capture delivers: the figure that says whether a
// receiver keeps up with its sound card, and the one a change to the
// streaming scan moves first. Runs only when asked, because it measures the
// machine as much as the code: each recording is decoded five times on each
// profile and the best of the five longest calls is kept, with the total.
//
//	STERNA_LONGESTCALL=1 go test -count=1 -run TestLongestCallOverTheRecordings -v ./phy/ofdm/
//
// debug/2048.wav is 31 s of a foreign waveform that never ends its burst,
// and debug/levels-frames-under-hum-20261102.wav is 150 s of keyups under
// mains hum with long stretches that decode nothing.
func TestLongestCallOverTheRecordings(t *testing.T) {
	if os.Getenv("STERNA_LONGESTCALL") == "" {
		t.Skip("a timing measurement; STERNA_LONGESTCALL=1 runs it")
	}
	for _, name := range []string{"2048.wav", "levels-frames-under-hum-20261102.wav"} {
		pcm, err := readWAVForTest("../../debug/" + name)
		if err != nil {
			t.Skipf("%s is not here: %v", name, err)
		}
		for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
			w, err := NewWaveformProfile("QPSK-1/2", prof)
			if err != nil {
				t.Fatal(err)
			}
			var longest, totals []string
			best, bestTotal := time.Duration(0), time.Duration(0)
			frames := 0
			for run := 0; run < 5; run++ {
				rx := w.NewRx()
				var worst, total time.Duration
				frames = 0
				for i := 0; i+4800 <= len(pcm); i += 4800 {
					t0 := time.Now()
					frames += len(rx.Process(pcm[i : i+4800]))
					d := time.Since(t0)
					total += d
					worst = max(worst, d)
				}
				longest = append(longest, fmt.Sprintf("%.0f", float64(worst.Microseconds())/1000))
				totals = append(totals, fmt.Sprintf("%.2f", total.Seconds()))
				if run == 0 || worst < best {
					best = worst
				}
				if run == 0 || total < bestTotal {
					bestTotal = total
				}
			}
			t.Logf("%s on %s: longest call %.0f ms, best of five (%s); the whole of its %.1f s in %.2f s, best of five (%s); %d frames",
				name, prof.name, float64(best.Microseconds())/1000, strings.Join(longest, ", "),
				float64(len(pcm))/sampleRate, bestTotal.Seconds(), strings.Join(totals, ", "), frames)
		}
	}
}

// A frame hard on the heels of one from a fast clock keeps its appointment.
//
// The scan resumes where the header of the frame just delivered says it
// ends, counted in the receiver's samples. A sender whose clock runs fast has
// ended it sooner, and a frame that follows closely then starts a little
// ahead of the scan. It is found, because a region is offered from two blocks
// before the scan, and an appointment is made for it; the housekeeping that
// drops the appointments the scan has passed must not take it for one of
// those (Process). With no allowance there, 3 of these 45 frames were lost on
// anyradio, and none at 92136f4 (2026-12-28).
//
// Three 440-octet BPSK-1/2 frames at +1800 ppm, 0 to 11.7 ms between the end
// of one and the start of the next, under the path's own noise.
func TestAFrameCloseBehindOneFromAFastClockIsNotDropped(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		sent, delivered := 0, 0
		for i := range sweep(15) {
			gap := 40 * i
			const lead = 4 * sampleRate
			air := make([]int16, sampleRate)
			var want []sentFrame
			for k := 0; k < 3; k++ {
				p := payload(440, int64(gap+k+1))
				f, err := w.Modulate(p)
				if err != nil {
					t.Fatal(err)
				}
				air = append(air, f...)
				want = append(want, sentFrame{p, lead + len(air)})
				air = append(air, make([]int16, gap)...)
			}
			air = append(air, make([]int16, 2*sampleRate)...)
			path := channel.Config{SNRdB: 20, Seed: 1, ClockPPM: 1800}
			air = append(make([]int16, lead), channel.New(path, sampleRate).Apply(air)...)
			ordered, strangers, late := hearScene(w.NewRx(), air, 4800, want)
			if strangers != 0 {
				t.Errorf("%s, %d samples apart: %d payloads delivered that were not sent", prof.name, gap, strangers)
			}
			if ordered != len(want) {
				t.Errorf("%s, %d samples apart: %d of %d delivered in order, each this long after its end: %.2f s", prof.name, gap, ordered, len(want), late)
			}
			sent += len(want)
			delivered += ordered
		}
		t.Logf("%s: %d of %d delivered", prof.name, delivered, sent)
	}
}

// A frame that begins about where a dead header's stated end falls is heard.
//
// The retry made at that end reads everything since the header, and a look
// tries the few starts that stand out most over all of it. When the audio
// since then holds other sync symbols, a frame that has just begun may not
// be among the few, so the retry may not mark that audio searched: a scan of
// the newest audio follows it (Process). While the retry did mark it, over
// 31 placements 12.5 ms apart, 1 was lost on each profile with three frames
// that cannot decode in between, 3 and 5 with six, and none with nothing in
// between, at 92136f4 and with the scan going on behind the header alike
// (2026-12-28). None of the 186 is lost now; every other one is held here.
//
// The header is of a 440-octet BPSK-1/2 frame cut off four symbols into its
// body, the frames in between have their bodies replaced by noise at their
// own level, and the frame that must be heard starts from 250 ms before the
// stated end to 125 ms after it. The cut frame is counted whether or not its
// own retry got as far as trying it among so many other starts.
func TestAFrameThatBeginsAtADeadHeadersStatedEndIsHeard(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		long, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		long.SetPayloadBlocks(maxFrameBlocks)
		short, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := long.Modulate(payload(440, 1))
		if err != nil {
			t.Fatal(err)
		}
		const first = 4*sampleRate + 2400
		stated := first + rampLen + (4+long.nSymbolsFor(440))*symLen
		for _, broken := range []int{0, 6} {
			sent, delivered := 0, 0
			for i := range sweep(16) {
				d := -12000 + 1200*i
				rng := rand.New(rand.NewSource(int64(d + 50000)))
				air := append(make([]int16, 4*sampleRate), levelAt(rng, 8*sampleRate, -35)...)
				mix(air, first, whole[:rampLen+8*symLen])
				for b := 0; b < broken; b++ {
					f, err := short.Modulate(payload(60, int64(b+20)))
					if err != nil {
						t.Fatal(err)
					}
					body := f[rampLen+5*symLen:]
					copy(body, levelAt(rng, len(body), -25))
					mix(air, stated-(b+1)*(len(f)+2400)-20000, f)
				}
				p := payload(40, int64(d+60000))
				f, err := short.Modulate(p)
				if err != nil {
					t.Fatal(err)
				}
				end := mix(air, stated+d, f)
				what := fmt.Sprintf("%s, %d dead frames in between, a frame %+d ms from the stated end", prof.name, broken, d/48)
				rx := short.NewRx()
				ordered, strangers, late := hearScene(rx, air, 4800, []sentFrame{{p, end}})
				if strangers != 0 {
					t.Errorf("%s: %d payloads delivered that were not sent", what, strangers)
				}
				if ordered != 1 || late[0] > 0.3 {
					t.Errorf("%s: %d delivered, %.2f s after its end, want it within 0.3 s", what, ordered, late[0])
				}
				if len(rx.appts) != 0 || rx.pendingNeed != 0 {
					t.Errorf("%s: %d appointments stand after everything has ended", what, len(rx.appts))
				}
				if rx.Undecoded() != broken+1 {
					t.Errorf("%s: Undecoded %d, want %d: the cut frame and each dead one, once", what, rx.Undecoded(), broken+1)
				}
				sent++
				delivered += ordered
			}
			t.Logf("%s, %d dead frames in between: %d of %d delivered", prof.name, broken, delivered, sent)
		}
	}
}

// lay adds x to air at sample at and returns where it ends.
func lay(air []int16, at int, x []int16) int {
	for i, v := range x {
		air[at+i] += v
	}
	return at + len(x)
}

// A long frame is not given up for the headers that land on it.
//
// Another station's header alone, a few decibels stronger, takes four symbols
// or so out of the body of a frame that is arriving. A rate 1/2 frame carries
// many of those. Each reads as a fade, so the scan goes on, reads the header
// and appoints its frame, which never comes; the fifth to stand puts one out
// (maxAppointments), and that must not be the frame that is there. While the
// earliest whose last block read absent went, it was: eight headers 4 dB over
// the frame lost it in 18 of 18, where 92136f4 delivered 18 of 18. The one
// heard longest ago, counted in blocks, still lost it when a header fell in
// every block. What goes now is the one least of whose last 32 symbols was
// heard (heardShare), and over 309 cells of six frames (0 to 12 headers,
// evenly spread or 5 to 24 symbols apart, 2 to 5 dB over the frame, three
// profiles) every cell delivers what 92136f4 did (2026-12-29).
//
// The second scene has five dead headers go before the frame, so that the
// list is full when the frame comes: it must get its place, and keep it.
func TestHeadersLandingOnALongFrameDoNotPutItOut(t *testing.T) {
	if raceEnabled {
		t.Skip("a count over three placements on one goroutine; the plain suite runs it")
	}
	const hissDB = -35.0
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(1024, 7)
		frame, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		dead, err := w.Modulate(payload(maxFrameBytes, 99))
		if err != nil {
			t.Fatal(err)
		}
		dead = dead[:rampLen+4*symLen]
		for _, c := range []struct{ ahead, on, apart int }{
			{0, 8, 8}, // one in every block of the body
			{0, 8, 16},
			{5, 2, 16},
		} {
			const trials = 3
			delivered, most := 0, 0
			what := fmt.Sprintf("%s, %d dead headers ahead of a 1024-octet frame and %d on it, %d symbols apart", prof.name, c.ahead, c.on, c.apart)
			for k := 0; k < trials; k++ {
				rng := rand.New(rand.NewSource(int64(60 + k)))
				air := append(make([]int16, 4*sampleRate), levelAt(rng, len(frame)+5*sampleRate, hissDB)...)
				at := 4*sampleRate + 2400 + k*211
				for j := 0; j < c.ahead; j++ {
					at = lay(air, at, onCarrier(rng, dead, hissDB+10, -200)) + sampleRate/5
				}
				end := lay(air, at, onCarrier(rng, frame, hissDB+10, -200))
				for j := 0; j < c.on; j++ {
					lay(air, at+len(frame)/4+j*c.apart*symLen+k*397, onCarrier(rng, dead, hissDB+13, -200))
				}
				rx := w.NewRx()
				var got [][]byte
				for i := 0; i < len(air); i += 4800 {
					got = append(got, rx.Process(air[i:min(i+4800, len(air))])...)
					if i < end {
						most = max(most, len(rx.appts))
					}
				}
				for _, f := range got {
					if bytes.Equal(f, p) {
						delivered++
					} else {
						t.Errorf("%s, placement %d: a payload delivered that was not sent", what, k)
					}
				}
			}
			t.Logf("%s: delivered in %d of %d placements; at most %d appointments stood", what, delivered, trials, most)
			if delivered != trials {
				t.Errorf("%s: delivered in %d of %d placements", what, delivered, trials)
			}
			if most != maxAppointments {
				t.Errorf("%s: at most %d appointments stood, so the scene shows nothing about a full list", what, most)
			}
		}
	}
}

// A long frame close behind a dead header is delivered.
//
// One look reads both headers and makes one appointment, for the end that
// comes first, which is the dead one's. The scan's marker moves past the long
// frame's start with that look, and only the retry of the dead header reads
// it again: it must then make the appointment the first look did not
// (Process). Without that the frame is lost at every setting here.
func TestALongFrameCloseBehindADeadHeaderIsDelivered(t *testing.T) {
	const hissDB = -35.0
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide}[:sweep(3)] {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(1024, 7)
		frame, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		dead, err := w.Modulate(payload(100, 99))
		if err != nil {
			t.Fatal(err)
		}
		dead = dead[:rampLen+4*symLen]
		for _, gapMS := range []int{5, 50} {
			for _, chunk := range []int{4800, 48000} {
				rng := rand.New(rand.NewSource(80))
				air := append(make([]int16, 4*sampleRate), levelAt(rng, len(frame)+5*sampleRate, hissDB)...)
				at := lay(air, 4*sampleRate+2400, onCarrier(rng, dead, hissDB+10, -200)) + gapMS*sampleRate/1000
				end := lay(air, at, onCarrier(rng, frame, hissDB+10, -200))
				ordered, strangers, late := hearScene(w.NewRx(), air, chunk, []sentFrame{{p, end}})
				what := fmt.Sprintf("%s, a 1024-octet frame %d ms behind a dead header, %d-sample chunks", prof.name, gapMS, chunk)
				t.Logf("%s: delivered %d of 1, %.2f s after its end", what, ordered, late[0])
				if ordered != 1 || strangers != 0 {
					t.Errorf("%s: %d of 1 delivered and %d payloads that were not sent", what, ordered, strangers)
				}
			}
		}
	}
}

// A frame that is still arriving does not raise the floor into itself.
//
// With no quiet left in the buffer the floor tracker takes a loudness that
// lasts for a channel that changed (floorDeafAfter), unless it knows better.
// Before any frame has decoded, an appointment is all it knows: here the
// receiver has learned a mute, its buffer is dropped as after a transmission
// of its own, and the first thing in the new one is a long frame. The frame
// has a fade in it, because the appointment holds the floor whether or not
// its body is heard.
func TestAFrameStillArrivingHoldsTheFloor(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(2048, 7)
		frame, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewSource(5))
		rx := w.NewRx()
		feed(rx, levelAt(rng, 4*sampleRate, -92), 4800)
		rx.Reset()
		before := rx.floor
		// The carrier is the hiss of the far station's own audio, 20 dB under
		// the frame and far over the mute.
		air := onCarrier(rng, frame[rampLen/2:], -25, -45)
		fade := len(air) / 2
		copy(air[fade:fade+12*symLen], levelAt(rng, 12*symLen, -45))
		var got [][]byte
		most := before
		for i := 0; i < len(air); i += 4800 {
			got = append(got, rx.Process(air[i:min(i+4800, len(air))])...)
			most = max(most, rx.floor)
		}
		got = append(got, feed(rx, levelAt(rng, sampleRate, -92), 4800)...)
		what := fmt.Sprintf("%s, a %.0f s frame with no quiet before it", prof.name, w.FrameDuration(len(p)).Seconds())
		t.Logf("%s: the floor went from %.1f to at most %.1f dB while it arrived; %d delivered", what, 10*math.Log10(before), 10*math.Log10(most), len(got))
		if most > 2*before {
			t.Errorf("%s: the floor rose %.1f dB while it arrived", what, 10*math.Log10(most/before))
		}
		if len(got) != 1 || !bytes.Equal(got[0], p) {
			t.Errorf("%s: %d frames delivered, want the one sent", what, len(got))
		}
	}
}

// One lost symbol in a block does not make a body absent, and a fade does not
// lead the listening off a body that comes back.
//
// Both are about bodyWatch and are read off it, because a wrong verdict costs
// scans and not frames. A 440-octet BPSK-1/2 frame at 15 dB is replaced by
// noise in places: for one symbol in every block, where no verdict may read
// absent, or for the 16 symbols of two whole blocks with the sender's clock
// 1800 ppm off, where those two may and no other. The seed is one of those
// where a timing track that buried symbols steer is led off the body on all
// three profiles; see listen.
func TestTheListeningTakesALostSymbolAndComesBackAfterAFade(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide}[:sweep(3)] {
		w, err := NewWaveformProfile("BPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		pcm, err := w.Modulate(payload(440, 5))
		if err != nil {
			t.Fatal(err)
		}
		nsym := w.nSymbolsFor(440)
		for _, faded := range []bool{false, true} {
			what := prof.name + ", one symbol lost in every block"
			lost := func(s int) bool { return s%bodyBlock == 3 }
			path := channel.Config{SNRdB: 15, Seed: 24}
			if faded {
				what = prof.name + ", two blocks lost and the clock 1800 ppm off"
				lost = func(s int) bool { return s/bodyBlock >= 3 && s/bodyBlock < 5 }
				path.ClockPPM = 1800
			}
			f := append([]int16(nil), pcm...)
			for s := 0; s < nsym; s++ {
				if lost(s) {
					clear(f[rampLen+(4+s)*symLen:][:symLen])
				}
			}
			const lead = 4 * sampleRate
			air := append(make([]int16, sampleRate), f...)
			air = append(air, make([]int16, sampleRate)...)
			air = append(make([]int16, lead), channel.New(path, sampleRate).Apply(air)...)
			rx := w.NewRx()
			judged := 0
			var absent []int
			for i := 0; i < len(air); i += 256 {
				rx.Process(air[i:min(i+256, len(air))])
				if len(rx.appts) != 1 || rx.appts[0].body == nil || rx.appts[0].body.judged == judged {
					continue
				}
				judged = rx.appts[0].body.judged
				if rx.appts[0].body.absent {
					absent = append(absent, judged/bodyBlock-1)
				}
			}
			t.Logf("%s: blocks %v of the %d judged read absent", what, absent, judged/bodyBlock)
			if judged < nsym/2 {
				t.Errorf("%s: %d of %d symbols judged, too few to show anything", what, judged, nsym)
			}
			for _, b := range absent {
				if !faded || b < 3 || b > 4 {
					t.Errorf("%s: block %d read absent while its body was arriving", what, b)
				}
			}
			if faded && len(absent) == 0 {
				t.Errorf("%s: no block read absent, so the scene shows nothing about coming back", what)
			}
		}
	}
}
