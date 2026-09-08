package wire

import (
	"errors"
	"strings"
	"testing"
)

func TestPathRoundTrips(t *testing.T) {
	for _, p := range []Path{
		{Hops: []string{"SM0ABC"}, Next: 0, Origin: "SM9ORG"},
		{Hops: []string{"SM0ABC"}, Next: 1, Origin: "SM9ORG-1"},
		{Hops: []string{"SM0ABC", "SM1XYZ-7"}, Next: 0, Origin: "SM9ORG"},
		{Hops: []string{"SM0ABC", "SM1XYZ-7"}, Next: 1, Origin: "SM9ORG"},
		{Hops: []string{"SM0ABC", "SM1XYZ-7"}, Next: 2, Origin: "SM9ORG"},
	} {
		tlv, err := EncodePath(p)
		if err != nil {
			t.Fatalf("%v: EncodePath: %v", p.Hops, err)
		}
		if !tlv.Critical() {
			t.Fatalf("the path extension is not critical; an older station would ignore it " +
				"and deliver a relayed frame as though it had arrived directly")
		}
		got, err := DecodePath(tlv)
		if err != nil {
			t.Fatalf("%v: DecodePath: %v", p.Hops, err)
		}
		if got.Next != p.Next || len(got.Hops) != len(p.Hops) {
			t.Fatalf("round trip changed %+v into %+v", p, got)
		}
		if got.Origin != p.Origin {
			t.Errorf("origin round-tripped %q as %q", p.Origin, got.Origin)
		}
		for i := range p.Hops {
			if got.Hops[i] != p.Hops[i] {
				t.Errorf("hop %d round-tripped %q as %q", i, p.Hops[i], got.Hops[i])
			}
		}
	}
}

// The refusals. Each one is a frame that must not be acted on, and the reason
// it must not is that acting on it would deliver a contact by a route nobody
// chose.
func TestPathRefusesWhatItCannotActOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Path
		want string
	}{
		{"no hops", Path{Hops: nil, Origin: "SM9ORG"}, "direct call"},
		{"too many hops", Path{Hops: []string{"A", "B", "C"}, Origin: "SM9ORG"}, "exceeds"},
		{"next past the end", Path{Hops: []string{"SM0ABC"}, Next: 2, Origin: "SM9ORG"}, "outside"},
		{"negative next", Path{Hops: []string{"SM0ABC"}, Next: -1, Origin: "SM9ORG"}, "outside"},
		{"empty callsign", Path{Hops: []string{""}, Origin: "SM9ORG"}, "empty"},
		{"whitespace in a callsign", Path{Hops: []string{"SM0 ABC"}, Origin: "SM9ORG"}, "whitespace"},
		// A station appearing twice is a loop the hop count cannot see: the
		// frame returns to a relay that has already handled it, and each pass
		// looks like a fresh one.
		{"a station twice", Path{Hops: []string{"SM0ABC", "sm0abc"}, Origin: "SM9ORG"}, "twice"},
		// The origin has to be a real, attributable callsign, or the frame it
		// rides cannot be told apart from the peer's.
		{"no origin", Path{Hops: []string{"SM0ABC"}}, "origin"},
		{"whitespace origin", Path{Hops: []string{"SM0ABC"}, Origin: "SM9 ORG"}, "origin"},
	} {
		if _, err := EncodePath(tc.p); err == nil {
			t.Errorf("%s: encoded without complaint", tc.name)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not mention %q", tc.name, err, tc.want)
		}
	}
}

// A malformed path on the air is refused whole rather than repaired. The rule
// is the tree's: a bad decode must be silent, never wrong.
func TestPathDecodeRefusesMalformedValues(t *testing.T) {
	good, err := EncodePath(Path{Hops: []string{"SM0ABC", "SM1XYZ"}, Next: 1, Origin: "SM9ORG"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		v    []byte
	}{
		{"empty", []byte{}},
		{"origin length only", []byte{3}},
		{"origin runs past the value", []byte{9, 'O', 'R', 'G'}},
		{"zero-length origin", []byte{0, 0, 1, 1, 'A'}},
		{"header only", []byte{3, 'O', 'R', 'G', 0, 1}},
		{"zero hops", []byte{3, 'O', 'R', 'G', 0, 0}},
		{"three hops", []byte{3, 'O', 'R', 'G', 0, 3, 1, 'A', 1, 'B', 1, 'C'}},
		{"a hop of zero length", []byte{3, 'O', 'R', 'G', 0, 1, 0}},
		{"a hop longer than the value", []byte{3, 'O', 'R', 'G', 0, 1, 9, 'A'}},
		{"trailing octet", append(append([]byte(nil), good.Value...), 0)},
		{"next hop past the end", []byte{3, 'O', 'R', 'G', 5, 1, 6, 'S', 'M', '0', 'A', 'B', 'C'}},
	} {
		if _, err := DecodePath(TLV{Type: ExtPath, Value: tc.v}); err == nil {
			t.Errorf("%s: decoded without complaint", tc.name)
		} else if !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrCallsign) {
			t.Errorf("%s: error is neither ErrMalformed nor ErrCallsign: %v", tc.name, err)
		}
	}
	if _, err := DecodePath(TLV{Type: ExtDuration, Value: good.Value}); err == nil {
		t.Error("decoded a path out of an extension that is not one")
	}
}

// Advance is what a relay does, and it must not disturb what it was handed:
// duplicate suppression compares the frame received against the frame about
// to be sent, and a path mutated in place makes those the same object.
func TestAdvanceDoesNotMutateTheReceivedPath(t *testing.T) {
	p := Path{Hops: []string{"SM0ABC", "SM1XYZ"}, Next: 0}
	q := p.Advance()
	if p.Next != 0 {
		t.Errorf("Advance moved the original to %d", p.Next)
	}
	if q.Next != 1 {
		t.Errorf("Advance produced Next=%d, want 1", q.Next)
	}
	if q.NextHop() != "SM1XYZ" {
		t.Errorf("after one hop the next is %q, want SM1XYZ", q.NextHop())
	}
	q.Hops[0] = "CHANGED"
	if p.Hops[0] != "SM0ABC" {
		t.Error("Advance shares the hop slice with the original; a relay editing " +
			"what it forwards would edit what it received")
	}
	// A completed path stays completed rather than running off the end.
	done := Path{Hops: []string{"SM0ABC"}, Next: 1}
	if got := done.Advance(); got.Next != 1 || !got.Delivered() {
		t.Errorf("advancing a delivered path gave Next=%d", got.Next)
	}
	if done.NextHop() != "" {
		t.Errorf("a delivered path names %q as its next hop", done.NextHop())
	}
}

// The path travels on a real frame, through the extension block, and survives
// the frame's own encode and decode.
func TestPathSurvivesAFrameRoundTrip(t *testing.T) {
	f := &Frame{
		Type:    TypeConnect,
		Src:     "SM0ABC",
		Dst:     "SM1XYZ",
		Session: 0x11223344,
	}
	want := Path{Hops: []string{"SM2DIGI"}, Next: 0, Origin: "SM0ABC"}
	if err := SetPath(f, want); err != nil {
		t.Fatal(err)
	}
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(raw)
	if err != nil {
		t.Fatalf("a frame carrying a path did not decode: %v", err)
	}
	got, ok, err := PathOf(back)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("the path did not survive the frame round trip")
	}
	if len(got.Hops) != 1 || got.Hops[0] != "SM2DIGI" || got.Next != 0 || got.Origin != "SM0ABC" {
		t.Fatalf("path came back as %+v", got)
	}

	// SetPath replaces rather than accumulates: a relay that advanced a path
	// twice would otherwise put two of them on the air.
	if err := SetPath(f, want.Advance()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range f.Extensions {
		if e.Type == ExtPath {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("frame carries %d path extensions after a replacement", n)
	}

	// And a frame with no path says so without erroring: a direct call is
	// the ordinary case, not a failure.
	plain := &Frame{Type: TypeConnect, Src: "A", Dst: "B"}
	if _, ok, err := PathOf(plain); ok || err != nil {
		t.Errorf("a frame with no path reported ok=%v err=%v", ok, err)
	}
}
