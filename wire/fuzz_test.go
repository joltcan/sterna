package wire

import (
	"bytes"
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
		if round.Type != frame.Type || round.Version != frame.Version ||
			round.Session != frame.Session || !bytes.Equal(round.Payload, frame.Payload) {
			t.Fatalf("decode/encode/decode changed the frame:\n first %+v\nsecond %+v", frame, round)
		}
	})
}
