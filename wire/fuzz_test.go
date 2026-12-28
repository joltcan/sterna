package wire

import (
	"bytes"
	"reflect"
	"slices"
	"testing"
)

// Everything this decoder sees arrives from a radio, which means from anyone
// within earshot. It runs before any authentication, so it is the project's
// widest attack surface and the one place a malformed input must be answered
// with an error rather than a panic, an allocation the size of a length field,
// or a slice out of range.
//
// Run longer with:
//
//	go test ./wire/ -run=Fuzz -fuzz=FuzzDecode -fuzztime=2m
func FuzzDecode(f *testing.F) {
	// Seeds: a valid frame, then the shapes that historically break parsers —
	// truncated headers, a length field that disagrees with the buffer, and
	// the empty input.
	seed := &Frame{Type: TypeData, Version: Version, Session: 0x1234,
		Payload: []byte("hello")}
	valid, err := seed.Encode()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add(valid[:HeaderLen])
	f.Add(valid[:HeaderLen-1])
	f.Add([]byte{})
	f.Add([]byte{0x00})
	// A header claiming a payload far larger than what follows.
	huge := append([]byte(nil), valid[:HeaderLen]...)
	huge[2], huge[3] = 0xFF, 0xFF
	f.Add(huge)
	// One of each body shape, so a run of the seeds alone (which is all an
	// ordinary go test does) walks every field parser and not only DATA's:
	// callsigns, a reason octet, an extension block with two TLVs, a path,
	// and the two frames a conforming sender does not produce but a receiver
	// must take, FlagExt with an empty block and FlagAuth with a trailer.
	for _, fr := range []*Frame{
		{Type: TypeID, Src: "N0CALL"},
		{Type: TypeConnect, Session: 0xDEADBEEF, Src: "N0CALL-7", Dst: "W1AW", Extensions: []TLV{
			{Type: ExtNonce, Value: []byte("12345678")}, {Type: ExtARQWindow, Value: []byte{8}}}},
		{Type: TypeConnAck, Session: 9, Src: "W1AW", Dst: "N0CALL-7", Reason: ReasonBusy},
		{Type: TypeData, Session: 9, Seq: 0x1234, Ack: 0x5678, Flags: FlagHasData | FlagPoll, Payload: []byte("traffic")},
		{Type: TypeNak, Session: 9, Seq: 3, Ack: 2, Reason: ReasonProtocolError},
		{Type: TypeSREJ, Session: 9, Ack: 7, Payload: []byte{0xA0}},
	} {
		raw, err := fr.Encode()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	routed := &Frame{Type: TypeConnect, Src: "SM9ORG", Dst: "SM2DST"}
	if err := SetPath(routed, Path{Origin: "SM9ORG", Hops: []string{"SM0ABC", "SM1XYZ"}}); err != nil {
		f.Fatal(err)
	}
	if raw, err := routed.Encode(); err != nil {
		f.Fatal(err)
	} else {
		f.Add(raw)
	}
	f.Add([]byte{0x04, 0x01, 0x00, 0x11, 0x40, 0, 0, 0, 7, 0, 1, 0, 2, 0x00, 0x00, 'h', 'i'})
	f.Add([]byte{0x04, 0x01, 0x00, 0x12, 0x80, 0, 0, 0, 7, 0, 1, 0, 2, 'h', 'i', 0xDE, 0xAD, 0xBE})

	f.Fuzz(func(t *testing.T, data []byte) {
		frame, err := Decode(data)
		if err != nil {
			return // refusing malformed input is the correct outcome
		}
		if frame == nil {
			t.Fatal("Decode returned no error and no frame")
		}
		// Anything accepted must re-encode. A frame that decodes but cannot be
		// reproduced means the decoder invented state the format cannot carry,
		// which is how a parser and a serialiser drift apart.
		again, err := frame.Encode()
		if err != nil {
			t.Fatalf("a frame that decoded could not be re-encoded: %v", err)
		}
		round, err := Decode(again)
		if err != nil {
			t.Fatalf("re-encoded frame no longer decodes: %v", err)
		}
		// Every field, not a sample of them: this comparison used to stop at
		// Type, Version, Session and Payload, so an encoder and a decoder
		// that disagreed about Seq, Ack, the reason, a callsign or an
		// extension agreed here. FlagExt is the one field that may differ,
		// and only one way: a received frame may set it over an empty block,
		// which the encoder does not reproduce (SPEC 10.5).
		if frame.Flags&FlagExt != 0 && len(frame.Extensions) == 0 {
			frame.Flags &^= FlagExt
		}
		if !reflect.DeepEqual(round, frame) {
			t.Fatalf("decode/encode/decode changed the frame:\n first %+v\nsecond %+v", frame, round)
		}
		// And the encoding is settled: what was re-encoded once re-encodes to
		// the same octets, so a frame has one form after its first pass
		// through this build however it arrived.
		third, err := round.Encode()
		if err != nil || !bytes.Equal(third, again) {
			t.Fatalf("a re-encoded frame does not re-encode to itself (%v):\n once  % x\n twice % x", err, again, third)
		}
	})
}

// FuzzDecodePath covers the path extension decoder, which runs on every
// received CONNECT and every routed session frame: a malformed path from any
// transmitter must be refused, never crash the station. Anything accepted must
// survive an encode/decode round trip unchanged, exactly as FuzzDecode requires
// of the frame decoder — a path that decodes to state the encoder cannot carry
// is a decoder that invented something.
func FuzzDecodePath(f *testing.F) {
	valid, err := EncodePath(Path{Origin: "N0CALL", Hops: []string{"W1AW", "K1ABC"}, Next: 0})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid.Value)
	f.Add(valid.Value[:len(valid.Value)-1]) // last hop truncated
	f.Add(valid.Value[:1])                  // origin length with no origin
	f.Add([]byte{})
	f.Add([]byte{0x00})
	f.Add([]byte{0xFF, 'A'})             // origin claims more than there is
	f.Add([]byte{0x01, 'A', 0x00, 0x00}) // zero hops
	f.Add([]byte{0x01, 'A', 0x00, 0xFF}) // more hops than the format allows

	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := DecodePath(TLV{Type: ExtPath, Value: data})
		if err != nil {
			return // refusing malformed input is the correct outcome
		}
		again, err := EncodePath(p)
		if err != nil {
			t.Fatalf("a path that decoded could not be re-encoded: %v (%+v)", err, p)
		}
		// The encoder emits every field verbatim and the decoder must consume
		// the value exactly, so an accepted value has exactly one encoding:
		// re-encoding must reproduce the input byte for byte. A mismatch means
		// the decoder accepted a non-canonical form.
		if !bytes.Equal(again.Value, data) {
			t.Fatalf("an accepted path did not re-encode to the same bytes:\n in  % x\n out % x", data, again.Value)
		}
		round, err := DecodePath(again)
		if err != nil {
			t.Fatalf("re-encoded path no longer decodes: %v", err)
		}
		if round.Origin != p.Origin || round.Next != p.Next || !slices.Equal(round.Hops, p.Hops) {
			t.Fatalf("decode/encode/decode changed the path:\n first %+v\nsecond %+v", p, round)
		}
		// PathOf, which is what the session layer actually calls, must find
		// the same path on a frame carrying this extension.
		fr := &Frame{Extensions: []TLV{{Type: ExtPath, Value: data}}}
		got, ok, err := PathOf(fr)
		if err != nil || !ok {
			t.Fatalf("PathOf disagreed with DecodePath: ok=%v err=%v", ok, err)
		}
		if got.Origin != p.Origin || got.Next != p.Next || !slices.Equal(got.Hops, p.Hops) {
			t.Fatalf("PathOf returned a different path:\n DecodePath %+v\n PathOf     %+v", p, got)
		}
	})
}
