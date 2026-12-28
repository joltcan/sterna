package ofdm

import (
	"bytes"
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
// frame whose payload died names at least one bad, and both times the
// accessor and the sounding agree block for block.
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
		if b := rx.Blocks(); !slices.Contains(b.OK, false) {
			t.Errorf("frame %d: not delivered, and Blocks() reads %v", n, b.OK)
		}
	}
	if died == 0 {
		t.Fatal("no payload died on the dispersive path, so the failed half of this test showed nothing")
	}
}
