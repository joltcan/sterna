package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"testing"
)

// A header that passes its CRC and names a mode the ladder does not have, or
// a length of nothing, is dropped without a word.
//
// SPEC 20.2 and 20.7.2 reserve mode indices 8 to 15, 20.8.4 forbids a
// length of 0, and 20.9.1(2) makes discarding both a MUST. Neither had ever
// run under a test (audit of 2026-12-27): Modulate emits modes 0 to 7 and
// refuses an empty payload, so no round trip gets there. The air does. A
// header is 16 bits under a
// 16-bit check, and of the seventeen that passed by chance in 900,000 sets
// of random cells, ten named a reserved mode or length 0 (the audit's
// refuter). Without the mode test the receiver indexes Modes past its end
// and the process dies in demod; without the length test a frame of no
// octets is handed to the layer above, which trusts a delivered frame to be
// one that was sent.
//
// So a frame is built as Modulate builds it and its header symbol replaced
// by one that says something else. The replacement is checked first with the
// frame's own mode and length, which must still decode: that the forged
// header is read at all is what gives the silence after it a meaning.

// withHeader returns the burst with its header symbol replaced by one naming
// mode index mi and length octets. The burst's scale is not kept by
// Modulate, so it is read back off the header symbol the burst already has.
func withHeader(t testing.TB, w *Waveform, burst []int16, sent, mi, length int) []int16 {
	t.Helper()
	symbol := func(mi, length int) []float64 {
		fd := make([]complex128, fftN)
		copy(fd[w.prof.carLo:], headerCells(w.prof, headerCodeword(mi, length)))
		return w.symbolTime(fd, clipThreshold(w.mode.Bits))
	}
	at := rampLen + 3*symLen
	was := symbol(w.modeIdx, sent)
	var num, den float64
	for i, v := range was {
		num += v * float64(burst[at+i])
		den += v * v
	}
	sc := num / den
	for i, v := range was {
		if d := math.Abs(v*sc - float64(burst[at+i])); d > 1 {
			t.Fatalf("sample %d of the header symbol is %.1f from the one this test builds: it no longer builds a header as Modulate does", i, d)
		}
	}
	out := append([]int16(nil), burst...)
	for i, v := range symbol(mi, length) {
		out[at+i] = int16(math.Round(v * sc))
	}
	return out
}

func TestAForbiddenHeaderIsDiscardedSilently(t *testing.T) {
	type header struct{ mode, length int }
	// One of each kind first: the race build tries those two and no more
	// (see sweep), the cases being the same arithmetic on one goroutine.
	forbidden := []header{{len(Modes), 40}, {1, 0}, {15, 0}, {len(Modes), maxFrameBytes}, {15, maxFrameBytes}}
	for mi := len(Modes) + 1; mi < 16; mi++ {
		forbidden = append(forbidden, header{mi, 40})
	}
	forbidden = forbidden[:sweep(len(forbidden))]
	for _, p := range Profiles() {
		w, err := NewWaveformProfile("QPSK-1/2", p)
		if err != nil {
			t.Fatal(err)
		}
		first, next := payload(40, 41), payload(40, 42)
		burst, err := w.Modulate(first)
		if err != nil {
			t.Fatal(err)
		}
		follow, err := w.Modulate(next)
		if err != nil {
			t.Fatal(err)
		}
		// One key-up: the frame under test, the gap frames of a key-up
		// have, and an honest frame.
		keyup := func(b []int16) []int16 {
			air := append(make([]int16, sampleRate/4), b...)
			air = append(air, make([]int16, sampleRate/20)...)
			air = append(air, follow...)
			return append(air, make([]int16, sampleRate/2)...)
		}
		hear := func(what string, air []int16, chunk int) [][]byte {
			t.Helper()
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s: the receiver panicked: %v", what, r)
				}
			}()
			return feed(w.NewRx(), air, chunk)
		}
		for _, chunk := range []int{4800, 0} {
			how := fmt.Sprintf("%s, in %d-sample chunks (0 is one call)", p.name, chunk)
			own := keyup(withHeader(t, w, burst, len(first), w.modeIdx, len(first)))
			if chunk == 0 {
				chunk = len(own)
			}
			if got := hear(how, own, chunk); len(got) != 2 || !bytes.Equal(got[0], first) || !bytes.Equal(got[1], next) {
				t.Fatalf("%s: a frame given its own header again by this test decoded as %d frames, want it and the one behind it; the forged headers below would show nothing",
					how, len(got))
			}
			for _, h := range forbidden {
				what := fmt.Sprintf("%s: a header naming mode %d and %d octets", how, h.mode, h.length)
				got := hear(what, keyup(withHeader(t, w, burst, len(first), h.mode, h.length)), chunk)
				if len(got) != 1 || !bytes.Equal(got[0], next) {
					lens := make([]int, len(got))
					for i, f := range got {
						lens[i] = len(f)
					}
					t.Errorf("%s: delivered %d frames of %v octets, want only the honest frame behind it", what, len(got), lens)
				}
			}
		}
	}
}
