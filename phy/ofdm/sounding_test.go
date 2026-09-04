package ofdm

import (
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy"
)

// The sounding replaces four independently-mutable accessors with one atomic
// value, and these tests pin the properties the design leans on: it is
// emitted whole, it survives a payload death with its measurements intact,
// its level tap is taken before the smoother, and Reset invalidates it.

func TestSoundingIsEmittedWholeAndInvalidatedByReset(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()

	if _, ok := rx.Sounding(); ok {
		t.Fatal("a fresh receiver claims to hold a measurement")
	}

	var serials []uint64
	for i := 0; i < 2; i++ {
		pcm, err := w.Modulate(payload(64, int64(i)))
		if err != nil {
			t.Fatal(err)
		}
		if got := rx.Process(pad(pcm)); len(got) != 1 {
			t.Fatalf("frame %d did not decode on a perfect wire", i)
		}
		snd, ok := rx.Sounding()
		if !ok {
			t.Fatalf("frame %d decoded and no sounding was published", i)
		}
		serials = append(serials, snd.Serial)

		lo, hi, n := w.Profile().Carriers()
		if snd.Stage != phy.StagePayload {
			t.Errorf("frame %d: stage = %v, want StagePayload", i, snd.Stage)
		}
		if snd.ProfName != w.Profile().Name() || snd.CarLo != lo || snd.CarHi != hi {
			t.Errorf("frame %d: geometry %s %d..%d does not match the profile %s %d..%d",
				i, snd.ProfName, snd.CarLo, snd.CarHi, w.Profile().Name(), lo, hi)
		}
		if len(snd.LevelDB) != n || len(snd.MERdB) != n || len(snd.Pilot) != n {
			t.Fatalf("frame %d: arrays are %d/%d/%d long for %d carriers",
				i, len(snd.LevelDB), len(snd.MERdB), len(snd.Pilot), n)
		}
		if snd.ModeName != "QPSK-1/2" || snd.ModeBits != 2 || snd.Rate34 {
			t.Errorf("frame %d: mode %s/%d/%v does not describe the frame",
				i, snd.ModeName, snd.ModeBits, snd.Rate34)
		}
		if !snd.SNRValid {
			t.Errorf("frame %d: SNR invalid on a clean decode", i)
		}
		if snd.Blocks.Total == 0 {
			t.Errorf("frame %d: no block map on a decoded frame", i)
		}
		for b, ok := range snd.Blocks.OK {
			if !ok {
				t.Errorf("frame %d: block %d reported failed on a perfect wire", i, b)
			}
		}
	}
	if serials[1] <= serials[0] {
		t.Errorf("serial did not advance between frames: %d then %d", serials[0], serials[1])
	}

	// Reset must invalidate: after our own transmission there is no current
	// measurement, which is the guarantee the scalar accessors never gave —
	// r.snrDB is written once on success and survives Reset by design.
	rx.Reset()
	if _, ok := rx.Sounding(); ok {
		t.Error("Reset did not invalidate the sounding; a stale measurement would be reported as current")
	}
}

// The frames whose payloads die are the soundings that matter most: their MER
// and block map are complete and valid — both are written before the
// all-blocks-verified gate — and they describe exactly the path on which
// frames are dying. This is the measurement the 2026-08-08 fault needed:
// DataPort decoded 0 of 4 that day, and every death was silent.
func TestPayloadDeathStillCarriesACompleteSounding(t *testing.T) {
	const frames = 6
	w, err := NewWaveformProfile("QAM16-1/2", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	_, _, nCar := DataPort.Carriers()

	headers, payloads := 0, 0
	for n := 0; n < frames; n++ {
		pcm, err := w.Modulate(payload(64, int64(n)))
		if err != nil {
			t.Fatal(err)
		}
		// The mic-path recipe from micpath_test.go: the coupling network at
		// both ends, corner high enough for the model to bite. Dispersion
		// past the cyclic prefix kills payloads while headers survive.
		cfg := channel.HandheldMic
		cfg.PassbandLowHz = 1000
		cfg.Seed = int64(n + 1)
		tx := channel.New(cfg, sampleRate).Apply(pad(pcm))
		rxCfg := cfg
		rxCfg.NoNoise, rxCfg.SNRdB, rxCfg.ClockPPM, rxCfg.FreqOffsetHz = true, 0, 0, 0
		dirty := channel.New(rxCfg, sampleRate).Apply(tx)

		rx := w.NewRx()
		for off := 0; off < len(dirty); off += 4800 {
			rx.Process(dirty[off:min(off+4800, len(dirty))])
		}
		snd, ok := rx.Sounding()
		if !ok {
			continue
		}
		switch snd.Stage {
		case phy.StagePayload:
			payloads++
		case phy.StageHeader:
			headers++
			if len(snd.MERdB) != nCar {
				t.Fatalf("header-stage sounding carries %d MER entries for %d carriers",
					len(snd.MERdB), nCar)
			}
			if snd.Blocks.Total == 0 {
				t.Fatal("header-stage sounding carries no block map; the corroboration locator needs it")
			}
			bad := 0
			for _, ok := range snd.Blocks.OK {
				if !ok {
					bad++
				}
			}
			if bad == 0 {
				t.Error("header stage with every block verified: the stages have come apart")
			}
		}
	}
	if headers == 0 {
		t.Fatalf("no header-stage sounding in %d frames through a dispersive path "+
			"(%d decoded fully); the failure measurements this feature exists for are being lost",
			frames, payloads)
	}
}

// The level tap is the RAW channel estimate. A deliberate band-edge roll-off
// must show in the median-referenced level of a single sounding — this is
// what makes "heard" printable next to "clean" from the very first frame.
func TestSoundingLevelTapShowsTheBandEdge(t *testing.T) {
	w, err := NewWaveform("BPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := w.Modulate(payload(64, 1))
	if err != nil {
		t.Fatal(err)
	}
	cfg := channel.Config{NoNoise: true, PassbandHighHz: 2400, Seed: 1}
	dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))

	rx := w.NewRx()
	rx.Process(dirty)
	snd, ok := rx.Sounding()
	if !ok {
		t.Fatal("no sounding through a 2400 Hz low-pass")
	}
	med := medianOf(snd.LevelDB)
	top := snd.LevelDB[len(snd.LevelDB)-1] - med
	if top > -3 {
		t.Errorf("top carrier reads %+.1f dB against its own mid-band through a low-pass "+
			"that attenuates it; the raw level tap is not seeing the channel", top)
	}
}
