package link

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sync"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// How often a call's CONNECT is decoded, offline: a real CONNECT through the
// anyradio modem and one simulated path, at the two bottom rungs, alone and
// behind an identification in the same transmission.
//
// It is the cheap half of the call comparison (callrung_ab_test.go is the
// real-time half): no stations, no clock, so the machine's load does not
// reach it. It answers two questions, and the tables it printed on 2026-12-27
// are what the commits that decided them cite.
//
// Does the bottom rung buy a call anything? STERNA_CALLRUNG_CAL=points runs
// 82 path points, 100 CONNECTs a cell: 52 decoded everything at both rungs, 3
// nothing, and over the other 27 BPSK-1/2 was decoded 4058 times in 5400 and
// QPSK-1/2 4098. No point put BPSK-1/2 ahead by more than 1.4 standard errors
// (166 against 155 of 200, white noise at -6 dB); two put QPSK-1/2 ahead by
// more (a fade at 3 Hz to a depth of 0.99: 34 against 7 of 200; at 1 Hz to
// 0.9: 152 against 128). =humseeds runs the hum over twenty draws of its
// fundamental and phases, 50 CONNECTs each: at +1 dB BPSK-1/2 557 of 1000
// and QPSK-1/2 565, at +2 dB 304 and 270.
//
// That table said no, and it was wrong, because its noise stops at -6 dB,
// where both rungs still decode nearly everything. =cliff (2026-12-28) goes
// on down to where noise ends a CONNECT, 200 a rung a point on both
// profiles, and there the bottom rung holds 2 to 3 dB longer: anyradio
// through the narrow-FM path 72 against 49 at -9 dB, 40 against 4 at -10 dB,
// 9 against 0 at -11 dB; dataport 49 and 5, 21 and 0, 4 and 0; white noise
// the same shape a decibel higher. The receiver's counters beside each cell
// say which half failed: the header, which is the same at every rung, fails
// as often at both, and of the frames whose header was read QPSK-1/2 lost
// the payload of 31 and 40 at -10 and -9 dB where BPSK-1/2 lost 2 and none.
// The commit that had put every CONNECT of a call at QPSK-1/2 on the first
// table was reverted on this one and on whole calls (callrung_ab_test.go).
//
// Does sharing a transmission with an identification cost the CONNECT?
// =share runs fifteen marginal paths, 400 CONNECTs a cell at QPSK-1/2: alone
// 3599 of 6000, behind an identification 3466. The eight fading paths carry
// the difference (1865 against 1744 of 3200); the other seven do not (1734
// against 1722 of 2800).
//
// Not all of that difference is the company's. The two cells put the CONNECT
// at different places against the fade and draw different noise. phy/ofdm
// TestBurstPair, which keeps it in one place and sends it behind the
// identification and behind silence of the identification's length, found
// none on seven of the eight fading paths (1751 and 1750 of 2800); on the
// eighth (3 Hz to a depth of 0.99: 70 against 37 here, 71 against 46 there)
// the receiver's gate was ending the burst at the fade's null inside the
// frame, more often behind another frame. Measured on the receiver of
// 2026-12-29, before and after that was corrected (ofdm holdGate), this
// table reads alone 3641 and 3799 of 6000 and behind an identification 3514
// and 3722: the fading paths 1906 and 2064, and 1792 and 2000, that cell 70
// and 177, and 37 and 197; the others alike before and after, 1735 and 1722.
// The rest was the receiver too: at a frame's stated end it searched for the
// frame again, and refused a start that had come in a fade. With such a frame
// tried where its header was read (ofdm tryKnown, 2026-12-29) this table reads
// alone 3971 of 6000 and behind an identification 3997: the fading paths 2235
// and 2274, the others 1736 and 1723. The paired table reads 2202 and 2274.
//
// A cell is the receiver's own stream decoder (Rx.Process), not a station's:
// no squelch, no carrier sense, no turnaround. Those are in the other file.

type crPoint struct {
	name string
	cfg  channel.Config
	hum  float64 // the 100 Hz lines against one carrier's power, dB; 0 is none
}

func crCallFrames(t *testing.T) (id, connect []byte) {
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
	return id, connect
}

// crDecoded sends n transmissions at mode through p, each a CONNECT, or an ID
// and then a CONNECT 50 ms apart as the radio batches them, and counts the
// CONNECTs and the IDs the receiver hands up. The channel is fed in 100 ms
// chunks, then the receiving card's -60 dBFS floor, as the cable does.
func crDecoded(t *testing.T, p crPoint, mode string, n int, seed int64, withID bool) (connects, ids int) {
	t.Helper()
	connects, ids, _ = crDecodedBy(t, abWaveformAt(t, mode), p, n, seed, withID)
	return connects, ids
}

// crGate is what the receiver's own counters say of a cell: the bursts its
// energy gate opened on, the headers that failed their check and the frames
// whose header was read and whose payload was not (ofdm.Rx has the three).
type crGate struct{ bursts, headerFails, undecoded int }

// crDecodedBy is crDecoded through a waveform already on its rung, of either
// profile, with the receiver's counters.
func crDecodedBy(t *testing.T, w *ofdm.Waveform, p crPoint, n int, seed int64, withID bool) (connects, ids int, g crGate) {
	t.Helper()
	id, connect := crCallFrames(t)
	cpcm, err := w.Modulate(connect)
	if err != nil {
		t.Fatal(err)
	}
	ipcm, err := w.Modulate(id)
	if err != nil {
		t.Fatal(err)
	}
	var hum *humComb
	if p.hum != 0 {
		hum = newHumComb(seed, frameRMS(t, "QAM16-3/4"), p.hum)
	}
	rng := rand.New(rand.NewSource(seed))
	stream := make([]int16, audio.SampleRate)
	for i := 0; i < n; i++ {
		var tx []int16
		if withID {
			tx = append(tx, ipcm...)
			tx = append(tx, make([]int16, 2400)...)
		}
		tx = append(tx, cpcm...)
		tx = append(tx, make([]int16, 2400)...)
		if hum != nil {
			tx = hum.add(tx)
		}
		stream = append(stream, tx...)
		// Not a whole number of chunks, so the transmissions land at
		// different places against a fade and against the chunking.
		stream = append(stream, make([]int16, 48*(500+rng.Intn(300)))...)
	}
	stream = append(stream, make([]int16, audio.SampleRate)...)
	cfg := p.cfg
	cfg.Seed = seed
	ch := channel.New(cfg, audio.SampleRate)
	floor := newLCGNoise(uint64(seed) + 1) //nolint:gosec // a seed
	rx := w.NewRx()
	for lo := 0; lo < len(stream); lo += 4800 {
		out := ch.Apply(stream[lo:min(lo+4800, len(stream))])
		for i := range out {
			out[i] = clamp16(float64(out[i]) + floor.next()*0.001*32767)
		}
		for _, f := range rx.Process(out) {
			switch {
			case bytes.Equal(f, connect):
				connects++
			case bytes.Equal(f, id):
				ids++
			}
		}
	}
	return connects, ids, crGate{rx.Bursts(), rx.HeaderFails(), rx.Undecoded()}
}

func crNoisePoints(snrs ...float64) (ps []crPoint) {
	for _, snr := range snrs {
		c := channel.NarrowFM
		c.SNRdB = snr
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm snr %g", snr), cfg: c})
	}
	return ps
}

func crWhitePoints(snrs ...float64) (ps []crPoint) {
	for _, snr := range snrs {
		ps = append(ps, crPoint{name: fmt.Sprintf("white snr %g 120ppm", snr),
			cfg: channel.Config{SNRdB: snr, ClockPPM: 120}})
	}
	return ps
}

func crHumPoints(dbs ...float64) (ps []crPoint) {
	for _, h := range dbs {
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm hum %+g dB", h), cfg: channel.NarrowFM, hum: h})
	}
	return ps
}

type crFade struct{ hz, depth float64 }

func crFadePoints(fades ...crFade) (ps []crPoint) {
	for _, f := range fades {
		c := channel.NarrowFM
		c.SNRdB = 15
		c.FadeHz, c.FadeDepth = f.hz, f.depth
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm snr 15 fade %g Hz depth %g", f.hz, f.depth), cfg: c})
	}
	return ps
}

type crBurst struct {
	p   float64
	n   int
	amp float64
}

func crBurstPoints(bursts ...crBurst) (ps []crPoint) {
	for _, b := range bursts {
		c := channel.NarrowFM
		c.BurstProb, c.BurstLen, c.BurstAmp = b.p, b.n, b.amp
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm bursts p=%g len=%d amp=%g", b.p, b.n, b.amp), cfg: c})
	}
	return ps
}

// crEveryPoint is the 82 points of the rung question: each kind of
// impairment the channel has, swept from harmless to hopeless.
func crEveryPoint() []crPoint {
	nfm := channel.NarrowFM
	ps := crNoisePoints(-6, -4, -3, -2, -1, 0.1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 22)
	ps = append(ps, crWhitePoints(-6, -4, -3, -2, -1, 0.1, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11, 12, 14)...)
	for _, clip := range []float64{0.135, 0.08, 0.05, 0.03, 0.02, 0.01} {
		c := nfm
		c.SNRdB, c.ClipLevel = 15, clip
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm snr 15 clip %g", clip), cfg: c})
	}
	ps = append(ps, crHumPoints(-11.25, -6, -3, -1.5, 0.01, 1, 2, 3, 6, 9)...)
	ps = append(ps, crBurstPoints(crBurst{0.00002, 480, 0.3}, crBurst{0.00005, 480, 0.3},
		crBurst{0.0001, 480, 0.3}, crBurst{0.0002, 240, 0.3}, crBurst{0.0001, 2400, 0.2},
		crBurst{0.0005, 96, 0.5})...)
	ps = append(ps, crFadePoints(crFade{1, 0.9}, crFade{3, 0.9}, crFade{3, 0.99}, crFade{8, 0.9},
		crFade{8, 0.99}, crFade{20, 0.95})...)
	for _, off := range []float64{20, 40, 60, 90} {
		c := nfm
		c.FreqOffsetHz = off
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm offset %g Hz", off), cfg: c})
	}
	for _, evm := range []float64{14, 11, 9, 7, 5} {
		c := nfm
		c.EVMFloorDB = evm
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm evm floor %g dB", evm), cfg: c})
	}
	for _, ppm := range []float64{400, 1000, 2000} {
		c := nfm
		c.ClockPPM = ppm
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm clock %g ppm", ppm), cfg: c})
	}
	for _, r := range []float64{10, 20, 30} {
		c := nfm
		c.RumbleDB = r
		ps = append(ps, crPoint{name: fmt.Sprintf("narrowfm rumble %+g dB", r), cfg: c})
	}
	return ps
}

// TestCallRungCalibration prints one of the three tables; see the top of this
// file. It asserts nothing.
func TestCallRungCalibration(t *testing.T) {
	switch os.Getenv("STERNA_CALLRUNG_CAL") {
	case "":
		t.Skip("set STERNA_CALLRUNG_CAL=points, humseeds or share for an offline table of a call's CONNECT (minutes)")

	case "points":
		// Each rung alone on seed 11 and behind an ID on seed 12, 100 each.
		const n = 100
		ps := crEveryPoint()
		type cell struct{ bAlone, bID, qAlone, qID int }
		cells := make([]cell, len(ps))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for i, p := range ps {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				c := &cells[i]
				c.bAlone, _ = crDecoded(t, p, "BPSK-1/2", n, 11, false)
				c.bID, _ = crDecoded(t, p, "BPSK-1/2", n, 12, true)
				c.qAlone, _ = crDecoded(t, p, "QPSK-1/2", n, 11, false)
				c.qID, _ = crDecoded(t, p, "QPSK-1/2", n, 12, true)
			}()
		}
		wg.Wait()
		var all, none, marginal, b, q int
		for i, p := range ps {
			c := cells[i]
			cb, cq := c.bAlone+c.bID, c.qAlone+c.qID
			z := 0.0
			if pool := float64(cb+cq) / (4 * n); pool > 0 && pool < 1 {
				z = float64(cb-cq) / (2 * n) / math.Sqrt(2*pool*(1-pool)/(2*n))
			}
			t.Logf("%-44s BPSK-1/2 alone %3d/%d behind an ID %3d/%d   QPSK-1/2 alone %3d/%d behind an ID %3d/%d   (BPSK less QPSK, in standard errors: %+.1f)",
				p.name, c.bAlone, n, c.bID, n, c.qAlone, n, c.qID, n, z)
			switch {
			case cb == 2*n && cq == 2*n:
				all++
			case cb == 0 && cq == 0:
				none++
			default:
				marginal++
				b, q = b+cb, q+cq
			}
		}
		t.Logf("%d points: %d decoded everything at both rungs, %d nothing; over the other %d, BPSK-1/2 %d/%d and QPSK-1/2 %d/%d",
			len(ps), all, none, marginal, b, 2*n*marginal, q, 2*n*marginal)

	case "humseeds":
		// The hum's lines move with its fundamental and its phases, which
		// the seed draws: twenty of them, 50 CONNECTs alone at each rung.
		nfm := channel.NarrowFM
		nfm.ClockPPM = 0
		for _, db := range []float64{1, 2} {
			p := crPoint{name: fmt.Sprintf("hum %+g dB", db), cfg: nfm, hum: db}
			var tb, tq, n int
			for seed := int64(1); seed <= 20; seed++ {
				b, _ := crDecoded(t, p, "BPSK-1/2", 50, seed, false)
				q, _ := crDecoded(t, p, "QPSK-1/2", 50, seed, false)
				tb, tq, n = tb+b, tq+q, n+50
				t.Logf("%s seed %2d: CONNECT alone BPSK-1/2 %2d/50  QPSK-1/2 %2d/50", p.name, seed, b, q)
			}
			t.Logf("%s all seeds: BPSK-1/2 %d/%d  QPSK-1/2 %d/%d", p.name, tb, n, tq, n)
		}

	case "share":
		// At the calling rung, seeds 21 to 24, 100 transmissions each way.
		ps := crFadePoints(crFade{0.5, 0.9}, crFade{1, 0.9}, crFade{1, 0.99}, crFade{3, 0.9},
			crFade{3, 0.99}, crFade{8, 0.9}, crFade{8, 0.99}, crFade{20, 0.95})
		fades := len(ps)
		ps = append(ps, crHumPoints(0.01, 1, 2, 3)...)
		ps = append(ps, crNoisePoints(-6)...)
		ps = append(ps, crWhitePoints(-6)...)
		ps = append(ps, crBurstPoints(crBurst{0.0005, 96, 0.5})...)
		const per, seeds = 100, 4
		var alone, shared [2]int // fading paths, the others
		for i, p := range ps {
			var a, s, idok int
			for seed := int64(21); seed < 21+seeds; seed++ {
				x, _ := crDecoded(t, p, "QPSK-1/2", per, seed, false)
				y, z := crDecoded(t, p, "QPSK-1/2", per, seed, true)
				a, s, idok = a+x, s+y, idok+z
			}
			k := 1
			if i < fades {
				k = 0
			}
			alone[k], shared[k] = alone[k]+a, shared[k]+s
			t.Logf("%-44s CONNECT alone %3d/%d   behind an ID %3d/%d   (that ID %3d/%d)",
				p.name, a, per*seeds, s, per*seeds, idok, per*seeds)
		}
		nf, no := fades*per*seeds, (len(ps)-fades)*per*seeds
		t.Logf("fading paths: alone %d/%d, behind an ID %d/%d; the others: alone %d/%d, behind an ID %d/%d; all: alone %d/%d, behind an ID %d/%d",
			alone[0], nf, shared[0], nf, alone[1], no, shared[1], no,
			alone[0]+alone[1], nf+no, shared[0]+shared[1], nf+no)

	case "cliff":
		// Where noise ends a CONNECT, which the points table stops short of:
		// its lowest noise point, -6 dB, still decodes nearly everything.
		// Seeds 31 and 32, 100 CONNECTs alone each, both profiles, with the
		// receiver's own counters, because a loss down here may be the
		// energy gate never opening and not the rung (ALPHA-READINESS.md).
		snrs := []float64{-6, -7, -8, -9, -10, -11, -12}
		ps := append(crNoisePoints(snrs...), crWhitePoints(snrs...)...)
		for _, prof := range []struct {
			name string
			p    *ofdm.Profile
		}{{"anyradio", ofdm.AnyRadio}, {"dataport", ofdm.DataPort}} {
			for _, p := range ps {
				var got [2]int
				var gate [2]crGate
				for k, mode := range []string{"BPSK-1/2", "QPSK-1/2"} {
					w, err := ofdm.NewWaveformProfile(mode, prof.p)
					if err != nil {
						t.Fatal(err)
					}
					for seed := int64(31); seed <= 32; seed++ {
						c, _, g := crDecodedBy(t, w, p, 100, seed, false)
						got[k] += c
						gate[k].bursts += g.bursts
						gate[k].headerFails += g.headerFails
						gate[k].undecoded += g.undecoded
					}
				}
				t.Logf("%-8s %-26s BPSK-1/2 %3d/200 (bursts %3d, header fails %3d, payload fails %3d)   QPSK-1/2 %3d/200 (bursts %3d, header fails %3d, payload fails %3d)",
					prof.name, p.name, got[0], gate[0].bursts, gate[0].headerFails, gate[0].undecoded,
					got[1], gate[1].bursts, gate[1].headerFails, gate[1].undecoded)
			}
		}

	default:
		t.Fatalf("STERNA_CALLRUNG_CAL=%q: want points, humseeds, share or cliff", os.Getenv("STERNA_CALLRUNG_CAL"))
	}
}
