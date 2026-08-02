package phy

import "testing"

// CRC16 is a specification artifact, not an implementation detail: an
// independent implementation of the protocol has to produce byte-identical
// results or nothing interoperates. These are known-answer vectors, including
// the canonical check value for CRC-16/CCITT-FALSE — the string "123456789"
// must yield 0x29B1. If that one fails, the polynomial, the initial value or
// the bit order has drifted, and every frame this modem sends is undecodable
// by anything else claiming to speak the protocol.
func TestCRC16KnownAnswers(t *testing.T) {
	for _, c := range []struct {
		in   string
		want uint16
	}{
		{"", 0xFFFF},          // initial value, untouched
		{"123456789", 0x29B1}, // the standard check value for this variant
		{"A", 0xB915},
		{"sterna", 0x16B1},
	} {
		if got := CRC16([]byte(c.in)); got != c.want {
			t.Errorf("CRC16(%q) = 0x%04X, want 0x%04X", c.in, got, c.want)
		}
	}
}

// A checksum that misses a single-bit error is worse than none, because
// everything above the physical layer trusts that a delivered frame is one that
// was actually sent.
func TestCRC16DetectsSingleBitErrors(t *testing.T) {
	msg := []byte("the quick brown fox jumps over the lazy dog")
	want := CRC16(msg)
	for i := range msg {
		for bit := 0; bit < 8; bit++ {
			corrupted := append([]byte(nil), msg...)
			corrupted[i] ^= 1 << uint(bit)
			if CRC16(corrupted) == want {
				t.Fatalf("flipping bit %d of byte %d left the CRC unchanged", bit, i)
			}
		}
	}
}

// Position matters: a checksum that cannot tell "AB" from "BA" would let a
// reordered frame through.
func TestCRC16IsPositionSensitive(t *testing.T) {
	if CRC16([]byte("AB")) == CRC16([]byte("BA")) {
		t.Fatal("transposed bytes produced the same CRC")
	}
	// Leading zeros must change the result, or a frame padded by a fixed-size
	// codeword would checksum the same as an unpadded one.
	if CRC16([]byte{0x00, 0x01}) == CRC16([]byte{0x01}) {
		t.Fatal("a leading zero byte did not change the CRC")
	}
}
