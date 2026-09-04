package path

import (
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The acceptance tests of the design's §10, driven from channel.Config — the
// simulator that predicted the 2026-08-08 fault before it was seen on the air
// — through the real modulator, the real channel-estimate smoother and the
// real demodulator. Nothing here is synthetic: if the analyser only works on
// hand-built shapes, it does not work.

// realCatalogue builds the analyser's catalogue from the live profile table,
// the same way internal/radio does, so these tests also pin that the
// conversion carries the right numbers.
func realCatalogue(t *testing.T) []Profile {
	t.Helper()
	var out []Profile
	for _, p := range ofdm.Profiles() {
		lo, hi, n := p.Carriers()
		out = append(out, Profile{
			Name: p.Name(), CarLo: lo, CarHi: hi,
			Carriers: n, DataCells: p.DataCarriers(),
		})
	}
	return out
}

func testPayload(n int, seed int64) []byte {
	out := make([]byte, n)
	s := uint64(seed)*2654435761 + 1
	for i := range out {
		s = s*6364136223846793005 + 1442695040888963407
		out[i] = byte(s >> 56)
	}
	return out
}

func padPCM(pcm []int16) []int16 {
	out := make([]int16, 0, len(pcm)+48000)
	out = append(out, make([]int16, 24000)...)
	out = append(out, pcm...)
	out = append(out, make([]int16, 24000)...)
	return out
}

// soundThrough sends frames of one mode through the channel and collects the
// receiver's validated soundings — payload deaths included, exactly as the
// radio's receive-loop hook would see them.
func soundThrough(t *testing.T, mode string, frames int, mk func(seed int64) (tx, rx channel.Config)) []phy.Sounding {
	t.Helper()
	w, err := ofdm.NewWaveformProfile(mode, ofdm.DataPort)
	if err != nil {
		t.Fatal(err)
	}
	var out []phy.Sounding
	for n := 0; n < frames; n++ {
		pcm, err := w.Modulate(testPayload(64, int64(n)))
		if err != nil {
			t.Fatal(err)
		}
		txCfg, rxCfg := mk(int64(n + 1))
		dirty := channel.New(txCfg, 48000).Apply(padPCM(pcm))
		if rxCfg != (channel.Config{}) {
			// The receiving radio's own audio arm, applied without re-adding
			// the path impairments — the micpath_test recipe.
			dirty = channel.New(rxCfg, 48000).Apply(dirty)
		}
		rx := w.NewRx()
		for off := 0; off < len(dirty); off += 4800 {
			rx.Process(dirty[off:min(off+4800, len(dirty))])
		}
		if snd, ok := rx.Sounding(); ok && snd.Stage != phy.StageAcquired {
			out = append(out, snd)
		}
	}
	if len(out) < minWindow {
		t.Fatalf("%s produced %d measurable soundings of %d frames; the window needs %d",
			mode, len(out), frames, minWindow)
	}
	return out
}

func analyse(t *testing.T, cat []Profile, snds ...[]phy.Sounding) Report {
	t.Helper()
	a := NewAccumulator()
	for _, batch := range snds {
		for _, s := range batch {
			a.Add(s)
		}
	}
	return a.Report(cat)
}

// §10.1 — the on-air fault. A microphone-path high-pass whose group delay
// runs past the cyclic prefix, with a de-emphasis-style tilt keeping the
// bottom carriers at or above mid-band level, must classify GROUP DELAY and
// recommend the mic profile — and must NOT classify ROLL-OFF or WEAK, because
// both of those send the operator to the gain knob, which is exactly the
// wrong place.
func TestAcceptanceOnAirFaultClassifiesGroupDelayAndSuggestsMic(t *testing.T) {
	snds := soundThrough(t, "QAM16-1/2", 12, func(seed int64) (channel.Config, channel.Config) {
		tx := channel.HandheldMic // 300 Hz corner: dispersion, not attenuation
		tx.PassbandTiltDB = -8    // de-emphasis bow: band edges hot, like the real path
		tx.Seed = seed
		rx := tx
		rx.NoNoise, rx.SNRdB, rx.ClockPPM, rx.FreqOffsetHz = true, 0, 0, 0
		return tx, rx
	})
	rep := analyse(t, realCatalogue(t), snds)

	if rep.Verdict == VerdictRollOff || rep.Verdict == VerdictWeak {
		t.Fatalf("verdict = %s: the fault of 2026-08-08 classified as a level problem again",
			rep.Verdict.Token())
	}
	if rep.Verdict != VerdictGroupDelay {
		t.Fatalf("verdict = %s, want GROUPDELAY", rep.Verdict.Token())
	}
	if rep.Suggest == nil || rep.Suggest.Prof.Name != ofdm.AnyRadio.Name() {
		got := "nothing"
		if rep.Suggest != nil {
			got = rep.Suggest.Prof.Name
		}
		t.Fatalf("suggested %s, want %s", got, ofdm.AnyRadio.Name())
	}
}

// §10.2 — roll-off, plus §10.5 — a window spanning a mode change must produce
// the same conclusion as either half alone, which is the median-referencing
// invariance of §4.1 measured through the real demodulator rather than
// asserted. A 2400 Hz low-pass kills the top of the band with level and
// quality falling together; no catalogue profile avoids the narrow profile's
// top carriers, so the honest answer is "no fit" plus the usable run's edges.
func TestAcceptanceRollOffAtTheTopAndModeChangeInvariance(t *testing.T) {
	mk := func(seed int64) (channel.Config, channel.Config) {
		return channel.Config{
			SNRdB: 14, ClockPPM: 120, EVMFloorDB: 26,
			PassbandHighHz: 2400, Seed: seed,
		}, channel.Config{}
	}
	qpsk := soundThrough(t, "QPSK-1/2", 12, mk)
	qam := soundThrough(t, "QAM16-3/4", 12, mk)
	cat := realCatalogue(t)

	whole := analyse(t, cat, qpsk, qam)
	halfA := analyse(t, cat, qpsk)
	halfB := analyse(t, cat, qam)

	for name, rep := range map[string]Report{"both modes": whole, "QPSK alone": qpsk2rep(halfA), "QAM16 alone": halfB} {
		if rep.Verdict != VerdictRollOff {
			t.Fatalf("%s: verdict = %s, want ROLLOFF", name, rep.Verdict.Token())
		}
		if rep.Suggest != nil {
			t.Fatalf("%s: suggested %s; no catalogue profile avoids the top of the band",
				name, rep.Suggest.Prof.Name)
		}
		if !rep.NoFit {
			t.Fatalf("%s: no profile fits and the report does not say so", name)
		}
		if rep.UsableHiHz > 2600 || rep.UsableHiHz < 1800 {
			t.Errorf("%s: usable run ends at %.0f Hz through a 2400 Hz low-pass", name, rep.UsableHiHz)
		}
	}
}

// qpsk2rep exists only to keep the map literal above readable.
func qpsk2rep(r Report) Report { return r }

// §10.3 — distortion: a flat passband with an overdriven transmitter must
// classify DISTORTION at QAM16 and above — flat depression, path reporting
// clean — and nothing below QAM16, where the clip floor already dominates and
// the verdict is suppressed.
//
// The impairment is ClipLevel, not the section's EVMFloorDB, and the
// difference is the whole discriminator: the simulator's EVM floor is random
// per-sample noise, so the reference pair measures it as path noise and SNR
// falls right alongside MER — no instrument can, or should, call that
// distortion. Overdeviation, the fault DISTORTION names, is the deterministic
// limiter: identical in both reference copies, cancelled by the SNR
// measurement by construction, so the path reads clean while the cells read
// ruined. Measured here: clip at 0.22 of full scale reads SNR 47 dB against a
// median MER of 19.
// ClipLevel 0.22 is severe against this waveform's own conservative -8 dBFS
// peak (about 0.4 of full scale) — levels above ~0.4 never clip it at all.
func TestAcceptanceDistortionAtQAM16AndNothingBelow(t *testing.T) {
	mk := func(seed int64) (channel.Config, channel.Config) {
		return channel.Config{SNRdB: 30, ClockPPM: 120, ClipLevel: 0.22, Seed: seed}, channel.Config{}
	}
	cat := realCatalogue(t)

	if rep := analyse(t, cat, soundThrough(t, "QAM16-3/4", 12, mk)); rep.Verdict != VerdictDistortion {
		t.Fatalf("QAM16-3/4 through an EVM floor: verdict = %s, want DISTORTION", rep.Verdict.Token())
	} else if rep.Suggest != nil {
		t.Fatal("DISTORTION produced a profile suggestion; no profile change helps an overdriven transmitter")
	}
	if rep := analyse(t, cat, soundThrough(t, "QPSK-1/2", 12, mk)); rep.Verdict != VerdictNone {
		t.Fatalf("QPSK-1/2 through the same floor: verdict = %s, want none (suppressed below QAM16)",
			rep.Verdict.Token())
	}
}

// §10.4 — a clean channel must classify nothing and recommend nothing. No
// verdict is a valid outcome and must be reachable with a full window, or the
// analyser is an alarm that is always ringing.
func TestAcceptanceCleanChannelClassifiesNothing(t *testing.T) {
	snds := soundThrough(t, "QAM16-1/2", 12, func(seed int64) (channel.Config, channel.Config) {
		return channel.Config{SNRdB: 15, ClockPPM: 120, EVMFloorDB: 30, Seed: seed}, channel.Config{}
	})
	rep := analyse(t, realCatalogue(t), snds)
	if rep.Window < minWindow {
		t.Fatalf("only %d soundings survived the gates on a clean channel", rep.Window)
	}
	if rep.Verdict != VerdictNone {
		t.Fatalf("verdict = %s on a clean channel, want none", rep.Verdict.Token())
	}
	if rep.Suggest != nil || rep.NoFit {
		t.Fatal("a clean channel produced a recommendation")
	}
}
