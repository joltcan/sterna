package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// datagramVector is SPEC §40.1.6: a BEACON from N0CALL to ALL whose payload
// is the kind octet 0x02 and the content "hi". The octets are written out
// here, not built with Encode, so that a change to what this package puts on
// the air for a datagram fails against the specification's own bytes.
var datagramVector = []byte{
	0x09, 0x01, 0x00, 0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x03,
	'N', '0', 'C', 'A', 'L', 'L', 'A', 'L', 'L', 0x02, 'h', 'i',
}

// The specification's datagram decodes to the fields it lists and encodes
// back to the same octets.
func TestTheDatagramVectorRoundTrips(t *testing.T) {
	f, err := Decode(datagramVector)
	if err != nil {
		t.Fatalf("the vector of SPEC 40.1.6 did not decode: %v", err)
	}
	if f.Type != TypeBeacon || f.Session != 0 || f.Flags != 0 || f.Src != "N0CALL" ||
		f.Dst != "ALL" || len(f.Extensions) != 0 || !bytes.Equal(f.Payload, []byte{0x02, 'h', 'i'}) {
		t.Fatalf("the vector decoded to %+v", f)
	}
	if !IsBroadcast(f.Dst) || !f.Type.CarriesCallsigns() {
		t.Fatal("a datagram is addressed to a broadcast name on a type that carries callsigns")
	}
	again, err := (&Frame{Type: TypeBeacon, Src: "N0CALL", Dst: "ALL", Payload: []byte{0x02, 'h', 'i'}}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, datagramVector) {
		t.Fatalf("encoded\n %x\nthe specification says\n %x", again, datagramVector)
	}
	// 15 octets and the source callsign around the content (SPEC 30.15.1).
	if over := len(datagramVector) - len("N0CALL") - len("hi"); over != 15 {
		t.Errorf("a datagram is %d octets longer than its callsign and content; SPEC 30.15.1 says 15", over)
	}
}

// relength returns b with its length field made to agree with it, so that a
// case below is refused for the fault it names and not for a stale length.
func relength(b []byte) []byte {
	out := append([]byte(nil), b...)
	binary.BigEndian.PutUint16(out[2:4], uint16(len(out))) //nolint:gosec // test frames are far under 64 KiB
	return out
}

// A datagram arrives from anyone in range and its payload is handed to a
// host, so every way its framing can be wrong has to end in a refusal here,
// before the link layer sees a payload at all.
func TestAMalformedDatagramIsRefused(t *testing.T) {
	v := datagramVector
	with := func(i int, b byte) []byte {
		out := append([]byte(nil), v...)
		out[i] = b
		return out
	}
	cases := []struct {
		name string
		raw  []byte
		want error
	}{
		{"the header cut short", v[:HeaderLen-1], ErrShort},
		{"cut inside the callsign lengths", relength(v[:HeaderLen+1]), ErrMalformed},
		{"cut inside the source", relength(v[:14]), ErrMalformed},
		{"cut inside the destination", relength(v[:18]), ErrMalformed},
		{"a length field one short of the frame", with(3, 0x16), ErrLength},
		{"a length field one past the frame", with(3, 0x18), ErrLength},
		{"a length field of zero", with(3, 0x00), ErrLength},
		{"a length field far past the frame", with(2, 0xFF), ErrLength},
		{"a frame one octet longer than its length field", append(append([]byte(nil), v...), 0x00), ErrLength},
		{"a source length that runs past the end", with(9, 0xFF), ErrMalformed},
		{"a destination length that runs past the end", with(10, 0xFF), ErrMalformed},
		{"a space in the source", with(12, ' '), ErrCallsign},
		{"a carriage return in the source", with(12, '\r'), ErrCallsign},
		{"a line feed in the destination", with(18, '\n'), ErrCallsign},
		{"a NUL in the destination", with(18, 0x00), ErrCallsign},
		{"another protocol version", with(1, 0x02), ErrVersion},
		{"the retired fragment bit", with(4, 0x20), ErrCriticalFlag},
		{"the reserved critical bit", with(4, 0x10), ErrCriticalFlag},
		{"an extension flag with no extension block", relength(with(4, FlagExt)[:20]), ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := Decode(tc.raw)
			if err == nil {
				t.Fatalf("decoded to %+v", f)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("refused with %v; want %v", err, tc.want)
			}
		})
	}
	// Cut anywhere, with the length field left as it was, it is refused.
	for n := 0; n < len(v); n++ {
		if _, err := Decode(v[:n]); err == nil {
			t.Errorf("the first %d octets of the vector decoded", n)
		}
	}
}

// What the frame layer lets through, so the link layer's own rules (SPEC
// 30.15.3) are the ones that have to refuse it: these all decode, and the
// test says what they decode to.
func TestWhatTheFrameLayerLeavesToTheDatagramRules(t *testing.T) {
	dec := func(t *testing.T, f *Frame) *Frame {
		t.Helper()
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// No payload, and a kind octet with no content: both are frames.
	if f := dec(t, &Frame{Type: TypeBeacon, Src: "N0CALL", Dst: "ALL"}); len(f.Payload) != 0 {
		t.Errorf("an empty BEACON decoded with a payload of %d octets", len(f.Payload))
	}
	if f := dec(t, &Frame{Type: TypeBeacon, Src: "N0CALL", Dst: "ALL", Payload: []byte{2}}); len(f.Payload) != 1 {
		t.Errorf("a BEACON of a kind octet alone decoded with %d payload octets", len(f.Payload))
	}
	// No source, or a destination that is not ALL.
	if f := dec(t, &Frame{Type: TypeBeacon, Dst: "ALL", Payload: []byte{2, 1}}); f.Src != "" {
		t.Errorf("a BEACON with no source decoded with %q", f.Src)
	}
	if f := dec(t, &Frame{Type: TypeBeacon, Src: "N0CALL", Dst: "#NET", Payload: []byte{2, 1}}); f.Dst != "#NET" {
		t.Errorf("a BEACON to a group name decoded with destination %q", f.Dst)
	}
	// FlagAuth: the trailer cannot be told from the content without a suite
	// (SPEC 10.5.2), so the payload comes back whole and the flag with it.
	if f := dec(t, &Frame{Type: TypeBeacon, Flags: FlagAuth, Src: "N0CALL", Dst: "ALL",
		Payload: []byte{2, 'h', 'i', 0xAA, 0xBB}}); f.Flags&FlagAuth == 0 || len(f.Payload) != 5 {
		t.Errorf("a BEACON bearing FlagAuth decoded to flags %#x and %d payload octets", f.Flags, len(f.Payload))
	}
	// An optional extension this build does not know stays on the frame, and
	// a critical one is reported as such.
	f := dec(t, &Frame{Type: TypeBeacon, Src: "N0CALL", Dst: "ALL", Payload: []byte{2, 1},
		Extensions: []TLV{{Type: 0x7A, Value: []byte{9}}, {Type: 0xFA, Value: []byte{9}}}})
	if len(f.Extensions) != 2 || len(f.UnknownCriticalExtensions(nil)) != 1 {
		t.Errorf("extensions decoded to %+v", f.Extensions)
	}
	// A non-zero Session and the advisory flags.
	if f := dec(t, &Frame{Type: TypeBeacon, Session: 7, Flags: FlagPoll, Src: "N0CALL", Dst: "ALL",
		Payload: []byte{2, 1}}); f.Session != 7 || f.Flags != FlagPoll {
		t.Errorf("session and flags decoded to %d and %#x", f.Session, f.Flags)
	}
}

// The largest datagram the frame layer carries: the longest callsign and a
// payload that fills the PDU exactly. One octet more is refused by the
// encoder, and by the decoder if something else built it.
func TestTheLargestDatagramTheFrameLayerCarries(t *testing.T) {
	src := strings.Repeat("A", MaxCallsign)
	room := MaxPDU - HeaderLen - 2 - len(src) - len("ALL")
	payload := bytes.Repeat([]byte{0x02}, room)
	raw, err := (&Frame{Type: TypeBeacon, Src: src, Dst: "ALL", Payload: payload}).Encode()
	if err != nil {
		t.Fatalf("a datagram that fills the PDU exactly was refused: %v", err)
	}
	if len(raw) != MaxPDU {
		t.Fatalf("encoded to %d octets, want %d", len(raw), MaxPDU)
	}
	f, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Src != src || !bytes.Equal(f.Payload, payload) {
		t.Fatal("the largest datagram did not survive the round trip")
	}
	if _, err := (&Frame{Type: TypeBeacon, Src: src, Dst: "ALL",
		Payload: append(payload, 0)}).Encode(); err == nil {
		t.Error("a datagram one octet over the PDU limit was encoded")
	}
	if _, err := Decode(append(append([]byte(nil), raw...), 0)); err == nil {
		t.Error("a frame one octet over the PDU limit was decoded")
	}
	// A callsign one octet over the limit does not fit its length octet's
	// meaning either.
	if _, err := (&Frame{Type: TypeBeacon, Src: src + "A", Dst: "ALL", Payload: []byte{2, 1}}).Encode(); err == nil {
		t.Error("a source callsign over the limit was encoded")
	}
}
