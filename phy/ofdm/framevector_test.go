package ofdm

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

// One whole frame, as it leaves Modulate, against bits written here.
//
// TestSpecKnownAnswerVectors holds the primitives: what the scrambler gives
// for a seed, what a header's codeword is, the pilot values. It does not hold
// their use. Which seed scrambles the header, how its codeword is wrapped on
// the carriers, which way round a QPSK cell takes its two bits, how the
// frame interleaver lays the blocks out and where the pilots sit among the
// data are all changes the modulator and the receiver can make together, and
// every round trip then still passes. What caught such a change was the
// recordings under debug/, which CI and a fresh clone do not have: the
// header's seed changed at both ends passed all seven packages without them
// (audit of 2026-12-27; at 14845bc one count in
// TestAFrameThatSharesALookWithHiss moves from 12 to 11 and fails, by the
// chance of an edge, and the race build skips it). phy is the layer written
// so that somebody else can implement it.
//
// So the cells are read back off the audio itself, with a plain FFT at each
// symbol and nothing of the receiver, and each QPSK cell's two signs are
// compared with the vector: I then Q, 1 for positive, which by SPEC 20.7.1
// is the cell's two bits in order. Signs, not samples: Go fuses a multiply
// and an add on arm64 and not on amd64, so a hash of the PCM made on one
// would fail on the other by a least significant bit. The receiver then has
// to decode the same audio, which ties its side to the same vector.
//
// The vectors were produced by this code at 14845bc and are not printed in
// docs/SPEC.md. The frame is QPSK-1/2 carrying the forty octets 0x00 to
// 0x27; the bits are the header symbol's, carrier by carrier, then each data
// symbol's with its pilot carriers left out.
var frameVectors = map[string]struct{ header, data string }{
	"anyradio": {
		header: "" +
			"101111111001011000110111001110001100111110111110011010000000000101100001",
		data: "" +
			"110011101101000110001101010110100101110010011001101010110110011100100101110111001011011010001001" +
			"110100000011000111100100100001000011000111011100101111100010010100110010111111101111111101111011" +
			"100100101001110100110100011000011101000101000100110110111000100111100100100100010010111111001100" +
			"010100000101101001010100000011110000111110100111101100001001010110101101010100111011100000100001" +
			"110000001010001110011100111110010010100010110100001001001011010110110110001001010011011011010010" +
			"101011000001100000101000001000011001011101100101101100110010111011011000111010001010110011001110" +
			"100100111110100001101010011010101101110100110111101010101111101011010110111011100111001011110010" +
			"011000011101001000111010011110111000000000010110011000110100010101011101100100101101010000111000" +
			"000110001011001000000001010100000001001101110110011110111001100100011110001011001101101010111001" +
			"111100111101110000100000100010000001000110101000101000011101110101000011111000101000000001000010" +
			"001101001101111010101010001110011010110010101000010010111100010101110110001110100000000110100111" +
			"011000101100111101001101110011010111010111111001001101111011010011100011101110101000",
	},
	"dataport": {
		header: "" +
			"101111111001011000110111001110001100111110111110011010000000000101100001110100100100110010010110" +
			"1100",
		data: "" +
			"111000011001100001101111110110010110101000101101001010110101010111111011111110010111100111010001" +
			"111010011001101000100001010011010001001111011001100010001101010101101110110011001100011000010011" +
			"110010001111100000001101001000011101000101000100111001001111100100100011011001101000011011001111" +
			"000111011010100111100011111101000100100000110111101110001011111001111100111101010010100100010011" +
			"011110100010101110011100111101100010100110011101011011111011001001010010100100000010111011011110" +
			"101101101100011100001110100110101100101000010101100101011110011100000011110011011111100010101100" +
			"000101011110100000000000000000010111011101110011001111100110011011010110111011101111011010110101" +
			"000001011010110110100011101011110010100111100100010000000101011000000001111101010010011110010010" +
			"111101110001111110001010111111000001011101000100011110111001100101100011011010011001000111111000" +
			"000000000100111011110010100010001100001100110010100001001110110011010111010110000010110011100101" +
			"111001001100001000000101110011000001110001101000011111010000000101100011100011000100110001001011" +
			"011000101100111101001110101001100010011110011010100100010000010100000011101101111100000110011101" +
			"101101010100110111101111",
	},
	"dataport-wide": {
		header: "" +
			"101111111001011000110111001110001100111110111110011010000000000101100001110100100100110010010110" +
			"110011111011000101110011011010111011001100111000101101111100001100110111001111001111111011110111" +
			"001010",
		data: "" +
			"111110001100000011111101111110010110011010010001101111011110011011100011110101011101001001101101" +
			"110000000011000111100000101001000100001111011001100010001010011000011111111110010000110011010000" +
			"001011111001001110000000111110100110000100000010000011100100110100100010010011011110011111001100" +
			"010100001010100111100011111101000110101110011101101111111101100111001111101010011001110001101100" +
			"111001111101101001110101001110000011100101100000110011000111000110001001001001010011011011011110" +
			"101101101101100011011010100111101100100000111101101011011101011111010010100110101111100010110011" +
			"001101110001101101101100011100010111000100100111001001101101001011010110111011101010001011011110" +
			"001100001000000011110111001101000110011011110111110100001001001011101101101010000001011110000110" +
			"101110001001000001010011011000011110101101000100011110110110001100110001010110011100001100101000" +
			"010100100110011111000101110001100010000011101001010100001100110000101001011000101000000001001111" +
			"000000011010001000000101110011001000011101101000010010110110101010010111100101111011101110011000" +
			"011010111011001111000100001010110111111000001001100100001011010011100011101110100100100110011101" +
			"101101010111010010111111",
	},
}

// cellSigns reads symbol sym of a burst off its audio and returns the signs
// of the cells on the profile's carriers, two bits a carrier, skipping the
// pilots when told to. A component too small to have a sign fails the test:
// the clip Modulate applies moves cells a little, never across an axis.
func cellSigns(t *testing.T, w *Waveform, pcm []int16, sym int, skipPilots bool) string {
	t.Helper()
	at := rampLen + sym*symLen + cpLen
	buf := make([]complex128, fftN)
	for i := range buf {
		buf[i] = complex(float64(pcm[at+i]), 0)
	}
	w.plan.run(buf, false)
	var rms float64
	for k := w.prof.carLo; k <= w.prof.carHi; k++ {
		rms += real(buf[k])*real(buf[k]) + imag(buf[k])*imag(buf[k])
	}
	rms = math.Sqrt(rms / float64(w.prof.nCar))
	var sb strings.Builder
	for i := 0; i < w.prof.nCar; i++ {
		if skipPilots && w.prof.isPilot[i] {
			continue
		}
		for _, v := range []float64{real(buf[w.prof.carLo+i]), imag(buf[w.prof.carLo+i])} {
			if math.Abs(v) < rms/4 {
				t.Fatalf("symbol %d, carrier %d: a component of %.0f against cells of %.0f has no sign to read", sym, i, v, rms)
			}
			if v > 0 {
				sb.WriteByte('1')
			} else {
				sb.WriteByte('0')
			}
		}
	}
	return sb.String()
}

func TestAFrameOnTheAirIsTheOneWrittenHere(t *testing.T) {
	want := make([]byte, 40)
	for i := range want {
		want[i] = byte(i)
	}
	for _, p := range Profiles() {
		w, err := NewWaveformProfile("QPSK-1/2", p)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		nsym := w.nSymbolsFor(len(want))
		if len(pcm) != (4+nsym)*symLen+2*rampLen {
			t.Fatalf("%s: a frame of %d samples, want four symbols and %d of data between two ramps", p.name, len(pcm), nsym)
		}
		header := cellSigns(t, w, pcm, 3, false)
		var data strings.Builder
		for s := 0; s < nsym; s++ {
			data.WriteString(cellSigns(t, w, pcm, 4+s, true))
		}
		v, ok := frameVectors[p.name]
		if !ok {
			t.Errorf("%s: no vector is written here for this profile", p.name)
			continue
		}
		if header != v.header {
			t.Errorf("%s: the header symbol's cells\n got  %s\n want %s\n(the header on the air is no longer the one an implementation written from the specification sends)",
				p.name, header, v.header)
		}
		if got := data.String(); got != v.data {
			at := 0
			for at < len(got) && at < len(v.data) && got[at] == v.data[at] {
				at++
			}
			t.Errorf("%s: the data symbols' cells differ from the vector from bit %d of %d (data symbol %d)\n got  %s\n want %s",
				p.name, at, len(v.data), at/(2*p.nData), got, v.data)
		}
		if got := w.NewRx().Process(pad(pcm)); len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Errorf("%s: the receiver decoded %d frames from the audio the vector was read off, want the forty octets", p.name, len(got))
		}
	}
}

// The constellations are the ones SPEC 20.7.1 tabulates: the index's high
// half is the I axis and its low half the Q, each a Gray code whose
// amplitudes are written out there and again here. Modulator and receiver
// share one table, so swapping the axes or renumbering a code moves both and
// every round trip passes; without the recordings that swap failed three
// tests, none of them about the mapping (audit of 2026-12-27).
func TestConstellationsAreTheSpecifications(t *testing.T) {
	axis := map[int][]float64{ // by axis code, before scaling
		1: {-1, +1},
		2: {0b00: -3, 0b01: -1, 0b11: +1, 0b10: +3},
		3: {0b000: -7, 0b001: -5, 0b011: -3, 0b010: -1, 0b110: +1, 0b111: +3, 0b101: +5, 0b100: +7},
		4: {0b0000: -15, 0b0001: -13, 0b0011: -11, 0b0010: -9, 0b0110: -7, 0b0111: -5, 0b0101: -3, 0b0100: -1,
			0b1100: +1, 0b1101: +3, 0b1111: +5, 0b1110: +7, 0b1010: +9, 0b1011: +11, 0b1001: +13, 0b1000: +15},
	}
	scale := map[int]float64{2: 2, 4: 10, 6: 42, 8: 170}
	for _, m := range Modes {
		c := constFor(m.Bits)
		if len(c.points) != 1<<m.Bits {
			t.Fatalf("%s: %d points for %d bits", m.Name, len(c.points), m.Bits)
		}
		if m.Bits == 1 {
			if c.points[0] != 1 || c.points[1] != -1 {
				t.Errorf("BPSK is %v, want index 0 at +1 and index 1 at -1", c.points)
			}
			continue
		}
		h := m.Bits / 2
		for v, got := range c.points {
			want := complex(axis[h][v>>h], axis[h][v&(1<<h-1)]) / complex(math.Sqrt(scale[m.Bits]), 0)
			if d := got - want; math.Hypot(real(d), imag(d)) > 1e-12 {
				t.Errorf("%s: index %0*b is at %.4f, want %.4f (I from its high %d bits, Q from its low)",
					m.Name, m.Bits, v, got, want, h)
			}
		}
	}
}
