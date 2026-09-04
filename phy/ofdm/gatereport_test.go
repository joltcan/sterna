package ofdm

import (
	"bytes"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// What the gate counters have to mean, because a diagnostic that is merely
// plausible is worse than none: it will be believed.
//
// They exist to separate three ways a receiver can hear audio and return
// nothing, which from outside look identical — the frame counter stops in all
// three. A station on the bench went deaf for thirty to fifty seconds at a
// time with a signal arriving at -16 dBFS, and the log could not say which of
// the three it was. See the private archive, deaf-receiver-2026-08-16.
//
// So: silence must not count as a burst, a real burst must, and the floor
// must report itself as unlearned until it has measured a channel.
func TestTheGateCountersSayWhichKindOfDeafness(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("a fresh receiver has gated nothing and holds no measured floor", func(t *testing.T) {
		rx := w.NewRx()
		if n := rx.Bursts(); n != 0 {
			t.Errorf("a receiver that has seen no samples reports %d bursts", n)
		}
		if _, learned := rx.Floor(); learned {
			t.Error("a receiver that has seen no samples claims a measured floor")
		}
	})

	// Hiss rather than digital silence, because that is what a radio
	// delivers and because the gate treats the two differently on purpose:
	// blocks below the plausibility limit are a capture chain glitch, not a
	// channel, and the floor refuses to learn from them.
	t.Run("an idle channel is not a burst", func(t *testing.T) {
		rx := w.NewRx()
		idle := hiss(192000, 7) // 4 s
		for i := 0; i < len(idle); i += 4800 {
			rx.Process(idle[i:min(i+4800, len(idle))])
		}
		if n := rx.Bursts(); n != 0 {
			t.Errorf("four seconds of noise floor were gated as %d bursts; the "+
				"counter would then say 'signal arriving' on an idle channel", n)
		}
		floor, learned := rx.Floor()
		if !learned {
			t.Error("four seconds of hiss did not teach the floor anything")
		}
		// The floor is reported on Level's scale, and the units are worth an
		// assertion because getting them wrong is silent: the first version
		// returned the gate's internal mean-square and a station logged a
		// noise floor of "+19.2 dBFS", nine times full scale.
		if floor <= 0 || floor >= 1 {
			t.Errorf("floor %v is not a normalised amplitude; as dBFS that reads "+
				"%.1f, and a noise floor at or above full scale cannot happen",
				floor, 20*math.Log10(max(floor, 1e-12)))
		}
		if lvl := rx.Level(); floor > lvl {
			t.Errorf("floor %v sits above the measured level %v on an idle "+
				"channel, so nothing could ever be gated", floor, lvl)
		}
	})

	t.Run("a frame is a burst, and it decodes", func(t *testing.T) {
		rx := w.NewRx()
		want := bytes.Repeat([]byte("gate"), 32)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		// Floor first, then the frame, then floor again — all through one
		// channel. A receiver handed a burst as its first sample learns its
		// floor from inside the signal, which is its own bug and not this
		// one; see docs/DEAD-ENDS.md.
		full := make([]int16, 0, 96000+len(pcm)+96000)
		full = append(full, make([]int16, 96000)...)
		full = append(full, pcm...)
		full = append(full, make([]int16, 96000)...)
		full = channel.New(quietChannel(), 48000).Apply(full)

		var got [][]byte
		for i := 0; i < len(full); i += 4800 {
			got = append(got, rx.Process(full[i:min(i+4800, len(full))])...)
		}
		if n := rx.Bursts(); n < 1 {
			t.Fatalf("a frame arrived and the gate counted %d bursts", n)
		}
		if len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Fatalf("gated %d bursts but decoded %d frames; the counters would "+
				"then be describing a receiver that is not working",
				rx.Bursts(), len(got))
		}
		// The pairing is the whole diagnostic: bursts moving with frames
		// standing still is what "gated but could not acquire" looks like,
		// and that must be distinguishable from this.
		if rx.Undecoded() != 0 {
			t.Errorf("a clean frame reported %d undecoded", rx.Undecoded())
		}
	})
}

// hiss is a receiver's idle noise: what a squelch-open FM radio hands the
// capture when nobody is transmitting. Seeded, so a failure reproduces.
func hiss(n int, seed int64) []int16 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(rng.NormFloat64() * 82)
	}
	return out
}

func quietChannel() channel.Config {
	cfg := channel.NarrowFM
	cfg.SNRdB = 25
	return cfg
}
