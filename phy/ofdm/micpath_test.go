package ofdm

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The microphone path: the audio route most operators actually have, and the
// one no channel preset modelled until channel.HandheldMic.

// Does the simulator reproduce the finding that cost a day on the air?
//
// Two handhelds, two AIOCs, BPSK-1/2, August 2026: the narrow profile decoded
// 0 frames of 4 and the mic profile decoded 4, on a signal so strong the bottom
// carriers arrived 10 dB hotter than mid-band. The cause was dispersion, not
// level — a microphone path's high-pass corner spreads group delay past the
// cyclic prefix, and inter-symbol interference is not something more signal can
// fix.
//
// Two things had to be right before the model showed it at all, and both are
// worth keeping in view when reading any screening run.
//
// The coupling network is applied at BOTH ends, because that is where it is in
// the hardware: into the transmitting radio's microphone input and out of the
// receiving radio's speaker. Modelling one end models half the dispersion, and
// with half of it nothing failed at any corner up to 1 kHz.
//
// And the corner is set well above a nominal 300 Hz. That is an admission
// rather than a tuning knob: at a physically honest 300 Hz this model decodes
// everything, and the real path demonstrably does not. Measured here at
// QAM16-1/2, narrow falls to 7/8 at a 500 Hz corner, 2/8 at 800 and 0/8 at
// 1000, while the mic profile holds 8/8 throughout. BPSK-1/2 survives every
// corner tried, where on the air it did not survive at all.
//
// So the simulator now shows the mechanism and understates its severity. A
// clean screening run through channel.HandheldMic is evidence that a waveform
// is not obviously broken on a handheld; it is not evidence that it works, and
// the residual gap between this and 0-of-4 on the air is not yet explained.
func TestTheSimulatorReproducesTheMicPathFinding(t *testing.T) {
	const mode = "QAM16-1/2"
	const frames = 8
	// See above: the honest 300 Hz shows nothing, so the separation is
	// demonstrated where the model does bite.
	const corner = 1000.0

	type result struct {
		name    string
		profile *Profile
		decoded int
	}
	results := []result{{"narrow", DataPort, 0}, {"mic", AnyRadio, 0}}

	for i := range results {
		r := &results[i]
		w, err := NewWaveformProfile(mode, r.profile)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < frames; n++ {
			sent := payload(64, int64(n))
			pcm, err := w.Modulate(sent)
			if err != nil {
				t.Fatal(err)
			}
			cfg := channel.HandheldMic
			cfg.PassbandLowHz = corner
			cfg.Seed = int64(n + 1)
			tx := channel.New(cfg, sampleRate).Apply(pad(pcm))
			rxCfg := cfg
			rxCfg.NoNoise, rxCfg.SNRdB, rxCfg.ClockPPM, rxCfg.FreqOffsetHz = true, 0, 0, 0
			dirty := channel.New(rxCfg, sampleRate).Apply(tx)
			for _, got := range feed(w.NewRx(), dirty, 4800) {
				if bytes.Equal(got, sent) {
					r.decoded++
					break
				}
			}
		}
		lo, hi, n := r.profile.Carriers()
		t.Logf("%-6s (carriers %d..%d, %d of them, up to %.0f Hz): %d of %d frames "+
			"through a mic path at both ends", r.name, lo, hi, n, r.profile.TopHz(),
			r.decoded, frames)
	}

	narrow, mic := results[0].decoded, results[1].decoded
	if mic <= narrow {
		t.Errorf("through a %.0f Hz mic path at both ends the mic profile decoded "+
			"%d of %d and narrow decoded %d: the simulator no longer separates them, "+
			"so a screening run through it says nothing about a handheld",
			corner, mic, frames, narrow)
	}
	if mic < frames*3/4 {
		t.Errorf("the mic profile decoded only %d of %d through the path it exists "+
			"for; on the air it decoded 4 of 4", mic, frames)
	}
}

// Calibration for channel.HandheldMic: where does a mic path's low corner
// actually start defeating the narrow profile? Logs, does not assert.
func TestCalibrateTheMicPathCorner(t *testing.T) {
	if os.Getenv("STERNA_CALIBRATE") == "" {
		t.Skip("set STERNA_CALIBRATE=1 to sweep the mic-path corner")
	}
	const frames = 8
	for _, mode := range []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2"} {
		for _, corner := range []float64{300, 400, 500, 600, 800, 1000} {
			line := fmt.Sprintf("%-10s corner %4.0f Hz:", mode, corner)
			for _, pr := range []struct {
				name string
				p    *Profile
			}{{"narrow", DataPort}, {"mic", AnyRadio}} {
				w, err := NewWaveformProfile(mode, pr.p)
				if err != nil {
					t.Fatal(err)
				}
				ok := 0
				for n := 0; n < frames; n++ {
					sent := payload(64, int64(n))
					pcm, err := w.Modulate(sent)
					if err != nil {
						t.Fatal(err)
					}
					// Both ends: a mic path into the transmitting radio and a
					// speaker path out of the receiving one. Applying it once
					// models half the hardware.
					cfg := channel.HandheldMic
					cfg.PassbandLowHz = corner
					cfg.Seed = int64(n + 1)
					tx := channel.New(cfg, sampleRate).Apply(pad(pcm))
					rxCfg := cfg
					rxCfg.NoNoise, rxCfg.SNRdB, rxCfg.ClockPPM, rxCfg.FreqOffsetHz = true, 0, 0, 0
					dirty := channel.New(rxCfg, sampleRate).Apply(tx)
					for _, got := range feed(w.NewRx(), dirty, 4800) {
						if bytes.Equal(got, sent) {
							ok++
							break
						}
					}
				}
				line += fmt.Sprintf("  %s %d/%d", pr.name, ok, frames)
			}
			t.Log(line)
		}
	}
}

// Sub-audible rumble, and which profiles survive it.
//
// Measured off a Baofeng handheld through an AIOC: 96.1% of the received power
// below 100 Hz, 0.3% in the profile's own band — about 25 dB of rumble over
// signal, peaking at -1.7 dBFS while the wanted carriers sat at -54. Nothing
// in the band was wrong. The converter's headroom was being spent on energy no
// carrier occupies, and because acquisition is a time-domain correlation it
// swamped the sync peak long before the FFT could separate it by frequency.
// One frame of four decoded; filtering the same recording gave four of four.
//
// The receiver now high-passes, but only where the profile leaves room: the
// filter has group delay of its own near its corner, and on a profile whose
// lowest carrier is close to it that delay smears the very carriers it was
// meant to protect. So this test states both halves — anyradio is immune and
// dataport is not — because the second half is a real limitation of the
// default's alternative and not something to discover on the air twice.
func TestRumbleIsSurvivedOnlyWhereTheProfileLeavesRoomToFilter(t *testing.T) {
	const frames = 8
	const mode = "QPSK-1/2"

	for _, tc := range []struct {
		p       *Profile
		wantMin int
		why     string
	}{
		{AnyRadio, frames, "starts at 1031 Hz, so a 515 Hz high-pass is clear of the band"},
		{DataPort, 0, "starts at 375 Hz and cannot be filtered without smearing itself"},
	} {
		w, err := NewWaveformProfile(mode, tc.p)
		if err != nil {
			t.Fatal(err)
		}
		ok := 0
		for n := 0; n < frames; n++ {
			sent := payload(64, int64(n))
			pcm, err := w.Modulate(sent)
			if err != nil {
				t.Fatal(err)
			}
			cfg := channel.Config{SNRdB: 30, RumbleDB: 25, Seed: int64(n + 1)}
			dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))
			for _, got := range feed(w.NewRx(), dirty, 4800) {
				if bytes.Equal(got, sent) {
					ok++
					break
				}
			}
		}
		t.Logf("%-9s under 25 dB of rumble: %d of %d — %s", tc.p.Name(), ok, frames, tc.why)
		if tc.p == AnyRadio && ok < tc.wantMin {
			t.Errorf("%s decoded %d of %d under rumble the receiver is supposed to "+
				"filter out; that filter is why this profile is the default",
				tc.p.Name(), ok, frames)
		}
	}
}
