package ofdm

import (
	"bytes"
	"math"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// The clock and carrier offsets a receiver reports are the channel's, in
// sign and in size.
//
// Nothing read them but log lines. Sounding.CFOHz and Sounding.ClockPPM go
// out in the probe report a station sends the far end (internal/probe) and
// into the station's own log, and they are how somebody finds which of two
// sound cards is the fast one or which radio is off frequency: a sign the
// wrong way round sends them to the wrong station. Either sign could be
// turned, at the accessors and in the sounding, with every test in the
// package passing and the recordings present (audit of 2026-12-27; again at
// 14845bc).
//
// The convention is the one channel.Config states, which is the only place
// one is written down: ClockPPM positive is a receiver whose clock runs
// fast, FreqOffsetHz positive is a spectrum moved up. Measured at 14845bc
// over two modes and three profiles, clean paths: the carrier within 0.05 Hz
// (0.4 with 200 ppm beside it) and the clock within 6 ppm, so the bars of
// 1 Hz and 15 ppm are about the sign and the scale, not the estimators'
// noise.
func TestReportedClockAndCarrierOffsetsFollowTheChannel(t *testing.T) {
	// Both signs of both in the first two, which are what -race runs.
	cases := []channel.Config{
		{NoNoise: true, ClockPPM: -200, FreqOffsetHz: 20},
		{NoNoise: true, ClockPPM: 200, FreqOffsetHz: -20},
		{NoNoise: true, ClockPPM: 1000},
		{NoNoise: true, ClockPPM: -1000},
		{NoNoise: true, FreqOffsetHz: 5},
		{NoNoise: true, FreqOffsetHz: -5},
		{SNRdB: 22, Seed: 1, ClockPPM: 200, FreqOffsetHz: 20},
		{SNRdB: 22, Seed: 1, ClockPPM: -200, FreqOffsetHz: -20},
		{NoNoise: true},
	}
	for _, p := range Profiles() {
		w, err := NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		want := payload(w.MaxPayload(), 81)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases[:sweep(len(cases))] {
			rx := w.NewRx()
			got := rx.Process(channel.New(c, sampleRate).Apply(pad(pcm)))
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				t.Errorf("%s at %+.0f ppm and %+.0f Hz: decoded %d frames, want the one sent", p.name, c.ClockPPM, c.FreqOffsetHz, len(got))
				continue
			}
			snd, ok := rx.Sounding()
			if !ok {
				t.Errorf("%s at %+.0f ppm and %+.0f Hz: a decoded frame left no sounding", p.name, c.ClockPPM, c.FreqOffsetHz)
				continue
			}
			for _, v := range []struct {
				name      string
				got, want float64
				within    float64
			}{
				{"CFOHz()", rx.CFOHz(), c.FreqOffsetHz, 1},
				{"Sounding.CFOHz", snd.CFOHz, c.FreqOffsetHz, 1},
				{"ClockPPM()", rx.ClockPPM(), c.ClockPPM, 15},
				{"Sounding.ClockPPM", snd.ClockPPM, c.ClockPPM, 15},
			} {
				if math.IsNaN(v.got) || math.Abs(v.got-v.want) > v.within {
					t.Errorf("%s at %+.0f ppm and %+.0f Hz: %s = %+.2f, want %+.0f within %.0f",
						p.name, c.ClockPPM, c.FreqOffsetHz, v.name, v.got, v.want, v.within)
				}
			}
		}
	}
}
