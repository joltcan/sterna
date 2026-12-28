package ofdm

import (
	"bytes"
	"testing"

	"github.com/joltcan/sterna/phy"
)

// Every bit of both CRC-16s is compared.
//
// The two compares, the header's in decodeHeader and a block's in
// decodeBlock, are all that stands between a wrong Viterbi path and a
// delivered frame: wire adds no check of its own, and SPEC 20.9.3 states the
// residual as 2^-16 a look. A compare of the low octet alone makes that 2^-8
// and passed every test in the seven packages that import this one, with the
// recordings present (audit of 2026-12-27), because a noise test would have
// to run some tens of thousands of looks to notice. So the compare is held
// directly: a codeword whose check differs from the right one in exactly one
// bit, for each of the sixteen, is strong and clean and must still be
// refused.
//
// The wrong check is put in before the convolutional code, not flipped in
// the coded bits, where the decoder would simply repair it. And each
// rejection stands beside an acceptance built the same way with the right
// check, or a mistake in the building would pass as sixteen rejections.

// strongLLR is a noiseless hard decision in the receiver's convention:
// positive is bit 0.
func strongLLR(bits []uint8) []float64 {
	llr := make([]float64, len(bits))
	for i, b := range bits {
		llr[i] = 8
		if b == 1 {
			llr[i] = -8
		}
	}
	return llr
}

func TestDecodeBlockChecksEveryCRCBit(t *testing.T) {
	want := payload(blockBytes, 31)
	for _, rate34 := range []bool{false, true} {
		rate := "rate 1/2"
		if rate34 {
			rate = "rate 3/4"
		}
		// encodeBlock's own steps, with the check xored by flip.
		coded := func(flipByte int, flip byte) []uint8 {
			buf := make([]byte, blockBytes+2)
			copy(buf, want)
			c := phy.CRC16(buf[:blockBytes])
			buf[blockBytes] = byte(c >> 8)
			buf[blockBytes+1] = byte(c)
			if flip != 0 {
				buf[flipByte] ^= flip
			}
			info := make([]uint8, infoBitsPadded(rate34))
			for i := 0; i < (blockBytes+2)*8; i++ {
				info[i] = (buf[i/8] >> (7 - uint(i%8))) & 1
			}
			return puncture(convEncode(info), rate34)
		}
		if !bytes.Equal(coded(0, 0), encodeBlock(want, rate34)) {
			t.Fatalf("%s: this test no longer builds a block the way encodeBlock does", rate)
		}
		got, ok := decodeBlock(strongLLR(coded(0, 0)), rate34)
		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("%s: a clean block with the right check was refused, so the rejections below would show nothing", rate)
		}
		// The sixteen check bits, and every payload bit under an unchanged
		// check, which a compare that looked at nothing would also pass.
		for bit := 0; bit < (blockBytes+2)*8; bit++ {
			if _, ok := decodeBlock(strongLLR(coded(bit/8, 0x80>>uint(bit%8))), rate34); ok {
				what := "payload"
				if bit >= blockBytes*8 {
					what = "check"
				}
				t.Errorf("%s: a block was accepted with %s bit %d wrong (bit %d of the block and its CRC)",
					rate, what, bit%(blockBytes*8), bit)
			}
		}
	}
}

// headerCells lays a header's coded bits on a profile's carriers as
// headerSymbol does: wrapped round to fill two bits a carrier, scrambled, and
// mapped to QPSK. The seed is written out here, not shared with the code, so
// the receiver's side of it is held by this test without a recording.
func headerCells(p *Profile, coded []uint8) []complex128 {
	bits := make([]uint8, p.nCar*2)
	for i := range bits {
		bits[i] = coded[i%len(coded)]
	}
	scramble(bits, 0x1B3D)
	q := constFor(2)
	cells := make([]complex128, p.nCar)
	for i := range cells {
		cells[i] = q.points[int(bits[2*i])<<1|int(bits[2*i+1])]
	}
	return cells
}

func TestDecodeHeaderChecksEveryCRCBit(t *testing.T) {
	const mode, length = 4, 0x5A3 // QAM16-3/4 and a length with bits set in both octets
	// headerCodeword's own steps, with the 32 bits before the tail xored by
	// flip: the header word in the high half, its check in the low.
	coded := func(flip uint32) []uint8 {
		hdr := uint32(mode)<<12 | uint32(length)
		word := (hdr<<16 | uint32(phy.CRC16([]byte{byte(hdr >> 8), byte(hdr)}))) ^ flip
		info := make([]uint8, 32+tail)
		for i := 0; i < 32; i++ {
			info[i] = uint8(word>>(31-uint(i))) & 1
		}
		return convEncode(info)
	}
	if !bytes.Equal(coded(0), headerCodeword(mode, length)) {
		t.Fatal("this test no longer builds a header the way headerCodeword does")
	}
	for _, p := range Profiles() {
		rx := newReceiver(p)
		flat := make([]complex128, p.nCar)
		for i := range flat {
			flat[i] = 1
		}
		m, l, ok := rx.decodeHeader(headerCells(p, coded(0)), flat, 0.1)
		if !ok || m != mode || l != length {
			t.Fatalf("%s: a clean header with the right check read as mode %d, length %d, ok %v; want %d, %d, so the rejections below would show nothing",
				p.name, m, l, ok, mode, length)
		}
		for bit := 0; bit < 32; bit++ {
			if m, l, ok := rx.decodeHeader(headerCells(p, coded(1<<uint(31-bit))), flat, 0.1); ok {
				what := "header"
				if bit >= 16 {
					what = "check"
				}
				t.Errorf("%s: a header was accepted with %s bit %d wrong, as mode %d and length %d", p.name, what, bit%16, m, l)
			}
		}
	}
}
