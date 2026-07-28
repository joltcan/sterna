package fsk

import (
	"fmt"
	"testing"
)

// TestFiveFrameBurst mirrors the tx/rx bring-up procedure in software: five
// frames separated by silence, streamed through the receiver in the 100 ms
// chunks the capture path actually delivers, crossing frame boundaries
// mid-chunk the way real audio does. Any stateful bug that survives one
// decode and poisons a later one shows up here. The gap lengths sweep down
// to well under the shortest -interval anyone would use, because "works with
// long pauses, fails with short ones" is a symptom worth pinning on the
// hardware with confidence.
func TestFiveFrameBurst(t *testing.T) {
	for _, gapMS := range []int{2000, 1000, 500, 200, 50} {
		t.Run(fmt.Sprintf("gap%dms", gapMS), func(t *testing.T) {
			testBurst(t, gapMS)
		})
	}
}

// TestFrameEndsIntoNoise is the regression test for the 2026-07-28 field
// bug: the click ramp faded the frame's own final symbols, so the last CRC
// bit went out at a few percent amplitude and whatever hit the channel the
// instant the carrier dropped — open-squelch hiss, here — decided it instead
// of the transmitter. Frames whose CRC ended in the bit pair 0,1 died
// deterministically ("Hejhejhej #3" is such a payload). The frame must
// survive loud noise starting at its very last sample.
func TestFrameEndsIntoNoise(t *testing.T) {
	m := New()
	// A deterministic loud "hiss": LCG noise at the level an open squelch
	// delivers relative to the tones (comparable RMS).
	noise := func(n int, seed uint32) []int16 {
		out := make([]int16, n)
		s := seed
		for i := range out {
			s = s*1664525 + 1013904223
			out[i] = int16(int32(s>>16)%16000 - 8000)
		}
		return out
	}
	// deemph models the receive chain's 75 us de-emphasis: a single-pole
	// low-pass that both tilts the spectrum against the 2400 Hz tone and,
	// crucially, lets a strong symbol ring into a weak one. That memory is
	// what killed the ramped final CRC bit on real radios.
	deemph := func(s []int16) []int16 {
		out := make([]int16, len(s))
		const a = 0.30 // ~75 us at 48 kHz
		y := 0.0
		for i, v := range s {
			y += a * (float64(v) - y)
			out[i] = int16(y)
		}
		return out
	}
	for _, payload := range []string{"Hejhejhej #3", "Hejhejhej #7", "Hej till publiken #10", "Hejhejhej #1"} {
		for seed := uint32(1); seed <= 5; seed++ {
			s, err := m.Modulate([]byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			var stream []int16
			stream = append(stream, make([]int16, 4000)...)
			stream = append(stream, s...)
			stream = append(stream, noise(48000, seed)...) // hiss floods in at frame end
			stream = deemph(stream)
			rx := newReceiver()
			var got []string
			for i := 0; i < len(stream); i += 4800 {
				end := i + 4800
				if end > len(stream) {
					end = len(stream)
				}
				for _, f := range rx.Process(stream[i:end]) {
					got = append(got, string(f))
				}
			}
			if len(got) != 1 || got[0] != payload {
				t.Errorf("payload %q seed %d: decoded %q, want the frame back", payload, seed, got)
			}
		}
	}
}

func testBurst(t *testing.T, gapMS int) {
	m := New()
	rx := newReceiver()

	gap := make([]int16, gapMS*SampleRate/1000)
	var stream []int16
	stream = append(stream, gap...)
	for i := 1; i <= 5; i++ {
		s, err := m.Modulate([]byte(fmt.Sprintf("sterna test frame #%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, s...)
		stream = append(stream, gap...)
	}

	var got []string
	const chunk = SampleRate / 10
	for i := 0; i < len(stream); i += chunk {
		end := i + chunk
		if end > len(stream) {
			end = len(stream)
		}
		for _, f := range rx.Process(stream[i:end]) {
			got = append(got, string(f))
		}
	}

	if len(got) != 5 {
		t.Fatalf("decoded %d of 5 frames: %q", len(got), got)
	}
	for i, f := range got {
		want := fmt.Sprintf("sterna test frame #%d", i+1)
		if f != want {
			t.Errorf("frame %d: got %q, want %q", i+1, f, want)
		}
	}
}
