package fsk

import (
	"bytes"
	"math"
	"testing"
)

// What a frame is on the air, against the numbers in the package comment:
// 48000 Hz, 1200 baud, bit 0 at 1200 Hz and bit 1 at 2400 Hz, most
// significant bit first, 24 octets of 0x55, the sync word 0x2DD4, a 16-bit
// length, the payload, the CRC, then three symbols of postamble for the
// closing ramp to land on.
//
// No test looked at the audio. Every test of this waveform runs the
// transmitter into the receiver of the same build, so the two tones could
// change places, the level could go to full scale (it is 0.55 so that a hot
// sound card setting does not clip), the click ramp could go, and all of it
// passed. So could the postamble, which is here because of a failure on the
// air: with the closing ramp on the frame's own last symbols, every frame
// whose CRC ended 0,1 was lost. TestFrameEndsIntoNoise was written for that
// and still passes without the postamble; the assertion that holds it is the
// one below, that every symbol of the frame proper leaves at full level.
func TestTheBurstIsTheWaveformDescribed(t *testing.T) {
	payload := []byte{0x00, 0xFF, 0xA5, 0x3C, 'h', 'e', 'j'}
	s, err := New().Modulate(payload)
	if err != nil {
		t.Fatal(err)
	}

	// The octets whose value the layout fixes without a CRC: all but the
	// last two of the frame.
	known := bytes.Repeat([]byte{0x55}, 24)
	known = append(known, 0x2D, 0xD4, 0x00, byte(len(payload)))
	known = append(known, payload...)
	frameSymbols := (len(known) + 2) * 8

	if want := (frameSymbols + 3) * 40; len(s) != want {
		t.Fatalf("the burst is %d samples; %d frame symbols and 3 of postamble at 40 samples each is %d", len(s), frameSymbols, want)
	}

	// A full-level symbol of either tone holds a whole number of cycles, so
	// its energy is 40 * (0.55*32767)^2 / 2.
	const full = 40 * (0.55 * 32767) * (0.55 * 32767) / 2
	energy := func(sym []int16) (e float64) {
		for _, v := range sym {
			e += float64(v) * float64(v)
		}
		return e
	}

	// The opening ramp is 2 ms, 96 samples: it is spent on the first three
	// symbols of preamble, which exist to be expendable.
	if e := energy(symbolAt(s, 0)); e > 0.1*full {
		t.Errorf("the first symbol goes out at %.0f%% of full energy; the burst must fade in, or it clicks", 100*e/full)
	}
	for k := 3; k < frameSymbols; k++ {
		if e := energy(symbolAt(s, k)); math.Abs(e-full) > 0.02*full {
			t.Fatalf("symbol %d of %d goes out at %.1f%% of full energy; every symbol of the frame proper must leave at 0.55 of full scale, the closing ramp included",
				k, frameSymbols, 100*e/full)
		}
	}
	for i, v := range s {
		if v > 18022 || v < -18022 {
			t.Fatalf("sample %d is %d; the burst peaks at 0.55 of full scale, 18022", i, v)
		}
	}
	// The closing ramp lands on the postamble, and ends at nothing.
	if e := energy(symbolAt(s, frameSymbols+2)); e > 0.5*full {
		t.Errorf("the last postamble symbol goes out at %.0f%% of full energy; the burst must fade out", 100*e/full)
	}
	if last := s[len(s)-1]; last > 200 || last < -200 {
		t.Errorf("the burst ends at sample value %d, a step", last)
	}

	// The tones. The two are orthogonal over a symbol, so the one not sent
	// holds almost nothing.
	for k := 3; k < len(known)*8; k++ {
		bit := known[k/8]&(0x80>>uint(k%8)) != 0
		sent, other := 1200.0, 2400.0
		if bit {
			sent, other = 2400.0, 1200.0
		}
		sym := symbolAt(s, k)
		if es, eo := toneEnergy(sym, sent), toneEnergy(sym, other); es < 100*eo {
			t.Fatalf("symbol %d carries bit %v of octet %d (%#02x) and should be %v Hz; energy there %.3g, at %v Hz %.3g",
				k, bit, k/8, known[k/8], sent, es, other, eo)
		}
	}
	for k := frameSymbols; k < frameSymbols+2; k++ {
		if sym := symbolAt(s, k); toneEnergy(sym, 1200) < 100*toneEnergy(sym, 2400) {
			t.Errorf("postamble symbol %d is not the 1200 Hz tone", k-frameSymbols)
		}
	}
}

// FrameDuration is what the link layer plans with: how many frames fit a
// transmission, when an acknowledgement is overdue. phy.Modem promises it is
// the airtime of Modulate's output, and for this modem nothing compared the
// two: the radio tests that use it take it as the yardstick. A figure that
// left out the preamble, sync, length and CRC passed the tree.
//
// Compared in samples, to within one: the duration goes through a float and
// is truncated to a nanosecond.
func TestFrameDurationIsTheModulatedLength(t *testing.T) {
	m := New()
	for _, n := range []int{0, 1, 64, 1024} {
		s, err := m.Modulate(make([]byte, n))
		if err != nil {
			t.Fatal(err)
		}
		if want := ((24+2+2+n+2)*8 + 3) * 40; len(s) != want {
			t.Errorf("%d octets modulate to %d samples, want %d", n, len(s), want)
		}
		claimed := m.FrameDuration(n).Seconds() * 48000
		if math.Abs(claimed-float64(len(s))) > 1 {
			t.Errorf("FrameDuration(%d) = %v, which is %.1f samples; Modulate produced %d",
				n, m.FrameDuration(n), claimed, len(s))
		}
	}
}
