package link

import (
	"strings"
	"testing"
)

// The protocol must not inherit AX.25's six-character callsign restriction.
// Real stations use portable prefixes, SSIDs, tactical addresses, and
// organisational identifiers; deciding which of those are acceptable is the
// application's job, not the modem's.
func TestCallsignsAreNotRestrictedToAX25Shapes(t *testing.T) {
	for _, call := range []string{
		"N0CALL",
		"SM0ABC-10",
		"DL/N0CALL/P",
		"W1AW",
		"LONGTACTICALADDRESS",
		"12345/ABC12DE",
		"net-control-1",
		strings.Repeat("X", MaxCallsign),
	} {
		if err := ValidCallsign(call); err != nil {
			t.Errorf("ValidCallsign(%q) rejected a legitimate identifier: %v", call, err)
		}
		f := &Frame{Type: TypeConnect, Src: call, Dst: call}
		raw, err := f.Encode()
		if err != nil {
			t.Errorf("Encode with callsign %q: %v", call, err)
			continue
		}
		got, err := Decode(raw)
		if err != nil {
			t.Errorf("Decode with callsign %q: %v", call, err)
			continue
		}
		if got.Src != call || got.Dst != call {
			t.Errorf("callsign round-trip changed %q into src=%q dst=%q", call, got.Src, got.Dst)
		}
	}
}

// Case must survive the round trip: rewriting an operator's identifier is not
// the protocol's business, even though comparison ignores case.
func TestCallsignCasePreservedButComparedInsensitively(t *testing.T) {
	f := &Frame{Type: TypeConnect, Src: "MixedCase-1", Dst: "n0call"}
	raw, _ := f.Encode()
	got, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Src != "MixedCase-1" || got.Dst != "n0call" {
		t.Fatalf("case was altered: src=%q dst=%q", got.Src, got.Dst)
	}
	if !SameCall("N0CALL", "n0call") || !SameCall(" N0CALL ", "N0Call") {
		t.Error("SameCall should ignore case and surrounding whitespace")
	}
	if SameCall("N0CALL", "N0CALL-1") {
		t.Error("SameCall must not match across differing SSIDs")
	}
}

func TestValidCallsignRejectsOnlyStructuralProblems(t *testing.T) {
	for _, bad := range []string{"", "has space", "tab\there", "null\x00byte", strings.Repeat("X", MaxCallsign+1)} {
		if err := ValidCallsign(bad); err == nil {
			t.Errorf("ValidCallsign(%q) should have failed", bad)
		}
	}
}

// Session frames omit callsigns entirely, so a long identifier costs airtime
// only during setup rather than on every frame.
func TestSessionFramesOmitCallsigns(t *testing.T) {
	long := strings.Repeat("L", 32)
	data := &Frame{Type: TypeData, Session: 0x1234, Seq: 7, Src: long, Dst: long, Payload: []byte("hello")}
	raw, err := data.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if want := headerLen + len("hello"); len(raw) != want {
		t.Fatalf("data frame carried callsigns: %d bytes, want %d", len(raw), want)
	}
	got, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Src != "" || got.Dst != "" {
		t.Fatalf("expected no callsigns on a data frame, got src=%q dst=%q", got.Src, got.Dst)
	}
	if got.Session != 0x1234 || got.Seq != 7 || string(got.Payload) != "hello" {
		t.Fatalf("session frame did not round-trip: %+v", got)
	}

	connect := &Frame{Type: TypeConnect, Src: long, Dst: long}
	craw, _ := connect.Encode()
	if len(craw) <= len(raw) {
		t.Fatal("connect frames are expected to carry the callsigns")
	}
}

// An unaddressed session frame must only be accepted inside the session it
// cites, or any station on the channel could inject data into our conversation.
func TestSessionFramesAreScopedToTheirSession(t *testing.T) {
	f := &Frame{Type: TypeData, Session: 100}
	if !forMe(f, "N0CALL", 100, true) {
		t.Error("a data frame citing our session should be accepted")
	}
	if forMe(f, "N0CALL", 999, true) {
		t.Error("a data frame citing a different session must be rejected")
	}
	if forMe(f, "N0CALL", 100, false) {
		t.Error("a data frame must be rejected when no session is established")
	}
}

func TestAddressedFramesMatchCallsignOrBroadcast(t *testing.T) {
	if !forMe(&Frame{Type: TypeConnect, Dst: "n0call"}, "N0CALL", 0, false) {
		t.Error("a connect addressed to us, in any case, should be accepted")
	}
	if forMe(&Frame{Type: TypeConnect, Dst: "OTHER"}, "N0CALL", 0, false) {
		t.Error("a connect addressed elsewhere must be rejected")
	}
	for _, b := range []string{"CQ", "ALL", "cq"} {
		if !forMe(&Frame{Type: TypeConnect, Dst: b}, "N0CALL", 0, false) {
			t.Errorf("broadcast destination %q should be accepted", b)
		}
	}
}

func TestDecodeRejectsTruncatedFrames(t *testing.T) {
	full, _ := (&Frame{Type: TypeConnect, Src: "N0CALL", Dst: "W1AW"}).Encode()
	for n := 0; n < len(full); n++ {
		if _, err := Decode(full[:n]); err == nil {
			t.Fatalf("Decode accepted a frame truncated to %d bytes", n)
		}
	}
}

// A remote station must not be able to smuggle host-protocol syntax through a
// callsign. The host interface is line- and space-delimited, so a callsign
// containing a carriage return or a space would let anyone on the channel
// inject fabricated responses into a connected client's command stream.
func TestDecodeRejectsHostProtocolInjection(t *testing.T) {
	for _, hostile := range []string{
		"N0CALL\rCONNECTED EVIL N0CALL 2300",
		"N0CALL DISCONNECTED",
		"N0CALL\nOK",
		"N0CALL\x00",
	} {
		raw, err := (&Frame{Type: TypeConnect, Src: "W1AW", Dst: "N0CALL"}).Encode()
		if err != nil {
			t.Fatal(err)
		}
		// Splice the hostile identifier in as the source callsign.
		forged := append([]byte{}, raw[:headerLen]...)
		forged[6] = byte(len(hostile))
		forged[7] = 0
		forged = append(forged, hostile...)
		if _, err := Decode(forged); err == nil {
			t.Errorf("Decode accepted a callsign carrying host-protocol syntax: %q", hostile)
		}
	}
}

func TestDecodeRejectsUnknownVersionAndType(t *testing.T) {
	raw, _ := (&Frame{Type: TypeConnect, Src: "N0CALL", Dst: "W1AW"}).Encode()
	bad := append([]byte{}, raw...)
	bad[0] = 9<<4 | byte(TypeConnect)
	if _, err := Decode(bad); err == nil {
		t.Error("Decode accepted an unsupported protocol version")
	}
	bad2 := append([]byte{}, raw...)
	bad2[0] = Version<<4 | 15
	if _, err := Decode(bad2); err == nil {
		t.Error("Decode accepted an undefined frame type")
	}
}
