package ofdm

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// After this station's own keyup the gate's floor falls onto the radio's
// switchover silence and stays there, so the gate takes the hiss that follows
// as one long pending region and the scan examines everything. That looks
// like waste — on 2026-09-28 it held a station's buffer at up to a minute of
// hiss and cost about twice the CPU per second of audio — and it is not: it is
// the only thing that finds a reply whose frames sit at the hiss level and
// whose carrier's lead was hidden behind our own transmission.
//
// Measured on alder (AIOC, squelch open) in senderside g2m-900-8bb2c11 of
// 2026-09-25, after the receive highpass: hiss at -38.5 dBFS; alder's own keyed
// floor at -52 (a departure below the hiss, so the departure gate cannot tell
// it from a far carrier); 50 ms of -88 as its radio switched back to
// receive; and birch's data group already on the air, its frames at the hiss
// level over a carrier quieted to -60 in the 50 ms gaps between them. With
// the floor kept on the hiss instead (the departure gate left to find
// replies) the first copies of DATA 2 and 3 were lost in 18 of 20 replays —
// 10 of 12 whole-file alignments and all 8 live — where the collapsed floor
// delivers them in all 20, and they came through only as the retransmission
// some 24 s later: the frames never clear a threshold 13 dB over the hiss,
// and no gap between them is a shortest frame long, which is what opens the
// departure gate. Over 42 kept captures of 21 two-station runs that prototype
// lost 120 of the collapsed floor's deliveries, 119 of them on alder, and
// gained none the collapsed floor misses.
// Keeping the chain's silence and the departures out of the floor, without
// touching how the departure gate opens and closes, loses them here too, in
// all three shapes.
func TestFramesAtTheHissLevelAfterOurOwnKeyupAreDecoded(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{bytes.Repeat([]byte{0x5a}, w.MaxPayload()), bytes.Repeat([]byte{0xa5}, w.MaxPayload())}
	var frames [][]int16
	for _, p := range want {
		f, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, f)
	}
	const (
		hiss, turn, carrier, mute = -38.5, -88.0, -60.0, -91.0
		chunk                     = 4800
	)
	ms := func(n int) int { return n * sampleRate / 1000 }
	for _, shape := range []struct {
		name  string
		keyed int     // ms of our own keyed floor the receiver is handed
		level float64 // and its level
		reset bool    // as the live loop does after unkey
	}{
		{"the whole recording", 2500, -52, false},
		{"live, after Reset", 300, -52, true},
		// birch's keyed floor, the chain's own silence rather than a
		// departure: a station built like birch, hearing a partner as loud
		// as birch is at alder.
		{"a keyed floor at the chain's silence, live", 300, -83, true},
	} {
		for a := 0; a < sweep(6); a++ {
			what := fmt.Sprintf("%s, chunk grid moved %d samples", shape.name, a*480)
			rng := rand.New(rand.NewSource(int64(a + 101)))
			rx := w.NewRx()
			if got := feed(rx, levelAt(rng, 3*sampleRate+a*480, hiss), chunk); len(got) != 0 {
				t.Fatalf("%s: the hiss decoded as %d frames", what, len(got))
			}
			if shape.reset {
				rx.Reset()
			}
			var air []int16
			air = append(air, levelAt(rng, ms(shape.keyed), shape.level)...)
			air = append(air, levelAt(rng, ms(50), turn)...)
			// The frame the far station was already sending when our
			// receiver came back: its start is gone, and what is left is
			// hiss-level audio nothing can decode.
			air = append(air, levelAt(rng, ms(600), hiss)...)
			var ends []int
			for _, f := range frames {
				air = append(air, levelAt(rng, ms(50), carrier)...)
				air = append(air, onCarrier(rng, f, hiss, carrier)...)
				ends = append(ends, len(air))
			}
			air = append(air, levelAt(rng, ms(200), carrier)...)
			air = append(air, levelAt(rng, ms(900), mute)...)
			air = append(air, levelAt(rng, sampleRate, hiss)...)

			var got [][]byte
			var at []int
			for i := 0; i < len(air); i += chunk {
				e := min(i+chunk, len(air))
				for _, f := range rx.Process(air[i:e]) {
					got = append(got, f)
					at = append(at, e)
				}
			}
			wantInOrderAndPrompt(t, what, rx, want, got, at, ends)
		}
	}
}
