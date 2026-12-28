package probe

import (
	"bytes"
	"errors"
	"testing"
)

// A PING is the one frame a stranger can send that makes this station key,
// so what counts as one is read strictly: the version this build speaks, no
// flag bit it does not define, and nothing after a payload that says it
// carries no measurement. The version was held by a test in arq; the other
// two refusals were held by no test here or there, and with either removed
// a payload from some later version, meaning something this build cannot
// know, would be answered as if it were today's.
func TestDecodePingRejectsWhatItDoesNotDefine(t *testing.T) {
	withM, err := EncodePing(Ping{FullArray: true, M: ptr(sample())})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		b    []byte
		want error
	}{
		{"nothing", nil, ErrPayload},
		{"a version and no flags", []byte{Version}, ErrPayload},
		{"version 0", []byte{0, flagFullArray}, ErrVersion},
		{"the next version", []byte{Version + 1, flagFullArray}, ErrVersion},
		{"the top flag bit", []byte{Version, flagFullArray | 0x80}, ErrPayload},
		{"the first undefined flag bit", []byte{Version, flagFullArray | (knownPingFlags + 1)}, ErrPayload},
		{"only undefined flag bits", []byte{Version, 0xFF &^ knownPingFlags}, ErrPayload},
		{"every flag bit", []byte{Version, 0xFF}, ErrPayload},
		{"one octet after a PING with no measurement", []byte{Version, flagFullArray, 0}, ErrPayload},
		{"a measurement after a PING that does not flag one", append([]byte{Version, flagFullArray}, withM[2:]...), ErrPayload},
		{"a measurement flagged and absent", []byte{Version, flagFullArray | flagMeasurement}, ErrPayload},
		{"an undefined flag bit on a PING with its measurement",
			append([]byte{Version, withM[1] | 0x80}, withM[2:]...), ErrPayload},
		{"one octet after a PING's measurement", append(append([]byte(nil), withM...), 0), ErrPayload},
	} {
		p, err := DecodePing(c.b)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: DecodePing returned %v; want %v", c.name, err, c.want)
		}
		// Nothing partial comes back with a refusal: a caller that forgot to
		// look at the error must not find a request in its hand.
		if err != nil && (p.FullArray || p.M != nil) && len(c.b) > 2 {
			t.Errorf("%s: refused, and returned %+v with the refusal", c.name, p)
		}
	}

	// What is defined is taken: the two PINGs there are without a
	// measurement, so the refusals above are of the octet they name.
	for _, b := range [][]byte{{Version, 0}, {Version, flagFullArray}} {
		p, err := DecodePing(b)
		if err != nil || p.M != nil || p.FullArray != (b[1] == flagFullArray) {
			t.Errorf("DecodePing(%v) = %+v, %v", b, p, err)
		}
	}
}

// checkDecodedPing is checkDecoded for a PING: whatever is accepted states
// only what this build defines and encodes back to the octets it came from,
// which is what shows the decoder read every octet and invented none.
func checkDecodedPing(t *testing.T, b []byte) {
	t.Helper()
	p, err := DecodePing(b)
	if err != nil {
		return
	}
	if b[0] != Version || b[1]&^knownPingFlags != 0 {
		t.Fatalf("accepted a PING with version %d and flags %#02x", b[0], b[1])
	}
	if (p.M != nil) != (b[1]&flagMeasurement != 0) || p.FullArray != (b[1]&flagFullArray != 0) {
		t.Fatalf("flags %#02x decoded as %+v", b[1], p)
	}
	if p.M == nil {
		if len(b) != 2 {
			t.Fatalf("accepted %d octets as a PING with no measurement", len(b))
		}
	} else {
		checkDecoded(t, b[2:])
	}
	again, err := EncodePing(p)
	if err != nil {
		t.Fatalf("a PING that decoded could not be re-encoded: %v", err)
	}
	if len(again) != len(b) || !bytes.Equal(again[:2], b[:2]) {
		t.Fatalf("re-encoding changed the PING: %d octets starting %v, then %d starting %v",
			len(b), b[:2], len(again), again[:2])
	}
}

// The seeds run with every `go test`. Longer:
//
//	go test ./internal/probe/ -run=Fuzz -fuzz=FuzzDecodePing -fuzztime=2m
func FuzzDecodePing(f *testing.F) {
	withM, err := EncodePing(Ping{FullArray: true, M: ptr(sample())})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(withM)
	f.Add(withM[:2])
	f.Add(append(append([]byte(nil), withM...), 0))
	f.Add([]byte{Version, flagFullArray})
	f.Add([]byte{Version, flagFullArray, 0})
	f.Add([]byte{Version, 0x80})
	f.Add([]byte{Version, 0xFF})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) { checkDecodedPing(t, data) })
}

// And every PING one octet away from a valid one, in every octet and every
// value: the neighbours a corrupted or a slightly newer payload would be.
func TestDecodePingSurvivesEveryOneOctetChange(t *testing.T) {
	withM, err := EncodePing(Ping{FullArray: true, M: ptr(sample())})
	if err != nil {
		t.Fatal(err)
	}
	for _, valid := range [][]byte{withM, {Version, flagFullArray}} {
		for i := range valid {
			for v := 0; v < 256; v++ {
				b := append([]byte(nil), valid...)
				b[i] = byte(v)
				checkDecodedPing(t, b)
			}
		}
	}
}
