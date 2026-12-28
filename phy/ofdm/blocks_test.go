package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy"
)

// Blocks() says which blocks of the last frame verified, and says the same
// as the sounding.
//
// SPEC 20.9.1 has a receiver expose each block's CRC status to the layer
// above. The sounding's copy is held by the sounding tests; the accessor's
// was read by one log line, and reported every block of every frame failed
// with no test noticing (audit of 2026-12-27). Nothing in the product calls
// it today, which is why this is short: a clean frame is all blocks good, a
// frame whose payload died names the block that died, and both times the
// accessor and the sounding agree block for block.
//
// Agreement alone is two copies of one slice, and a status wrong at its
// source passes it: every block after the first marked verified did (review
// of 2026-12-28). So the dead block is chosen. The frame interleaver gives
// each block a few adjacent carriers through every symbol, the first block
// at the bottom of the band and the last at the top (SPEC 20.8.2), which is
// there so that something narrow costs a block and not the frame. Four
// tones on the top four data carriers, or the bottom four, each at 0.3 of
// the frame's RMS (2 to 6 dB over one carrier, by profile), kill the block that
// rides there: the header, spread over every carrier, still reads, and
// every other block verifies.
//
// The path with no low end is kept beside it: of its two blocks it is the
// first that dies and the second that verifies, on each of the five frames
// in six that die there (arm64, and built for amd64).
func TestBlocksAgreesWithTheFrameAndTheSounding(t *testing.T) {
	agree := func(what string, rx *Rx, snd phy.Sounding) {
		t.Helper()
		if b := rx.Blocks(); b.Total != snd.Blocks.Total || !slices.Equal(b.OK, snd.Blocks.OK) {
			t.Errorf("%s: Blocks() is %v of %d and the sounding's %v of %d", what, b.OK, b.Total, snd.Blocks.OK, snd.Blocks.Total)
		}
	}
	for _, p := range Profiles() {
		w, err := NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		want := payload(w.MaxPayload()-5, 91) // the last block part used
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		rx := w.NewRx()
		if got := rx.Process(pad(pcm)); len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Fatalf("%s: a clean frame decoded as %d frames", p.name, len(got))
		}
		b := rx.Blocks()
		if nb := (len(want) + blockBytes - 1) / blockBytes; b.Total != nb || len(b.OK) != nb || slices.Contains(b.OK, false) {
			t.Errorf("%s: a clean frame of %d blocks reads Blocks() %v of %d", p.name, nb, b.OK, b.Total)
		}
		if snd, ok := rx.Sounding(); !ok {
			t.Errorf("%s: a clean frame left no sounding", p.name)
		} else {
			agree(p.name+", a clean frame", rx, snd)
		}
	}

	// One block killed on purpose, at either end of the band.
	for _, sc := range []struct {
		prof *Profile
		top  bool
	}{{AnyRadio, true}, {DataPort, true}, {DataPort, false}, {DataPortWide, true}, {DataPortWide, false}} {
		w, err := NewWaveformProfile("QPSK-1/2", sc.prof)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := w.Modulate(payload(w.MaxPayload()-5, 92))
		if err != nil {
			t.Fatal(err)
		}
		var rms float64
		for _, v := range pcm {
			rms += float64(v) * float64(v)
		}
		rms = math.Sqrt(rms / float64(len(pcm)))
		// Carrier 0 and the top one are pilots; the four next to it.
		first, where := 1, "bottom"
		if sc.top {
			first, where = sc.prof.nCar-5, "top"
		}
		for c := 0; c < 4; c++ {
			hz := float64(sc.prof.carLo+first+c) * sampleRate / fftN
			for i := range pcm {
				pcm[i] += int16(0.3 * rms * math.Sin(2*math.Pi*hz*float64(i)/sampleRate+float64(c)))
			}
		}
		rx := w.NewRx()
		got := feed(rx, pad(pcm), 4800)
		snd, ok := rx.Sounding()
		what := fmt.Sprintf("%s, four tones on the %s data carriers", sc.prof.name, where)
		if len(got) != 0 || !ok || snd.Stage != phy.StageHeader {
			t.Errorf("%s: %d frames delivered, sounding %v at stage %v; want a header read and a payload that failed", what, len(got), ok, snd.Stage)
			continue
		}
		agree(what, rx, snd)
		b := rx.Blocks()
		dead := 0
		if sc.top {
			dead = b.Total - 1
		}
		for i, ok := range b.OK {
			if ok == (i == dead) {
				t.Errorf("%s: Blocks() reads %v, want block %d alone dead", what, b.OK, dead)
				break
			}
		}
		if b.Total < 4 || len(b.OK) != b.Total {
			t.Errorf("%s: Blocks() reads %d statuses for %d blocks, want a frame of four blocks or more", what, len(b.OK), b.Total)
		}
	}

	// A payload that dies behind a header that does not: the dispersive
	// path of TestPayloadDeathStillCarriesACompleteSounding.
	w, err := NewWaveformProfile("QAM16-1/2", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	died := 0
	for n := 0; n < 6; n++ {
		pcm, err := w.Modulate(payload(64, int64(n)))
		if err != nil {
			t.Fatal(err)
		}
		cfg := channel.HandheldMic
		cfg.PassbandLowHz = 1000
		cfg.Seed = int64(n + 1)
		tx := channel.New(cfg, sampleRate).Apply(pad(pcm))
		back := cfg
		back.NoNoise, back.SNRdB, back.ClockPPM, back.FreqOffsetHz = true, 0, 0, 0
		rx := w.NewRx()
		got := feed(rx, channel.New(back, sampleRate).Apply(tx), 4800)
		snd, ok := rx.Sounding()
		if !ok || snd.Stage != phy.StageHeader {
			continue
		}
		died++
		if len(got) != 0 {
			t.Errorf("frame %d: delivered with its sounding at the header stage", n)
		}
		agree("a frame whose payload died", rx, snd)
		if b := rx.Blocks(); !slices.Equal(b.OK, []bool{false, true}) {
			t.Errorf("frame %d: not delivered over a path with no low end, and Blocks() reads %v, want the first block dead and the second verified", n, b.OK)
		}
	}
	if died == 0 {
		t.Fatal("no payload died on the dispersive path, so the failed half of this test showed nothing")
	}
}
