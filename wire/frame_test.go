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

func TestEncodeRejectsUndefinedFlagsAndTypes(t *testing.T) {
	if _, err := (&Frame{Type: 0x7F, Src: "A", Dst: "B"}).Encode(); err == nil {
		t.Error("encoding an unassigned type should fail")
	}
	if _, err := (&Frame{Type: TypeData, Flags: 0x02}).Encode(); err == nil {
		t.Error("encoding an undefined flag bit should fail")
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
