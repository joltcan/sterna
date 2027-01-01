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
// 05108a3).
//
// The convention is written on phy.Sounding's two fields, which had no
// comment at all, so that somebody implementing phy could not know which
// sign to report (review of 2026-12-28): CFOHz positive is a spectrum that
// arrived moved up, ClockPPM positive a frame that took fewer of the
// receiver's samples than were sent. Those are channel.Config's signs as
// the simulator applies them, read off a tone put through it: +20 Hz
// brings 1000 Hz out at 1020, and +1000 ppm brings 48000 samples out as
// 47952. (channel.Config's comment called that a receiver whose clock runs
// fast, until it was corrected on 2026-12-28. A converter that runs fast
// makes more samples of a second, not fewer, so the words here and there
// are about samples.) The channel is what the readings are held to
// here. Measured on the cases below, QAM16-3/4 on
// three profiles: the carrier within 0.04 Hz on a clean path with one
// offset or with 1000 ppm beside 20 Hz, 0.30 Hz at 200 ppm beside -20 Hz,
// 0.34 Hz at 22 dB; the clock within 3.6 ppm. So the bars of 1 Hz and
// 15 ppm are about the sign and the scale, not the estimators' noise.
func TestReportedClockAndCarrierOffsetsFollowTheChannel(t *testing.T) {
	// Both signs of both in the first two, which are what -race runs, and
	// at the specification's 1000 ppm (20.9.1(8)): at 200 ppm a clock
	// reading scaled by 1.05 is 10 ppm out and inside the bar.
	cases := []channel.Config{
		{NoNoise: true, ClockPPM: -1000, FreqOffsetHz: 20},
		{NoNoise: true, ClockPPM: 1000, FreqOffsetHz: -20},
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
