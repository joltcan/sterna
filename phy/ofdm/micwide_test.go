package ofdm

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Can the microphone profile be widened upward, and is it safe as the default
// everywhere?
//
// The mic profile stops at 2672 Hz because it inherited narrow's top. A voice
// path passes to about 3000, so there may be carriers to reclaim — and the
// pilot congruence allows 22..64 (43 carriers, top at exactly 3000 Hz) and
// 22..71 (50 carriers, 3328 Hz) as well as today's 22..57 (36).
//
// Two questions, because a default has to answer both: does a wider mic
// profile survive a real microphone path, and does the mic profile survive a
// data port — since a profile mismatch is not negotiated and costs the whole
// link, one profile has to work on every kind of hardware or the default is a
// coin toss.
func TestHowFarUpTheMicProfileCanReach(t *testing.T) {
	if os.Getenv("STERNA_MICWIDE") == "" {
		t.Skip("set STERNA_MICWIDE=1 to explore widening the mic profile")
	}
	const frames = 8

	cands := []*Profile{
		newProfile("mic", 22, 57, "NARROW"),
		newProfile("mic64", 22, 64, "NARROW"),
		newProfile("mic71", 22, 71, "NARROW"),
	}
	// narrow for reference: it is what mic replaced and what a data port would
	// otherwise use.
	cands = append(cands, DataPort)

	micPath := func(cfg channel.Config, corner float64) channel.Config {
		cfg.PassbandLowHz, cfg.PassbandHighHz = corner, 3000
		return cfg
	}

	type chn struct {
		name string
		make func(seed int64) (channel.Config, bool) // cfg, applyBothEnds
	}
	channels := []chn{
		{"data port  ", func(s int64) (channel.Config, bool) {
			c := channel.GoodFM
			c.Seed = s
			return c, false
		}},
		{"mic 300 Hz ", func(s int64) (channel.Config, bool) {
			c := micPath(channel.HandheldMic, 300)
			c.Seed = s
			return c, true
		}},
		{"mic 1000 Hz", func(s int64) (channel.Config, bool) {
			c := micPath(channel.HandheldMic, 1000)
			c.Seed = s
			return c, true
		}},
	}

	for _, mode := range []string{"QPSK-3/4", "QAM16-3/4", "QAM64-3/4"} {
		t.Logf("--- %s ---", mode)
		for _, ch := range channels {
			line := fmt.Sprintf("  %-11s", ch.name)
			for _, p := range cands {
				w, err := NewWaveformProfile(mode, p)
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
					cfg, both := ch.make(int64(n + 1))
					dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))
					if both {
						rx := cfg
						rx.NoNoise, rx.SNRdB, rx.ClockPPM, rx.FreqOffsetHz = true, 0, 0, 0
						dirty = channel.New(rx, sampleRate).Apply(dirty)
					}
					for _, got := range feed(w.NewRx(), dirty, 4800) {
						if bytes.Equal(got, sent) {
							ok++
							break
						}
					}
				}
				_, _, nc := p.Carriers()
				line += fmt.Sprintf("  %s(%d) %d/%d", p.Name(), nc, ok, frames)
			}
			t.Log(line)
		}
	}
}

// The top corner is where a widened mic profile is exposed, and the model is
// known to be optimistic, so it is worth pushing. mic64's highest carrier sits
// at exactly 3000 Hz; a handheld whose voice filter turns over lower than
// nominal would take it out while leaving today's 2672 Hz profile alone.
func TestWhereAWidenedMicProfileBreaksAtTheTop(t *testing.T) {
	if os.Getenv("STERNA_MICWIDE") == "" {
		t.Skip("set STERNA_MICWIDE=1 to stress the top corner")
	}
	const frames = 8
	cands := []*Profile{
		newProfile("mic", 22, 57, "NARROW"),
		newProfile("mic64", 22, 64, "NARROW"),
	}
	for _, mode := range []string{"QAM16-3/4", "QAM64-3/4"} {
		t.Logf("--- %s ---", mode)
		for _, top := range []float64{3400, 3000, 2800, 2600, 2400} {
			line := fmt.Sprintf("  top %4.0f Hz", top)
			for _, p := range cands {
				w, err := NewWaveformProfile(mode, p)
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
					cfg := channel.HandheldMic
					cfg.PassbandHighHz, cfg.Seed = top, int64(n+1)
					dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))
					rx := cfg
					rx.NoNoise, rx.SNRdB, rx.ClockPPM, rx.FreqOffsetHz = true, 0, 0, 0
					dirty = channel.New(rx, sampleRate).Apply(dirty)
					for _, got := range feed(w.NewRx(), dirty, 4800) {
						if bytes.Equal(got, sent) {
							ok++
							break
						}
					}
				}
				_, _, nc := p.Carriers()
				line += fmt.Sprintf("   %s(%d) %d/%d", p.Name(), nc, ok, frames)
			}
			t.Log(line)
		}
	}
}
