package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/wire"
)

// b2Slot is one transmission's place in the input stream: where its first
// and second frame slots start and where the second ends.
type b2Slot struct{ a, b, end int }

// b2Stream lays n transmissions out as the call measurement does: slot A,
// 50 ms, slot B, 50 ms, then 500 to 800 ms. A nil-content slot is passed as
// zeros of the frame's length, so every arm of a family has the same layout.
func b2Stream(a, b []int16, n int, seed int64) ([]int16, []b2Slot) {
	rng := rand.New(rand.NewSource(seed))
	stream := make([]int16, 48000)
	slots := make([]b2Slot, n)
	for i := range slots {
		slots[i].a = len(stream)
		stream = append(stream, a...)
		stream = append(stream, make([]int16, 2400)...)
		slots[i].b = len(stream)
		stream = append(stream, b...)
		slots[i].end = len(stream)
		stream = append(stream, make([]int16, 2400)...)
		stream = append(stream, make([]int16, 48*(500+rng.Intn(300)))...)
	}
	return append(stream, make([]int16, 48000)...), slots
}

type b2Opt struct {
	cfg   channel.Config
	seed  int64
	chunk int // samples per channel.Apply and per Rx.Process
	// stationary replaces the channel's own noise, whose level follows the
	// mean power of each Apply call, with noise of one fixed level sigma
	// through the same receive filter and clock.
	stationary bool
	sigma      float64
}

type b2Got struct{ first, second bool }

// b2Run sends the stream through the channel and one receiver and says, per
// transmission, which of the two frames came up. first and second are the
// frames in slot A and slot B (nil for a silent slot).
func b2Run(stream []int16, slots []b2Slot, first, second []byte, o b2Opt) []b2Got {
	cfg := o.cfg
	cfg.Seed = o.seed
	var noiseCh *channel.Channel
	if o.stationary {
		cfg.NoNoise = true
		noiseCh = channel.New(channel.Config{NoNoise: true, ClockPPM: cfg.ClockPPM,
			RxPassbandLowHz: cfg.RxPassbandLowHz, RxPassbandHighHz: cfg.RxPassbandHighHz}, 48000)
	}
	ch := channel.New(cfg, 48000)
	nrng := rand.New(rand.NewSource(o.seed*7919 + 3))
	frng := rand.New(rand.NewSource(o.seed*104729 + 5))
	// The whole output first, so a frame can be credited to its transmission
	// by where the receiver was in it.
	var out []float64
	type mark struct{ in, out int }
	marks := []mark{{0, 0}}
	for lo := 0; lo < len(stream); lo += o.chunk {
		in := stream[lo:min(lo+o.chunk, len(stream))]
		y := ch.Apply(in)
		var nz []int16
		if noiseCh != nil {
			w := make([]int16, len(in))
			for i := range w {
				w[i] = int16(max(-32767, min(32767, nrng.NormFloat64()*o.sigma)))
			}
			nz = noiseCh.Apply(w)
		}
		for i, v := range y {
			f := float64(v)
			if i < len(nz) {
				f += float64(nz[i])
			}
			out = append(out, f)
		}
		marks = append(marks, mark{lo + len(in), len(out)})
	}
	outAt := func(in int) int {
		for k := 1; k < len(marks); k++ {
			if in <= marks[k].in {
				m0, m1 := marks[k-1], marks[k]
				return m0.out + (in-m0.in)*(m1.out-m0.out)/max(1, m1.in-m0.in)
			}
		}
		return len(out)
	}
	pcm := make([]int16, len(out))
	for i, v := range out {
		v += frng.NormFloat64() * 0.001 * 32767
		pcm[i] = int16(max(-32768, min(32767, math.Round(v))))
	}
	got := make([]b2Got, len(slots))
	w, _ := NewWaveformProfile("QPSK-1/2", AnyRadio)
	rx := w.NewRx()
	cur := 0
	feed := func(p []int16, upTo int) {
		for _, f := range rx.Process(p) {
			for cur+1 < len(slots) && outAt(slots[cur+1].a) < upTo-o.chunk-4800 {
				cur++
			}
			switch {
			case first != nil && bytes.Equal(f, first):
				got[cur].first = true
			case second != nil && bytes.Equal(f, second):
				got[cur].second = true
			}
		}
	}
	for lo := 0; lo < len(pcm); lo += o.chunk {
		hi := min(lo+o.chunk, len(pcm))
		feed(pcm[lo:hi], hi)
	}
	return got
}

func b2Frames(t *testing.T) (id, connect []byte, ipcm, cpcm []int16) {
	t.Helper()
	var err error
	id, err = (&wire.Frame{Type: wire.TypeID, Src: "TESTA", Payload: []byte("TESTA")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	connect, err = (&wire.Frame{Type: wire.TypeConnect, Src: "TESTA", Dst: "TESTB", Session: 0x1234}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	if ipcm, err = w.Modulate(id); err != nil {
		t.Fatal(err)
	}
	if cpcm, err = w.Modulate(connect); err != nil {
		t.Fatal(err)
	}
	return id, connect, ipcm, cpcm
}

func b2RMS(p []int16) float64 {
	var s float64
	for _, v := range p {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(len(p)))
}

// TestBurstPair prints how often a frame is decoded 50 ms behind another
// frame of the same transmission against the same frame behind silence of
// that frame's length, on fading paths, pair by pair. It asserts nothing.
//
// STERNA_BURSTPAIR names the fades, "hz:depth,hz:depth" (the call
// measurement's eight are 0.5:0.9,1:0.9,1:0.99,3:0.9,3:0.99,8:0.9,8:0.99,
// 20:0.95); STERNA_BURSTPAIR_CHUNK the samples a chunk (4800),
// STERNA_BURSTPAIR_SEEDS how many seeds from 21 on (4), and
// STERNA_BURSTPAIR_SNR adds arms whose noise is stationary, that many dB
// under an unfaded frame.
//
// It exists because the call measurement (internal/link
// TestCallRungCalibration, the share table) had a CONNECT decoded 1865 times
// in 3200 alone and 1744 behind an identification over those eight paths,
// and "alone" there is also "somewhere else against the fade". Held in one
// place (2026-12-28, 400 transmissions an arm, behind silence and behind the
// identification): 336 and 339, 274 and 275, 190 and 190, 228 and 228, 71
// and 46, 290 and 289, 182 and 183, 209 and 197. One path carried a
// difference, and on it the receiver was ending the burst at the fade's null
// inside the frame, more often behind another frame (of the frames tried at
// their start 138 of 220 against 87 of 194; with the tracked floor pinned at
// rms 30, 108 of 220 against 94 of 190); see holdGate, which this table was
// the measure of. With the gate held to each frame's stated end: 336 and 339, 274 and 275, 237 and 237, 228 and 228, 183 and
// 199, 290 and 289, 182 and 183, 209 and 197; and over 16 seeds, 1600 an
// arm: 1378 and 1383, 1124 and 1125, 952 and 954, 940 and 938, 729 and 816,
// 1228 and 1225, 773 and 790, 806 and 799. The frame's place does not matter
// either: alone in the first slot against alone in the second, over those 16
// seeds and eight paths, 7910 against 7930 of 12800.
//
// The gate has since been held only for a frame that is heard (2026-12-29,
// see holdEnd), in a receiver that had changed in other ways as well: 336 and
// 339, 274 and 275, 237 and 237, 228 and 228, 183 and 199, 290 and 289, 183
// and 183, 250 and 246. The last path is the other changes' doing: it reads
// the same without any hold. And with a frame then tried where its header was
// read, whatever the search makes of it (tryKnown): 395 and 398, 339 and 359,
// 269 and 273, 283 and 288, 191 and 227, 290 and 290, 184 and 185, 251 and 254.
//
// Two things in it are not explained. At 3 Hz to a depth of 0.99 the second
// frame is now decoded more often behind a frame than behind silence (816
// against 729), and at 20 Hz to 0.95 a frame is decoded more often when
// another follows it than when silence does (858 against 770, and 852
// against 760 with the frames in the other order).
//
// What to know of the simulator before reading any of it: channel.Config's
// noise takes its level from the mean power of each Apply call, here a
// chunk, so it follows the fade and a silent chunk draws none, and the arms'
// noise draws part company after the first transmission; the paired columns
// are of the same fade, not of the same noise. And the deep-fade cells hang
// on the card floor added here (-60 dBFS): at rms 19 for 33 the 3 Hz cell
// decoded 216 of 400 where it decoded 71. With stationary noise 15 dB under
// an unfaded frame the receiver, idling in that noise, decoded 4 of 400 at
// 3 Hz to 0.99 before holdGate; that is the gate under steady hiss, which
// is not this table's subject.
func TestBurstPair(t *testing.T) {
	spec := os.Getenv("STERNA_BURSTPAIR")
	if spec == "" {
		t.Skip("set STERNA_BURSTPAIR=3:0.99,1:0.9 for the paired table of a frame behind another on a fading path (minutes)")
	}
	chunk := 4800
	if s := os.Getenv("STERNA_BURSTPAIR_CHUNK"); s != "" {
		chunk, _ = strconv.Atoi(s)
	}
	var snrs []float64
	if s := os.Getenv("STERNA_BURSTPAIR_SNR"); s != "" {
		for _, f := range strings.Split(s, ",") {
			v, _ := strconv.ParseFloat(f, 64)
			snrs = append(snrs, v)
		}
	}
	id, connect, ipcm, cpcm := b2Frames(t)
	t.Logf("ID %d samples (%.0f ms), CONNECT %d samples (%.0f ms), frame rms %.0f, chunk %d",
		len(ipcm), float64(len(ipcm))/48, len(cpcm), float64(len(cpcm))/48, b2RMS(cpcm), chunk)
	zi, zc := make([]int16, len(ipcm)), make([]int16, len(cpcm))
	const per = 100
	seeds := []int64{21, 22, 23, 24} // the call measurement's
	if n, _ := strconv.Atoi(os.Getenv("STERNA_BURSTPAIR_SEEDS")); n > 0 {
		seeds = seeds[:0]
		for i := 0; i < n; i++ {
			seeds = append(seeds, int64(21+i))
		}
	}

	type arm struct {
		name          string
		a, b          []int16
		first, second []byte
	}
	arms := []arm{
		{"ID+CON", ipcm, cpcm, id, connect},
		{"sil+CON", zi, cpcm, nil, connect},
		{"ID+sil", ipcm, zc, id, nil},
		{"CON+ID", cpcm, ipcm, connect, id},
		{"CON+sil", cpcm, zi, connect, nil},
		{"sil+ID", zc, ipcm, nil, id},
	}
	for _, fs := range strings.Split(spec, ",") {
		var hz, depth float64
		if _, err := fmt.Sscanf(fs, "%g:%g", &hz, &depth); err != nil {
			t.Fatal(err)
		}
		cfg := channel.NarrowFM
		cfg.SNRdB = 15
		cfg.FadeHz, cfg.FadeDepth = hz, depth
		type noise struct {
			name       string
			stationary bool
			sigma      float64
		}
		noises := []noise{{"per-chunk noise (the simulator's)", false, 0}}
		for _, snr := range snrs {
			noises = append(noises, noise{fmt.Sprintf("stationary noise %g dB under an unfaded frame", snr),
				true, b2RMS(cpcm) / math.Pow(10, snr/20)})
		}
		for _, nz := range noises {
			res := make([][]b2Got, len(arms))
			var wg sync.WaitGroup
			sem := make(chan struct{}, 6)
			var mu sync.Mutex
			for ai, a := range arms {
				for _, seed := range seeds {
					wg.Add(1)
					go func() {
						defer wg.Done()
						sem <- struct{}{}
						defer func() { <-sem }()
						stream, slots := b2Stream(a.a, a.b, per, seed)
						g := b2Run(stream, slots, a.first, a.second, b2Opt{cfg: cfg, seed: seed, chunk: chunk,
							stationary: nz.stationary, sigma: nz.sigma})
						mu.Lock()
						// seeds in order: index by seed
						if res[ai] == nil {
							res[ai] = make([]b2Got, per*len(seeds))
						}
						copy(res[ai][int(seed-seeds[0])*per:], g)
						mu.Unlock()
					}()
				}
			}
			wg.Wait()
			n := per * len(seeds)
			t.Logf("== fade %g Hz depth %g, %s, %d transmissions an arm", hz, depth, nz.name, n)
			for ai, a := range arms {
				var f, s int
				for _, g := range res[ai] {
					if g.first {
						f++
					}
					if g.second {
						s++
					}
				}
				t.Logf("   %-14s first frame %3d   second frame %3d", a.name, f, s)
			}
			// Paired: the second frame behind a first frame against the same
			// second frame behind silence, split by the first frame's fate.
			pair := func(title string, with, without int) {
				var both, onlyWith, onlyWithout, neither [2]int
				for i := 0; i < n; i++ {
					k := 0
					if res[with][i].first {
						k = 1
					}
					x, y := res[with][i].second, res[without][i].second
					switch {
					case x && y:
						both[k]++
					case x:
						onlyWith[k]++
					case y:
						onlyWithout[k]++
					default:
						neither[k]++
					}
				}
				for k, lbl := range []string{"first frame lost   ", "first frame decoded"} {
					t.Logf("   %s | %s: second decoded both ways %3d, only behind the frame %3d, only behind silence %3d, neither %3d",
						title, lbl, both[k], onlyWith[k], onlyWithout[k], neither[k])
				}
			}
			pair("ID+CON vs sil+CON", 0, 1)
			pair("CON+ID vs sil+ID ", 3, 5)
		}
	}
}
