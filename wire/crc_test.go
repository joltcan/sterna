package wire_test

import (
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/wire"
)

// wire.CRC16 exists, as its own comment says, "so that an independent
// implementation has one definition to check against". It was the only
// function in this package with no test at all — the reference offered to
// other implementers was the one nobody had verified.
//
// Two things are checked, and they are different claims. The first is that
// this is really CRC-16/CCITT-FALSE, against that algorithm's published check
// value, so an implementer who matches this matches the world. The second is
// that it agrees with phy.CRC16, which is the copy the physical layer
// actually verifies frames with: two definitions of one algorithm in one tree
// is a thing that drifts, and a reference that has drifted from the running
// code is worse than no reference.
func TestCRC16IsTheReferenceItClaimsToBe(t *testing.T) {
	// The standard check value for CRC-16/CCITT-FALSE: the ASCII digits
	// "123456789" give 0x29B1.
	if got := wire.CRC16([]byte("123456789")); got != 0x29B1 {
		t.Errorf("CRC16(\"123456789\") = %#04x, want 0x29b1 — this is not "+
			"CRC-16/CCITT-FALSE, and the package comment offers it as one", got)
	}

	// Empty input is the initial register, not zero. Worth pinning: it is the
	// case an independent implementation is most likely to get wrong, and the
	// one a test suite is least likely to reach by accident.
	if got := wire.CRC16(nil); got != 0xFFFF {
		t.Errorf("CRC16(nil) = %#04x, want 0xffff", got)
	}

	// And it must not drift from the copy that verifies real frames.
	rng := rand.New(rand.NewSource(20260904))
	for i := 0; i < 200; i++ {
		b := make([]byte, rng.Intn(1024))
		rng.Read(b)
		if w, p := wire.CRC16(b), phy.CRC16(b); w != p {
			t.Fatalf("wire.CRC16 and phy.CRC16 disagree on %d bytes: %#04x vs %#04x", len(b), w, p)
		}
	}
}
