package wire

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func mustEncode(t *testing.T, f *Frame) []byte {
	t.Helper()
	b, err := f.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return b
}

func TestRoundTripAddressedFrame(t *testing.T) {
	in := &Frame{
		Type: TypeConnect, Session: 0xDEADBEEF,
		Src: "N0CALL-7", Dst: "W1AW",
		Extensions: []TLV{{Type: ExtNonce, Value: []byte("12345678")}},
	}
	got, err := Decode(mustEncode(t, in))
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != TypeConnect || got.Session != 0xDEADBEEF || got.Src != "N0CALL-7" || got.Dst != "W1AW" {
		t.Fatalf("round trip changed the frame: %+v", got)
	}
	if v, ok := got.Extension(ExtNonce); !ok || string(v) != "12345678" {
		t.Fatalf("extension lost: %q %v", v, ok)
	}
	if got.Flags&FlagExt == 0 {
		t.Error("the extension flag should have been set automatically")
	}
}

func TestRoundTripSessionFrame(t *testing.T) {
	in := &Frame{
		Type: TypeData, Session: 7, Seq: 0x1234, Ack: 0x5678,
		Flags:   FlagHasData,
		Payload: []byte("traffic"),
		// Callsigns on a session frame are dropped: the session names the link.
		Src: "IGNORED", Dst: "IGNORED",
	}
	raw := mustEncode(t, in)
	got, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Seq != 0x1234 || got.Ack != 0x5678 {
		t.Fatalf("sequence numbers lost: seq=%d ack=%d", got.Seq, got.Ack)
	}
	if got.Src != "" || got.Dst != "" {
		t.Fatalf("session frames must not carry callsigns, got %q/%q", got.Src, got.Dst)
	}
	if string(got.Payload) != "traffic" {
		t.Fatalf("payload = %q", got.Payload)
	}
	if got.Flags&FlagHasData == 0 {
		t.Error("the has-data flag was lost")
	}
}

// The length field must describe the whole PDU, and must be readable without
// understanding anything else about the frame.
func TestLengthIsAuthoritativeAndPeekable(t *testing.T) {
	raw := mustEncode(t, &Frame{Type: TypeData, Session: 1, Payload: bytes.Repeat([]byte("x"), 200)})
	n, ok := PeekLength(raw)
	if !ok || n != len(raw) {
		t.Fatalf("PeekLength = %d, %v; want %d", n, ok, len(raw))
	}

	short := append([]byte(nil), raw...)
	short[3]-- // claim one octet fewer than we actually have
	if _, err := Decode(short); !errors.Is(err, ErrLength) {
		t.Fatalf("a disagreeing length must be rejected, got %v", err)
	}
}

// A station must be able to skip a frame from a version it cannot interpret —
// that is what keeps a shared channel usable while versions are mixed.
func TestFutureVersionIsSkippableButNotActedOn(t *testing.T) {
	raw := mustEncode(t, &Frame{Type: TypeID, Src: "N0CALL"})
	raw[1] = 99
	if v, ok := PeekVersion(raw); !ok || v != 99 {
		t.Fatalf("PeekVersion = %d, %v", v, ok)
	}
	if n, ok := PeekLength(raw); !ok || n != len(raw) {
		t.Fatal("the length must still be readable at an unknown version")
	}
	if _, err := Decode(raw); !errors.Is(err, ErrVersion) {
		t.Fatalf("an unknown version must not be acted on, got %v", err)
	}
}

// The type ranges are a contract: where a number falls tells a receiver what to
// do when it does not recognise it.
func TestUnknownTypesAreClassifiedByRange(t *testing.T) {
	cases := []struct {
		typ  Type
		want error
	}{
		{0x2F, ErrUnknownCritical}, // unassigned core
		{TypeCriticalBase + 1, ErrUnknownCritical},
		{TypeOptionalBase + 1, ErrUnknownOptional},
		{TypeExperimentalBase + 1, ErrUnknownOptional},
		// The edges themselves, as SPEC 10.3 numbers them. A range test that
		// probes one inside each boundary lets the boundary move: 0xC0 turned
		// critical, 0x0F or 0x00 turned into a type this build claims to
		// implement, each passed with only the four cases above.
		{0x00, ErrUnknownCritical}, // invalid, never sent
		{0x0F, ErrUnknownCritical}, // the first unassigned core type
		{0x3F, ErrUnknownCritical},
		{0x40, ErrUnknownCritical}, // reserved, 0x40-0x7F
		{0x7F, ErrUnknownCritical},
		{0x80, ErrUnknownCritical},
		{0xBF, ErrUnknownCritical}, // the last that is rejected and reported
		{0xC0, ErrUnknownOptional}, // the first that is ignored silently
		{0xEF, ErrUnknownOptional},
		{0xF0, ErrUnknownOptional},
		{0xFF, ErrUnknownOptional},
	}
	for _, c := range cases {
		raw := mustEncode(t, &Frame{Type: TypeID, Src: "N0CALL"})
		raw[0] = uint8(c.typ)
		_, err := Decode(raw)
		if !errors.Is(err, c.want) {
			t.Errorf("type 0x%02x: err = %v; want %v", uint8(c.typ), err, c.want)
		}
		if got := c.typ.Handling(); (got == HandlingIgnore) != errors.Is(err, ErrUnknownOptional) {
			t.Errorf("type 0x%02x: Handling disagrees with Decode", uint8(c.typ))
		}
	}
}

// Reserved critical flags must stop a receiver, or they could never be used.
func TestReservedCriticalFlagIsRefused(t *testing.T) {
	raw := mustEncode(t, &Frame{Type: TypeID, Src: "N0CALL"})
	raw[4] |= FlagReserved
	if _, err := Decode(raw); !errors.Is(err, ErrCriticalFlag) {
		t.Fatalf("a reserved critical flag must be refused, got %v", err)
	}
}

// Advisory flags must not stop a receiver that does not know them.
func TestUnknownAdvisoryFlagIsTolerated(t *testing.T) {
	raw := mustEncode(t, &Frame{Type: TypeData, Session: 1})
	raw[4] |= 0x01 // an unassigned low-nibble bit
	if _, err := Decode(raw); err != nil {
		t.Fatalf("an unknown advisory flag must be ignored, got %v", err)
	}
}

func TestReasonCodesRoundTrip(t *testing.T) {
	for _, typ := range []Type{TypeConnAck, TypeDisc, TypeDiscAck} {
		got, err := Decode(mustEncode(t, &Frame{Type: typ, Src: "A", Dst: "B", Reason: ReasonBusy}))
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if got.Reason != ReasonBusy {
			t.Errorf("%s: reason = %v; want busy", typ, got.Reason)
		}
	}
	// NAK is a session frame and carries one too.
	got, err := Decode(mustEncode(t, &Frame{Type: TypeNak, Session: 3, Seq: 9, Reason: ReasonProtocolError}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Reason != ReasonProtocolError || got.Seq != 9 {
		t.Fatalf("NAK lost its fields: %+v", got)
	}
}

// Unknown critical extensions must be refusable, and unknown optional ones must
// survive decoding so a future authentication trailer can cover them — an
// attacker stripping one has to be detectable.
func TestCriticalExtensionsAreIdentifiable(t *testing.T) {
	in := &Frame{Type: TypeConnect, Src: "A", Dst: "B", Extensions: []TLV{
		{Type: ExtNonce, Value: []byte("nonce123")},
		{Type: ExtAuthSuiteSelect, Value: []byte{0x01}},
		{Type: 0x40, Value: []byte("unknown but optional")}, // high bit clear = optional
	}}
	got, err := Decode(mustEncode(t, in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Extensions) != 3 {
		t.Fatalf("extensions lost: %d of 3 survived", len(got.Extensions))
	}
	implemented := map[uint8]bool{ExtNonce: true}
	unknown := got.UnknownCriticalExtensions(implemented)
	if len(unknown) != 1 || unknown[0] != ExtAuthSuiteSelect {
		t.Fatalf("unknown critical extensions = %v; want just the auth suite", unknown)
	}
}

func TestCallsignsAreNotRestrictedToAX25Shapes(t *testing.T) {
	for _, call := range []string{
		"N0CALL", "SM0ABC-10", "DL/N0CALL/P", "LONGTACTICALADDRESS",
		"12345/ABC12DE", "net-control-1", strings.Repeat("X", MaxCallsign),
	} {
		got, err := Decode(mustEncode(t, &Frame{Type: TypeConnect, Src: call, Dst: call}))
		if err != nil {
			t.Errorf("callsign %q: %v", call, err)
			continue
		}
		if got.Src != call {
			t.Errorf("callsign %q became %q", call, got.Src)
		}
	}
}

func TestCallsignCaseIsPreservedButComparedInsensitively(t *testing.T) {
	got, err := Decode(mustEncode(t, &Frame{Type: TypeConnect, Src: "MixedCase-1", Dst: "n0call"}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Src != "MixedCase-1" || got.Dst != "n0call" {
		t.Fatalf("case was rewritten: %q/%q", got.Src, got.Dst)
	}
	if !SameCall("N0CALL", "n0call") || SameCall("N0CALL", "N0CALL-1") {
		t.Error("SameCall should ignore case but not SSIDs")
	}
}

// Case is folded in ASCII alone (SPEC §10.12): two stations must agree on
// whether an identifier names one of them, and Unicode folding is not one
// rule everywhere. Under Go's, the Kelvin sign matched K. Letters outside
// ASCII compare exactly, case and all; SSIDs and suffixes still count.
func TestCallsignCaseIsFoldedInASCIIAlone(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"N0CALL", "n0call", true},
		{"sm0abc-10", "SM0ABC-10", true},
		{"dl/n0call/p", "DL/N0CALL/P", true},
		{" N0CALL ", "n0call", true},
		{"N0CALK", "N0CAL\u212a", false}, // KELVIN SIGN is not K
		{"SM0åA", "SM0ÅA", false},        // nor å Å
		{"N0CALL", "N0CALL-1", false},
		{"N0CALL", "N0CALL/P", false},
	} {
		if got := SameCall(c.a, c.b); got != c.same {
			t.Errorf("SameCall(%q, %q) = %v, want %v", c.a, c.b, got, c.same)
		}
	}
}

// The characters a callsign may not carry beyond the ASCII ones: Unicode
// whitespace, which a client splitting on it the way strings.Fields does reads
// as a field boundary; the C1 controls, whose CSI and OSC start escape
// sequences on a terminal; format characters, invisible, among them the
// bidirectional overrides that make one callsign display as another; and
// octets that are not UTF-8 at all, which no character rule can check. Each
// went through the octet rule this replaced, into CONNECTED, HEARD and the
// operator's terminal. Refused on both sides of the wire.
func TestCallsignsCarryNoUnicodeWhitespaceControlOrFormatCharacters(t *testing.T) {
	for _, hostile := range []string{
		"N0CALL\u00a0EVIL", // no-break space
		"N0CALL\u2028EVIL", // line separator
		"N0CALL\u3000EVIL", // ideographic space
		"N0CALL\u0085EVIL", // next line, a C1 control and whitespace both
		"\u009b2J",         // C1 CSI: erase the screen
		"\u009d0;pwned\u009c",
		"N0CALL\u202eLAWN", // right-to-left override
		"N0\u200bCALL",     // zero-width space
		"N0CALL\ufeff",     // byte order mark
		"N0CALL\xff",       // not UTF-8
		"N0\xc3CALL",       // a truncated sequence
	} {
		if err := ValidCallsign(hostile); !errors.Is(err, ErrCallsign) {
			t.Errorf("ValidCallsign(%q) = %v, want ErrCallsign", hostile, err)
		}
		if _, err := (&Frame{Type: TypeConnect, Src: hostile, Dst: "W1AW"}).Encode(); !errors.Is(err, ErrCallsign) {
			t.Errorf("Encode put %q on the air as a source (%v)", hostile, err)
		}
		if _, err := (&Frame{Type: TypeConnect, Src: "W1AW", Dst: hostile}).Encode(); !errors.Is(err, ErrCallsign) {
			t.Errorf("Encode put %q on the air as a destination (%v)", hostile, err)
		}
		// The receiving side, which is the one that matters: a frame built by
		// an encoder that does not check, laid out by hand.
		raw := mustEncode(t, &Frame{Type: TypeConnect, Src: strings.Repeat("A", len(hostile)), Dst: "W1AW"})
		copy(raw[HeaderLen+2:], hostile)
		if _, err := Decode(raw); !errors.Is(err, ErrCallsign) {
			t.Errorf("Decode accepted %q as a source (%v)", hostile, err)
		}
		// The destination is the same air-sourced text going to the same
		// places: a monitor prints it, and SameCall trims surrounding
		// whitespace, so "MYCALL\n" would match the station's own callsign.
		raw = mustEncode(t, &Frame{Type: TypeConnect, Src: "W1AW", Dst: strings.Repeat("A", len(hostile))})
		copy(raw[HeaderLen+2+len("W1AW"):], hostile)
		if _, err := Decode(raw); !errors.Is(err, ErrCallsign) {
			t.Errorf("Decode accepted %q as a destination (%v)", hostile, err)
		}
	}
	// And the rule refuses nothing an operator would type: SSIDs, portable
	// indicators and letters outside ASCII still pass.
	for _, ok := range []string{"N0CALL", "N0CALL-7", "SM0ABC-10", "DL/N0CALL/P", "N0CALL/MM", "SM0ÅÄÖ", "Ж0ABC"} {
		if err := ValidCallsign(ok); err != nil {
			t.Errorf("ValidCallsign(%q) = %v, want it accepted", ok, err)
		}
	}
	// Nor a code point the tables leave unassigned (U+2065, general category
	// Cn in Unicode 15.0.0): it is in none of the refused classes, and SPEC
	// §10.12 says the reference accepts it. Pinned so the sentence cannot
	// drift from the build it describes.
	if err := ValidCallsign("N0⁥CALL"); err != nil {
		t.Errorf("ValidCallsign refused an unassigned code point (%v), which SPEC §10.12 says the reference accepts", err)
	}
}

// A remote station must not be able to smuggle host-protocol syntax through a
// callsign: the host interface is line- and space-delimited. That holds for
// the destination as much as the source. Each hostile string is laid over a
// placeholder of its own length, so it lands in one field and nowhere else,
// and the refusal has to be the callsign rule's: a frame refused for some
// other reason says nothing about whether the field was checked.
func TestHostProtocolInjectionIsRejected(t *testing.T) {
	for _, hostile := range []string{"N0CALL\rCONNECTED EVIL", "N0CALL DISCONNECTED", "N0CALL\nOK", "N0\x00CALL", "W1AW\n"} {
		pad := strings.Repeat("A", len(hostile))

		raw := mustEncode(t, &Frame{Type: TypeConnect, Src: pad, Dst: "B"})
		copy(raw[HeaderLen+2:], hostile)
		if _, err := Decode(raw); !errors.Is(err, ErrCallsign) {
			t.Errorf("a source carrying %q: Decode gave %v, want ErrCallsign", hostile, err)
		}

		raw = mustEncode(t, &Frame{Type: TypeConnect, Src: "B", Dst: pad})
		copy(raw[HeaderLen+2+len("B"):], hostile)
		if _, err := Decode(raw); !errors.Is(err, ErrCallsign) {
			t.Errorf("a destination carrying %q: Decode gave %v, want ErrCallsign", hostile, err)
		}

		if _, err := (&Frame{Type: TypeConnect, Src: "B", Dst: hostile}).Encode(); !errors.Is(err, ErrCallsign) {
			t.Errorf("Encode put a destination carrying %q on the air (%v)", hostile, err)
		}
	}
}

func TestTruncationIsAlwaysRejected(t *testing.T) {
	full := mustEncode(t, &Frame{
		Type: TypeConnect, Src: "N0CALL", Dst: "W1AW",
		Extensions: []TLV{{Type: ExtNonce, Value: []byte("12345678")}},
	})
	for n := 0; n < len(full); n++ {
		if _, err := Decode(full[:n]); err == nil {
			t.Fatalf("accepted a frame truncated to %d octets", n)
		}
	}
}

// SPEC 10.3.1: an encoder MUST refuse to emit any type it does not implement,
// and version 1 assigns 0x01 to 0x0E and nothing else. All 256 values, so the
// assigned run cannot grow or shrink by one at either end, and Handling's
// boundary (ignore at 0xC0 and above, reject below) is read at every value
// rather than at four.
func TestEncodeEmitsOnlyTheAssignedTypes(t *testing.T) {
	for v := 0; v <= 0xFF; v++ {
		typ := Type(v)
		_, err := (&Frame{Type: typ, Src: "A", Dst: "B"}).Encode()
		if assigned := v >= 0x01 && v <= 0x0E; assigned && err != nil {
			t.Errorf("type 0x%02X is assigned and did not encode: %v", v, err)
		} else if !assigned && !errors.Is(err, ErrMalformed) {
			t.Errorf("type 0x%02X is not assigned in version 1 and Encode gave %v, want ErrMalformed", v, err)
		}
		if got, want := typ.Handling() == HandlingIgnore, v >= 0xC0; got != want {
			t.Errorf("type 0x%02X: Handling says ignore=%v; SPEC 10.3 says ignore=%v", v, got, want)
		}
	}
}

// The numbers that go on the air, against the tables in SPEC 10.2, 10.3.1,
// 10.5, 10.10.3 and 10.11, and for each assigned type the body layout its row
// of 10.3.1 states: callsigns or Seq/Ack, with or without a reason octet.
//
// The specification's vectors carry ID, CONNECT, DATA, ACK and CONNACK, and
// every other test names these values by their Go identifiers and goes
// through Encode and Decode together. So two constants could change places
// (PING and PONG did, in a mutation run), or MODE could be laid out with
// callsign lengths where its Seq and Ack belong, and this build would still
// agree with itself while no other station read it. wire is public API so
// that independent implementations can be written from the SPEC; these are
// the octets they will send.
func TestOnAirNumbersAreTheSpecs(t *testing.T) {
	if HeaderLen != 9 || MaxPDU != 8192 || Version != 1 || MaxCallsign != 255 || MaxPathHops != 2 {
		t.Errorf("HeaderLen=%d MaxPDU=%d Version=%d MaxCallsign=%d MaxPathHops=%d; the SPEC says 9, 8192, 1, 255, 2",
			HeaderLen, MaxPDU, Version, MaxCallsign, MaxPathHops)
	}
	for _, c := range []struct {
		name      string
		got, want uint8
	}{
		{"FlagAuth", FlagAuth, 0x80}, {"FlagExt", FlagExt, 0x40}, {"FlagReserved", FlagReserved, 0x10},
		{"FlagHasData", FlagHasData, 0x08}, {"FlagPoll", FlagPoll, 0x04},
		{"FlagAnswerer", FlagAnswerer, 0x02},

		{"ExtVersions", ExtVersions, 0x01}, {"ExtAuthSuites", ExtAuthSuites, 0x02},
		{"ExtNonce", ExtNonce, 0x04}, {"ExtKeyID", ExtKeyID, 0x05},
		{"ExtMaxRecvPayload", ExtMaxRecvPayload, 0x08}, {"ExtARQWindow", ExtARQWindow, 0x09},
		{"ExtCompression", ExtCompression, 0x0A}, {"ExtCapability", ExtCapability, 0x0B},
		{"ExtDuration", ExtDuration, 0x0C}, {"ExtHopLimit", ExtHopLimit, 0x0D},
		{"ExtAuthSuiteSelect", ExtAuthSuiteSelect, 0x83}, {"ExtPath", ExtPath, 0x8E},

		{"ReasonNormal", uint8(ReasonNormal), 0x00}, {"ReasonBusy", uint8(ReasonBusy), 0x01},
		{"ReasonUnsupportedVersion", uint8(ReasonUnsupportedVersion), 0x02},
		{"ReasonUnsupportedCritical", uint8(ReasonUnsupportedCritical), 0x03},
		{"ReasonNotAccepting", uint8(ReasonNotAccepting), 0x04},
		{"ReasonAuthRequired", uint8(ReasonAuthRequired), 0x05},
		{"ReasonAuthFailed", uint8(ReasonAuthFailed), 0x06},
		{"ReasonRetryLater", uint8(ReasonRetryLater), 0x07},
		{"ReasonProtocolError", uint8(ReasonProtocolError), 0x08},
		{"ReasonIdleTimeout", uint8(ReasonIdleTimeout), 0x09},
	} {
		if c.got != c.want {
			t.Errorf("%s is 0x%02X; the SPEC assigns it 0x%02X", c.name, c.got, c.want)
		}
	}

	for _, c := range []struct {
		typ       Type
		value     uint8
		name      string
		callsigns bool // false: a session frame, Seq and Ack in their place
		reason    bool
	}{
		{TypeID, 0x01, "ID", true, false},
		{TypeConnect, 0x02, "CONNECT", true, false},
		{TypeConnAck, 0x03, "CONNACK", true, true},
		{TypeData, 0x04, "DATA", false, false},
		{TypeAck, 0x05, "ACK", false, false},
		{TypeNak, 0x06, "NAK", false, true},
		{TypeDisc, 0x07, "DISC", true, true},
		{TypeDiscAck, 0x08, "DISCACK", true, true},
		{TypeBeacon, 0x09, "BEACON", true, false},
		{TypeCQ, 0x0A, "CQ", true, false},
		{TypeSREJ, 0x0B, "SREJ", false, false},
		{TypeMode, 0x0C, "MODE", false, false},
		{TypePing, 0x0D, "PING", true, false},
		{TypePong, 0x0E, "PONG", true, false},
	} {
		if uint8(c.typ) != c.value || c.typ.String() != c.name {
			t.Errorf("%s is type 0x%02X and prints as %q; SPEC 10.3.1 assigns it 0x%02X", c.name, uint8(c.typ), c.typ.String(), c.value)
		}
		// The frame as SPEC 10.8 orders it, built from the row and from
		// nothing in the package: header, addressing, reason, payload.
		want := []byte{c.value, 0x01, 0, 0, 0x04, 0xA1, 0xB2, 0xC3, 0xD4} // FlagPoll; session A1B2C3D4
		if c.callsigns {
			want = append(want, 2, 1, 'A', 'B', 'C')
		} else {
			want = append(want, 0x11, 0x22, 0x33, 0x44)
		}
		if c.reason {
			want = append(want, 0x08)
		}
		want = append(want, 'p')
		want[3] = byte(len(want))

		in := &Frame{
			Type: c.typ, Flags: FlagPoll, Session: 0xA1B2C3D4,
			Src: "AB", Dst: "C", Seq: 0x1122, Ack: 0x3344,
			Reason: ReasonProtocolError, Payload: []byte("p"),
		}
		if raw := mustEncode(t, in); !bytes.Equal(raw, want) {
			t.Errorf("%s encodes as\n  % x\nSPEC 10.8 lays it out as\n  % x", c.name, raw, want)
		}
		got, err := Decode(want)
		if err != nil {
			t.Errorf("%s laid out by hand did not decode: %v", c.name, err)
			continue
		}
		if got.Type != c.typ || got.Flags != FlagPoll || got.Session != 0xA1B2C3D4 || string(got.Payload) != "p" {
			t.Errorf("%s: header or payload misread: %+v", c.name, got)
		}
		if c.callsigns && (got.Src != "AB" || got.Dst != "C" || got.Seq != 0 || got.Ack != 0) {
			t.Errorf("%s carries callsigns AB and C; decoded %q, %q, seq=%d ack=%d", c.name, got.Src, got.Dst, got.Seq, got.Ack)
		}
		if !c.callsigns && (got.Seq != 0x1122 || got.Ack != 0x3344 || got.Src != "" || got.Dst != "") {
			t.Errorf("%s carries Seq 0x1122 and Ack 0x3344; decoded seq=%#x ack=%#x and callsigns %q, %q", c.name, got.Seq, got.Ack, got.Src, got.Dst)
		}
		wantReason := ReasonNormal
		if c.reason {
			wantReason = ReasonProtocolError
		}
		if got.Reason != wantReason {
			t.Errorf("%s: decoded reason %#x; its row of SPEC 10.3.1 makes that %#x", c.name, uint8(got.Reason), uint8(wantReason))
		}
	}
}

func TestEncodeRejectsUndefinedFlagsAndTypes(t *testing.T) {
	if _, err := (&Frame{Type: 0x7F, Src: "A", Dst: "B"}).Encode(); err == nil {
		t.Error("encoding an unassigned type should fail")
	}
	if _, err := (&Frame{Type: TypeData, Flags: 0x01}).Encode(); err == nil {
		t.Error("encoding an undefined flag bit should fail")
	}
}

// FlagAnswerer is the one bit that tells a session frame's two directions
// apart, so it has to survive everything a frame goes through: encoding,
// decoding, and the decode-then-encode a relay does (SPEC §10.5, §30.3). A
// decoder that took it for an unknown advisory bit would clear it, and every
// frame from the answering end would arrive as one from the calling end,
// which that end drops as its own.
func TestFlagAnswererSurvivesEncodingAndARelaysReencoding(t *testing.T) {
	for _, typ := range []Type{TypeData, TypeAck, TypeSREJ, TypeNak, TypeMode} {
		for _, flags := range []uint8{FlagAnswerer, FlagAnswerer | FlagPoll, FlagPoll, 0} {
			raw, err := (&Frame{Type: typ, Session: 7, Seq: 1, Ack: 2, Flags: flags}).Encode()
			if err != nil {
				t.Fatalf("%v with flags %#02x does not encode: %v", typ, flags, err)
			}
			if raw[4] != flags {
				t.Fatalf("%v with flags %#02x went out with %#02x in the flags octet", typ, flags, raw[4])
			}
			f, err := Decode(raw)
			if err != nil {
				t.Fatalf("%v with flags %#02x does not decode: %v", typ, flags, err)
			}
			if f.Flags != flags {
				t.Fatalf("%v sent with flags %#02x decoded with %#02x", typ, flags, f.Flags)
			}
			again, err := f.Encode()
			if err != nil || !bytes.Equal(again, raw) {
				t.Fatalf("%v with flags %#02x re-encodes as % x (%v); want the octets it arrived as", typ, flags, again, err)
			}
		}
	}
}

func TestOversizedFrameRefused(t *testing.T) {
	if _, err := (&Frame{Type: TypeData, Payload: make([]byte, MaxPDU)}).Encode(); err == nil {
		t.Error("a frame beyond the maximum should be refused")
	}
}

// MaxPDU binds the receiver too: its comment promises a rejection rather than
// an allocation, and Encode alone cannot keep that promise for a frame built
// by somebody else's encoder. The frame here is well-formed in every other
// respect — length field agreeing, known type, current version — so the only
// ground for refusal is the size itself.
func TestOversizedFrameRefusedOnDecode(t *testing.T) {
	raw := make([]byte, MaxPDU+1)
	raw[0] = uint8(TypeData)
	raw[1] = Version
	raw[2], raw[3] = byte(len(raw)>>8), byte(len(raw)) // length field agrees with the frame
	if _, err := Decode(raw); !errors.Is(err, ErrMalformed) {
		t.Fatalf("an over-limit frame must be refused at decode, got %v", err)
	}
}

// Long identifiers must cost airtime only when a session is set up.
func TestSessionFramesStayCompact(t *testing.T) {
	long := strings.Repeat("L", 40)
	data := mustEncode(t, &Frame{Type: TypeData, Session: 1, Src: long, Dst: long, Payload: []byte("hi")})
	if want := HeaderLen + 4 + 2; len(data) != want {
		t.Fatalf("data frame is %d octets, want %d — callsigns must not be carried", len(data), want)
	}
	conn := mustEncode(t, &Frame{Type: TypeConnect, Src: long, Dst: long})
	if len(conn) <= len(data) {
		t.Fatal("connect frames are expected to carry the callsigns")
	}
}

// Unrecognised advisory bits must be ignored, and ignoring them has to mean
// dropping them: a frame that decodes but cannot be re-encoded cannot be
// relayed, stored and forwarded, or round-tripped through a test — which
// defeats the forward compatibility the advisory nibble exists for. Found by
// FuzzDecode, which produced flags 0x21 within seconds.
func TestUnknownAdvisoryFlagsAreDroppedNotCarried(t *testing.T) {
	raw, err := (&Frame{Type: TypeData, Version: Version, Session: 7,
		Flags: FlagPoll, Payload: []byte("x")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	raw[4] |= 0x01 // an advisory bit no version defines yet

	f, err := Decode(raw)
	if err != nil {
		t.Fatalf("an unknown advisory bit must not be rejected: %v", err)
	}
	if f.Flags&0x01 != 0 {
		t.Errorf("flags = %#02x; the unknown advisory bit was kept rather than ignored", f.Flags)
	}
	if f.Flags&FlagPoll == 0 {
		t.Errorf("flags = %#02x; a known flag was lost", f.Flags)
	}
	if _, err := f.Encode(); err != nil {
		t.Errorf("a decoded frame must be re-encodable, got: %v", err)
	}
}

// A critical bit nobody understands still has to be refused — dropping the
// advisory ones must not have loosened that.
func TestUnknownCriticalFlagsAreStillRefused(t *testing.T) {
	raw, err := (&Frame{Type: TypeData, Version: Version, Session: 7,
		Payload: []byte("x")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	raw[4] |= FlagReserved
	if _, err := Decode(raw); err == nil {
		t.Error("a reserved critical flag was accepted")
	}
}

// The encoder must refuse what the decoder rejects. FlagReserved sits in
// knownFlags because Decode has to recognise it well enough to reject it,
// which left Encode willing to build a frame no conforming station — this one
// included — will accept: airtime spent on a burst that cannot be read by
// construction.
func TestEncodeRefusesReservedFlag(t *testing.T) {
	f := &Frame{Type: TypeID, Version: 1, Src: "SM0ABC", Flags: FlagReserved}
	if _, err := f.Encode(); !errors.Is(err, ErrMalformed) {
		t.Fatalf("Encode with FlagReserved set returned %v; want ErrMalformed — the decoder rejects this frame, so nothing may emit it", err)
	}
	f.Flags = 0
	if _, err := f.Encode(); err != nil {
		t.Fatalf("the same frame without the reserved bit must encode: %v", err)
	}
}

// The retired fragment bit must be refused in both directions, and this test
// exists because deleting it was nearly a forward-compatibility bug. The
// criticality test used to compare unknown bits against the set of critical
// flags this version names; drop a name from that set and its bit stops being
// critical, so 0x20 would have become an advisory bit silently stripped on
// decode — the exact opposite of what the high nibble means. Testing the bit
// by value rather than by name is what keeps the rule honest.
func TestTheRetiredFragmentBitIsStillCritical(t *testing.T) {
	const retired uint8 = 0x20

	raw, err := (&Frame{Type: TypeData, Version: Version, Session: 7,
		Payload: []byte("x")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	raw[4] |= retired
	if _, err := Decode(raw); !errors.Is(err, ErrCriticalFlag) {
		t.Fatalf("a frame carrying the retired fragment bit decoded with %v; an unrecognised critical bit must be refused, not stripped", err)
	}

	if _, err := (&Frame{Type: TypeData, Version: Version, Session: 7,
		Flags: retired, Payload: []byte("x")}).Encode(); !errors.Is(err, ErrMalformed) {
		t.Fatalf("Encode emitted the retired fragment bit (%v); nothing may put on the air what every decoder refuses", err)
	}
}

// IsBroadcast decides, in seven places across the tree, whether a destination
// names one station or the channel. Every one of those callers reads it the
// same way: a broadcast destination is never acknowledged, never retried, and
// never accepted as this station's own callsign. It had no direct test.
//
// What is worth pinning is the normalisation, because the callers do not do
// any of their own. `cq` arriving in lower case from a host command, or with
// the trailing space a line-oriented protocol leaves behind, must still be
// recognised — otherwise a session layer sets up an ARQ exchange against the
// whole channel and waits for an acknowledgement that cannot come from
// anyone in particular.
func TestIsBroadcastNormalisesBeforeDeciding(t *testing.T) {
	for _, dst := range []string{"CQ", "cq", "Cq", " CQ ", "\tcq\n", "ALL", "all", " All "} {
		if !IsBroadcast(dst) {
			t.Errorf("%q is not recognised as a broadcast; a caller would ARQ against the channel", dst)
		}
	}
	// Not broadcasts. The near-misses matter more than the obvious ones: a
	// station legitimately called CQ2ABC must not have its traffic silently
	// treated as unaddressed, which a prefix match would do.
	for _, dst := range []string{"", "SM0ABC", "CQ2ABC", "ALLEN", "CQ-7", "ALL0", "C", "A"} {
		if IsBroadcast(dst) {
			t.Errorf("%q is treated as a broadcast; traffic addressed to it would go unacknowledged", dst)
		}
	}
	// A broadcast name is a valid callsign as far as ValidCallsign is
	// concerned — it is well-formed. The two checks are therefore not
	// interchangeable, and the callers that refuse a station named CQ must
	// ask both. This asserts the overlap so that collapsing them into one
	// check fails here rather than on the air.
	if err := ValidCallsign("CQ"); err != nil {
		t.Fatalf("ValidCallsign rejects %q (%v); the IsBroadcast checks beside it would be dead code", "CQ", err)
	}
}

// laid builds a frame by hand: the nine header octets, with a Length field
// that agrees with the buffer, and then exactly the body given. A frame cut
// short without its Length corrected is refused at the header (ErrShort or
// ErrLength) and never reaches a field parser, so a test of the parsers has
// to arrive with the one field every station can read telling the truth.
func laid(typ Type, flags uint8, body ...byte) []byte {
	raw := append([]byte{uint8(typ), 1, 0, 0, flags, 0, 0, 0, 7}, body...)
	raw[2], raw[3] = byte(len(raw)>>8), byte(len(raw))
	return raw
}

// decodeHostile is Decode for input built to break it. The decoder runs on
// whatever a radio hands it, before any authentication, and a bounds check
// that has gone missing shows in Go as a slice out of range: reported here as
// the failure it is rather than as a test binary that died.
func decodeHostile(t *testing.T, raw []byte) (f *Frame, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Decode panicked on % x: %v", raw, r)
			f, err = nil, fmt.Errorf("panic: %v", r)
		}
	}()
	return Decode(raw)
}

// SPEC 10.8 and decoder rule 6 of 10.13: a body that ends inside the callsign
// lengths, the callsigns, Seq/Ack, the reason octet, the extension block's
// size or any TLV MUST be rejected, and 10.10.1 adds the block whose BlockSize
// overruns the frame. These are the frames a hostile or damaged transmitter
// sends with an honest Length, which is why TestTruncationIsAlwaysRejected
// above cannot see them: it cuts the buffer and leaves Length stale, so every
// case it makes dies at the header.
func TestTruncationInsideTheBodyIsRejected(t *testing.T) {
	const nonce = 0x04
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"CONNECT with no body at all", laid(TypeConnect, 0)},
		{"CONNECT ending inside the callsign lengths", laid(TypeConnect, 0, 6)},
		{"CONNECT whose callsigns run past the end", laid(TypeConnect, 0, 6, 4, 'N', '0', 'C', 'A', 'L', 'L', 'W', '1', 'A')},
		{"CONNECT whose source alone runs past the end", laid(TypeConnect, 0, 200, 0, 'N', '0')},
		{"DATA with three octets of Seq and Ack", laid(TypeData, 0, 0, 1, 0)},
		{"CONNACK with callsigns and no reason octet", laid(TypeConnAck, 0, 1, 1, 'A', 'B')},
		{"NAK with Seq and Ack and no reason octet", laid(TypeNak, 0, 0, 1, 0, 2)},
		{"FlagExt and nothing after the callsigns", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B')},
		{"FlagExt and one octet of BlockSize", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0)},
		{"FlagExt on DATA and one octet of BlockSize", laid(TypeData, FlagExt, 0, 1, 0, 2, 0)},
		{"a BlockSize that overruns the frame", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 9, nonce, 2, 'x', 'y')},
		{"a block of one octet", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 1, nonce)},
		{"a block ending inside the second TLV's header", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 4, nonce, 1, 'x', nonce)},
		{"a TLV longer than its block", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 4, nonce, 5, 'x', 'y')},
		// The payload after the block is the frame's, not the TLV's: a decoder
		// that reads the value out of whatever follows has let the sender put
		// payload octets into a negotiated parameter.
		{"a TLV longer than its block, with a payload behind it", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 3, nonce, 3, 'x', 'p', 'q', 'r')},
		// One octet over, the smallest overrun there is: the two cases above run
		// two and three octets past, and a bound that had slipped by one (the
		// TLV's own two-octet header counted as one) refused both of them and
		// took these, as a slice out of range in a decoder that runs on
		// whatever the air delivers. The second has an octet of payload where
		// the missing octet of the value would be, so that there being
		// something to read is no excuse either.
		{"a TLV one octet longer than its block", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 4, nonce, 3, 'x', 'y')},
		{"a TLV one octet longer than its block, with a payload behind it", laid(TypeConnect, FlagExt, 1, 1, 'A', 'B', 0, 4, nonce, 3, 'x', 'y', 'p')},
	} {
		if f, err := decodeHostile(t, tc.raw); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: Decode gave %+v, %v; want ErrMalformed", tc.name, f, err)
		}
	}

	// And the sweep: every frame shape cut at every octet of its body, with
	// Length made to agree. None of these carries a payload, deliberately: a
	// cut inside a payload is a well-formed shorter frame.
	ext := []TLV{{Type: ExtNonce, Value: []byte("12345678")}}
	for _, whole := range []*Frame{
		{Type: TypeConnect, Src: "N0CALL", Dst: "W1AW", Extensions: ext},
		{Type: TypeConnAck, Src: "N0CALL", Dst: "W1AW", Reason: ReasonBusy, Extensions: ext},
		{Type: TypeData, Session: 7, Seq: 1, Ack: 2, Extensions: ext},
		{Type: TypeNak, Session: 7, Seq: 1, Ack: 2, Reason: ReasonProtocolError, Extensions: ext},
	} {
		full := mustEncode(t, whole)
		for n := HeaderLen; n < len(full); n++ {
			cut := append([]byte(nil), full[:n]...)
			cut[2], cut[3] = byte(n>>8), byte(n)
			if f, err := decodeHostile(t, cut); !errors.Is(err, ErrMalformed) {
				t.Errorf("%s cut to %d of %d octets, Length agreeing: Decode gave %+v, %v; want ErrMalformed",
					whole.Type, n, len(full), f, err)
			}
		}
	}
}

// SPEC 10.10.1: duplicate types are not rejected, and a lookup by type uses
// the first occurrence. Nothing in the tree built a frame with one type twice,
// so Extension returning the last passed every test. (PathOf has its own loop
// and its own test, in path_test.go.)
func TestOfTwoExtensionsOfOneTypeTheFirstIsUsed(t *testing.T) {
	f, err := Decode(mustEncode(t, &Frame{Type: TypeConnect, Src: "A", Dst: "B", Extensions: []TLV{
		{Type: ExtNonce, Value: []byte("first---")},
		{Type: ExtARQWindow, Value: []byte{8}},
		{Type: ExtNonce, Value: []byte("second--")},
	}}))
	if err != nil {
		t.Fatalf("duplicate extension types are not a reason to refuse a frame: %v", err)
	}
	if len(f.Extensions) != 3 || string(f.Extensions[0].Value) != "first---" || string(f.Extensions[2].Value) != "second--" {
		t.Fatalf("both occurrences must survive decoding, in order; got %+v", f.Extensions)
	}
	if v, ok := f.Extension(ExtNonce); !ok || string(v) != "first---" {
		t.Errorf("Extension(ExtNonce) = %q, %v; SPEC 10.10.1 says the first occurrence", v, ok)
	}
	// Type identity is the whole octet (SPEC 10.10.3): the critical form of
	// an assigned number is a different type, and an absent one is absent.
	if v, ok := f.Extension(ExtNonce | 0x80); ok || v != nil {
		t.Errorf("Extension(0x84) = %q, %v on a frame that carries 0x04 only", v, ok)
	}
	if v, ok := f.Extension(ExtDuration); ok || v != nil {
		t.Errorf("Extension of a type the frame does not carry = %q, %v", v, ok)
	}
}

// The encoder's bounds on what a one-octet length can state (SPEC 10.8.1,
// 10.10.1). A 256-octet callsign or extension value that got past them would
// go out with its length cast to uint8, which is 0: the length octet says
// "absent" and every receiver reads the 256 octets as whatever comes next.
// The accepting edge, exactly 255, was tested for callsigns; the refusing
// edge was tested for neither inside this package.
func TestEncodeRefusesWhatALengthOctetCannotState(t *testing.T) {
	long := strings.Repeat("X", 256)
	if err := ValidCallsign(long); !errors.Is(err, ErrCallsign) {
		t.Errorf("ValidCallsign accepted 256 octets (%v)", err)
	}
	if _, err := (&Frame{Type: TypeConnect, Src: long, Dst: "B"}).Encode(); !errors.Is(err, ErrCallsign) {
		t.Errorf("Encode took a 256-octet source (%v)", err)
	}
	if _, err := (&Frame{Type: TypeConnect, Src: "A", Dst: long}).Encode(); !errors.Is(err, ErrCallsign) {
		t.Errorf("Encode took a 256-octet destination (%v)", err)
	}
	if _, err := (&Frame{Type: TypeConnect, Src: "A", Dst: "B", Extensions: []TLV{
		{Type: 0x40, Value: make([]byte, 256)},
	}}).Encode(); !errors.Is(err, ErrMalformed) {
		t.Errorf("Encode took a 256-octet extension value (%v)", err)
	}

	val := bytes.Repeat([]byte{0xA5}, 255)
	raw := mustEncode(t, &Frame{Type: TypeConnect, Src: "A", Dst: "B", Extensions: []TLV{{Type: 0x40, Value: val}}})
	if raw[HeaderLen+4] != 0x01 || raw[HeaderLen+5] != 0x01 || raw[HeaderLen+7] != 0xFF {
		t.Errorf("a 255-octet value: BlockSize % x, TLV length %#x; want 01 01 and 0xff", raw[HeaderLen+4:HeaderLen+6], raw[HeaderLen+7])
	}
	f, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Extension(0x40); !ok || !bytes.Equal(v, val) {
		t.Errorf("a 255-octet extension value did not survive the round trip (%d octets, %v)", len(v), ok)
	}
}

// SPEC 10.5: FlagExt is set if and only if the frame carries an extension,
// "overriding whatever the caller supplied", and a receiver MUST tolerate the
// flag with an empty block. Only "set when there is one" was tested. The
// other half is the dangerous one: FlagExt left standing on a frame with no
// block makes every receiver read the first two payload octets as BlockSize.
func TestFlagExtIsDerivedNotSupplied(t *testing.T) {
	raw := mustEncode(t, &Frame{Type: TypeData, Flags: FlagExt | FlagPoll, Session: 7, Seq: 1, Ack: 2, Payload: []byte{0x00, 0x05, 'h', 'e', 'l', 'l', 'o'}})
	want := []byte{0x04, 0x01, 0x00, 0x14, 0x04, 0, 0, 0, 7, 0, 1, 0, 2, 0x00, 0x05, 'h', 'e', 'l', 'l', 'o'}
	if !bytes.Equal(raw, want) {
		t.Errorf("FlagExt supplied with no extensions encodes as\n  % x\nwant it cleared and no BlockSize written:\n  % x", raw, want)
	}

	// The frame a conforming sender never produces and a receiver tolerates:
	// the flag, a BlockSize of zero, then the payload.
	f, err := Decode(laid(TypeData, 0x40, 0, 1, 0, 2, 0x00, 0x00, 'h', 'i'))
	if err != nil {
		t.Fatalf("FlagExt with an empty block must be tolerated: %v", err)
	}
	if len(f.Extensions) != 0 || string(f.Payload) != "hi" || f.Seq != 1 || f.Ack != 2 {
		t.Errorf("FlagExt with an empty block decoded as %+v; want no extensions and the payload \"hi\"", f)
	}
}

// SPEC 10.2: a sender MUST NOT emit more than 8192 octets and a receiver
// treats more as invalid. The tests beside this one stand 13 octets and 1
// octet outside the bound, and nothing stood on it, so each side could move
// by a few octets, in either direction, unnoticed.
func TestMaxPDUIsExact(t *testing.T) {
	const overhead = 9 + 4 // header, Seq and Ack
	raw := mustEncode(t, &Frame{Type: TypeData, Session: 1, Payload: make([]byte, 8192-overhead)})
	if len(raw) != 8192 {
		t.Fatalf("a DATA frame with %d octets of payload is %d octets, want 8192", 8192-overhead, len(raw))
	}
	if f, err := Decode(raw); err != nil || len(f.Payload) != 8192-overhead {
		t.Errorf("a frame of exactly 8192 octets must decode: %v", err)
	}
	if _, err := (&Frame{Type: TypeData, Session: 1, Payload: make([]byte, 8192-overhead+1)}).Encode(); !errors.Is(err, ErrMalformed) {
		t.Errorf("Encode built a frame of 8193 octets (%v)", err)
	}
}

// A decoded Frame outlives the buffer it was decoded from: the session layer
// holds payloads until the host has read them, and nothing obliges a caller
// to keep its receive buffer untouched meanwhile. So the Frame must own its
// payload and its extension values, which Decode copies out; either one left
// as a view into the input would change under the holder the moment the
// buffer was reused.
//
// The callsigns are not checked: Decode makes them with a string conversion,
// which copies, so no assertion on them could fail short of package unsafe.
func TestDecodedFrameDoesNotAliasItsInput(t *testing.T) {
	raw := mustEncode(t, &Frame{
		Type: TypeConnect, Src: "N0CALL", Dst: "W1AW",
		Extensions: []TLV{{Type: ExtNonce, Value: []byte("12345678")}},
		Payload:    []byte("payload"),
	})
	f, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		raw[i] = 0xFF // the caller reuses its buffer
	}
	if string(f.Payload) != "payload" {
		t.Errorf("the payload changed with the input buffer: %q", f.Payload)
	}
	if v, _ := f.Extension(ExtNonce); string(v) != "12345678" {
		t.Errorf("an extension value changed with the input buffer: %q", v)
	}
}

// SPEC 10.5.2: a version-1 decoder that has negotiated no authentication
// treats the trailer as payload; the split is the authentication layer's.
// So a FlagAuth frame decodes, keeps the flag, carries every trailing octet,
// and goes back out as it came in. FlagAuth had no test anywhere: dropped
// from the flags this build knows, it becomes an unknown critical bit and
// every authenticated frame is refused, and a relay cannot pass one on.
func TestFlagAuthFramesDecodeWithTheTrailerInThePayload(t *testing.T) {
	raw := laid(TypeData, 0x80, 0, 9, 0, 3, 't', 'r', 'a', 'f', 'f', 'i', 'c', 0xDE, 0xAD, 0xBE, 0xEF)
	f, err := Decode(raw)
	if err != nil {
		t.Fatalf("a frame carrying FlagAuth was refused: %v", err)
	}
	if f.Flags != 0x80 {
		t.Errorf("flags = %#02x; FlagAuth must survive decoding for the authentication layer to find", f.Flags)
	}
	if !bytes.Equal(f.Payload, raw[HeaderLen+4:]) {
		t.Errorf("payload = % x; want the traffic and the trailer, % x", f.Payload, raw[HeaderLen+4:])
	}
	if again, err := f.Encode(); err != nil || !bytes.Equal(again, raw) {
		t.Errorf("a FlagAuth frame re-encodes as % x (%v); want the octets it arrived as", again, err)
	}
}

// PeekLength and PeekVersion are how a station skips a frame it cannot
// otherwise read (SPEC 10.1), and their second result is what says there was
// a field to read at all. A caller trusting ok on two octets of noise would
// skip by a length that was never sent.
func TestPeekingAtLessThanTheFieldSaysSo(t *testing.T) {
	buf := []byte{0x04, 0x01, 0x12, 0x34}
	for n := 0; n < 4; n++ {
		if l, ok := PeekLength(buf[:n]); ok || l != 0 {
			t.Errorf("PeekLength of %d octets = %d, %v; the Length field ends at octet 3", n, l, ok)
		}
	}
	if l, ok := PeekLength(buf); !ok || l != 0x1234 {
		t.Errorf("PeekLength of four octets = %#x, %v; want 0x1234", l, ok)
	}
	for n := 0; n < 2; n++ {
		if v, ok := PeekVersion(buf[:n]); ok || v != 0 {
			t.Errorf("PeekVersion of %d octets = %d, %v; the Version field is octet 1", n, v, ok)
		}
	}
	if v, ok := PeekVersion(buf[:2]); !ok || v != 1 {
		t.Errorf("PeekVersion of two octets = %d, %v; want 1", v, ok)
	}
}
