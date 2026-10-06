package ofdm

import (
	"bytes"
	"math"
	"math/rand"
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

// A frame whose payload dies is one measurement, however often it is tried.
// The radio reads Sounding after every Process call, as this test does, and
// folds each new serial into the path report's window, so every retry of one
// dead frame took another of its sixteen places: the per-carrier picture, the
// verdict and the frame count leaned toward the failures by however many
// tries each had. On birch's recording of a 2026-10-06 sweep, ten failed
// frames published seventeen soundings and the path report counted 47 frames
// where 40 had been sent.
//
// How often a dead frame is tried depends on its length and the chunking. A
// streaming scan that finds no frame to decode starts its next look eight
// symbols back, for a preamble that straddles where it stopped, so a frame
// short enough to lie in that overlap is tried again once streamRetryGrowth
// more audio has come; and a settled pass often tries it once more when the
// region ends. A 28-byte QAM64-3/4 frame, 7.4 symbols, is streamed twice at
// the finer chunkings and then settled; a 28-byte QPSK-3/4 frame, 11.4, is
// streamed once and settled. Both are here, each the last frame of its
// key-up, as every frame of that sweep was.
//
// The third case, a dead frame inside a key-up whose next frame decodes, pins
// that the payload count, Undecoded and the forgetting of a passed frame hold
// there too. It cannot catch a duplicate: with the deduplication switched off
// it still reads one header-stage sounding at every chunking, because where
// the dead frame is tried again the next frame's sounding is published later
// in the same call.
func TestAFailedFrameIsOneSoundingHoweverOftenItIsTried(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	noise := func(n int, sigma float64) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(math.Round(rng.NormFloat64() * sigma))
		}
		return out
	}
	// One 28-byte frame, its payload overwritten with noise at its own level,
	// then 200 ms of the carrier's tail at the noise of a quieted receiver,
	// then quiet.
	lastOfKeyUp := func(mode string) (*Waveform, []int16) {
		w, err := NewWaveformProfile(mode, AnyRadio)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := w.Modulate(bytes.Repeat([]byte{0x5a}, 28))
		if err != nil {
			t.Fatal(err)
		}
		var acc float64
		for _, s := range pcm {
			acc += float64(s) * float64(s)
		}
		rms := math.Sqrt(acc / float64(len(pcm)))
		for i := rampLen + 4*symLen; i < len(pcm)-rampLen; i++ {
			pcm[i] = int16(math.Round(rng.NormFloat64() * rms))
		}
		var air []int16
		air = append(air, noise(sampleRate, 40)...)
		air = append(air, pcm...)
		air = append(air, noise(sampleRate/5, 500)...)
		air = append(air, noise(sampleRate, 40)...)
		return w, air
	}
	short, shortAir := lastOfKeyUp("QAM64-3/4")
	long, longAir := lastOfKeyUp("QPSK-3/4")
	inside, keyUp, _ := keyUpWithAFailedMiddleFrame(t)

	for _, c := range []struct {
		name            string
		w               *Waveform
		air             []int16
		header, payload int
	}{
		{"a 7.4-symbol frame", short, shortAir, 1, 0},
		{"an 11.4-symbol frame", long, longAir, 1, 0},
		{"a frame the next one's decode moves past", inside, keyUp, 1, 2},
	} {
		for _, chunk := range []int{256, 1024, 4800} {
			rx := c.w.NewRx()
			var last uint64
			stages := map[phy.Stage]int{}
			for i := 0; i < len(c.air); i += chunk {
				rx.Process(c.air[i:min(i+chunk, len(c.air))])
				if snd, ok := rx.Sounding(); ok && snd.Serial != last {
					last = snd.Serial
					stages[snd.Stage]++
				}
			}
			if stages[phy.StageHeader] != c.header || stages[phy.StagePayload] != c.payload {
				t.Errorf("%s, %d-sample chunks: %d header-stage and %d payload-stage soundings, want %d and %d",
					c.name, chunk, stages[phy.StageHeader], stages[phy.StagePayload], c.header, c.payload)
			}
			if u := rx.Undecoded(); u != 1 {
				t.Errorf("%s, %d-sample chunks: Undecoded() = %d, want 1", c.name, chunk, u)
			}
			if len(rx.soundedAt) != 0 {
				t.Errorf("%s, %d-sample chunks: still remembers %d sounded frames the scan has passed",
					c.name, chunk, len(rx.soundedAt))
			}
		}
	}
}

// Holding a dead frame's measurement against the spurious candidates tried
// around it must not hold it against the next transmission. With an open
// squelch the region never settles, so the dead frame can stay ahead of the
// scan until pendingBurstMax, 90 s, releases the region; a later frame whose
// header fails is new information, level-only as it is, and must still become
// the newest sounding as it did before. A review replay found the dead frame
// held for 33 s across seven transmissions when every candidate was held
// back.
func TestALaterTransmissionStillDisplacesADeadFramesSounding(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(3))
	air := make([]float64, 9*sampleRate)
	for i := range air {
		sigma := 300.0 // open-squelch hiss, loud enough to keep the region pending
		if i < sampleRate {
			sigma = 40
		}
		air[i] = rng.NormFloat64() * sigma
	}
	// Overwrite symbols [from, to) of a frame with noise at its own level, and
	// add it to the air at the given second.
	put := func(at float64, from, to int) {
		pcm, err := w.Modulate(bytes.Repeat([]byte{0x33}, 96))
		if err != nil {
			t.Fatal(err)
		}
		var acc float64
		for _, s := range pcm {
			acc += float64(s) * float64(s)
		}
		rms := math.Sqrt(acc / float64(len(pcm)))
		for i := rampLen + from*symLen; i < min(rampLen+to*symLen, len(pcm)-rampLen); i++ {
			pcm[i] = int16(math.Round(rng.NormFloat64() * rms))
		}
		o := int(at * sampleRate)
		for i, s := range pcm {
			air[o+i] += float64(s)
		}
	}
	put(2, 4, math.MaxInt32) // header reads, payload dies
	put(6, 3, 4)             // the next transmission: its header symbol is lost
	pcm := make([]int16, len(air))
	for i, v := range air {
		pcm[i] = int16(math.Max(-32768, math.Min(32767, math.Round(v))))
	}

	rx := w.NewRx()
	var dead uint64
	for i := 0; i < len(pcm); i += 4800 {
		rx.Process(pcm[i:min(i+4800, len(pcm))])
		snd, ok := rx.Sounding()
		if i+4800 == 5*sampleRate {
			if !ok || snd.Stage != phy.StageHeader {
				t.Fatalf("by 5 s the dead frame's measurement is not the newest sounding (stage %v)", snd.Stage)
			}
			dead = snd.Serial
		}
	}
	if snd, _ := rx.Sounding(); snd.Serial == dead {
		t.Errorf("the transmission at 6 s published nothing: the dead frame's sounding (serial %d) "+
			"is still the newest", dead)
	}
}
