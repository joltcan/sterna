package wire

import (
	"fmt"
)

// A digipeater path: the stations a frame is to be relayed through, and how
// far along that path it has already come.
//
// # Why this is a critical extension
//
// ExtPath sets the critical bit, so a station that does not understand it
// refuses the frame rather than ignoring the extension and delivering the
// payload. That is deliberate and it is the whole point.
//
// The alternative — advisory, ignore-if-unknown — means an older station
// receiving a relayed frame delivers it as though it had arrived directly.
// The operator is then handed a contact by a path they did not choose and
// cannot see, which is exactly the failure docs/TNC.md refuses a flattened
// `CONNECT … VIA …` to avoid. A refused frame is a link that does not come
// up; a silently mis-attributed one is a log that lies.
//
// # Why not reuse ExtHopLimit
//
// ExtHopLimit (0x0D) is a count, not a route: it bounds how far a frame may
// travel and says nothing about through whom. The two are complementary and a
// forwarding implementation will want both — the limit stops a loop that the
// path alone cannot, because a path can be re-entered by a station that
// appears in it twice.
const (
	// ExtPath carries a Path. Critical: 0x0E with the high bit set.
	ExtPath uint8 = 0x8E

	// MaxPathHops is how many digipeaters one path may name.
	//
	// Two, matching the host dialect's `CONNECT src dst VIA d1 d2`. It is a
	// deliberate ceiling rather than an arbitrary one: every hop is a station
	// keying a transmitter on somebody else's behalf, and each doubles the
	// airtime a single frame costs the channel. A network that needs three
	// hops on VHF wants a different topology, not a longer list.
	MaxPathHops = 2
)

// Path names the relay route of a frame.
//
// Next is an index into Hops: the digipeater that must relay this frame next.
// A frame that has not been relayed at all carries Next = 0; one that has
// completed its path carries Next = len(Hops) and is being delivered to its
// destination. A station relays a frame only when Hops[Next] names it, which
// makes "is this mine to repeat?" a comparison rather than a guess.
type Path struct {
	Hops []string
	Next int
	// Origin names the station that first sent this frame. It rides the path
	// because a session frame (DATA/ACK/SREJ) carries no Src on the wire, so
	// without it a routed frame cannot be attributed to a sender — and the one
	// attribution that matters most is a station recognising its OWN frame
	// coming back off a relay. It does not appear in a route a caller merely
	// requests (connect's via list); it is stamped when the frame is encoded,
	// stays fixed as the frame is relayed (Advance copies it), and is required
	// on the air by EncodePath. A relay never rewrites it.
	Origin string
}

// Delivered reports whether every hop has been traversed, so the next station
// to receive this frame is its destination.
func (p Path) Delivered() bool { return p.Next >= len(p.Hops) }

// NextHop names the station that must relay this frame, or "" when the path
// is complete.
func (p Path) NextHop() string {
	if p.Delivered() {
		return ""
	}
	return p.Hops[p.Next]
}

// Advance returns the path as it should be re-transmitted by the station
// named at Next. It is a value method: a relay must not mutate the path it
// received, because the frame it heard may still need to be matched against
// what it forwards — duplicate suppression compares them.
func (p Path) Advance() Path {
	out := Path{Hops: append([]string(nil), p.Hops...), Next: p.Next, Origin: p.Origin}
	if !out.Delivered() {
		out.Next++
	}
	return out
}

// Validate checks a path is one this version can carry and act on.
func (p Path) Validate() error {
	if len(p.Hops) == 0 {
		return fmt.Errorf("%w: a path with no hops is a direct call, not a path", ErrMalformed)
	}
	if len(p.Hops) > MaxPathHops {
		return fmt.Errorf("%w: %d hops exceeds %d", ErrMalformed, len(p.Hops), MaxPathHops)
	}
	if p.Next < 0 || p.Next > len(p.Hops) {
		return fmt.Errorf("%w: next hop %d is outside a %d-hop path",
			ErrMalformed, p.Next, len(p.Hops))
	}
	for i, h := range p.Hops {
		if err := ValidCallsign(h); err != nil {
			return fmt.Errorf("hop %d: %w", i, err)
		}
	}
	// A station appearing twice is a loop the hop count cannot see, and it is
	// refused here rather than discovered on the air.
	for i := range p.Hops {
		for j := i + 1; j < len(p.Hops); j++ {
			if SameCall(p.Hops[i], p.Hops[j]) {
				return fmt.Errorf("%w: %q appears twice in the path",
					ErrMalformed, p.Hops[i])
			}
		}
	}
	return nil
}

// EncodePath builds the extension carrying a path.
//
// Layout: one octet of origin-callsign length and the origin, then one octet
// of next-hop index, one octet of hop count, then each hop as a length octet
// followed by its callsign. Lengths travel because a callsign has no fixed
// width, and the count travels so the decoder knows when it is done rather
// than reading to the end of the value — a trailing octet then means the two
// ends disagree about the layout, which is refused rather than guessed at.
//
// The origin leads the value deliberately. It changed the layout from an
// earlier version that carried no origin, and a station running that version
// reads this one's origin-length octet where it expects the next-hop index
// and refuses the frame at DecodePath. That is the intended behaviour: origin
// attribution is what stops a relayed frame being mistaken for the peer's or
// for one's own, so a station that cannot read it must not act on the frame.
// Routing stations therefore upgrade together; a mixed pair simply never forms
// a routed session, and direct sessions are unaffected because they carry no
// path at all.
func EncodePath(p Path) (TLV, error) {
	if err := p.Validate(); err != nil {
		return TLV{}, err
	}
	if err := ValidCallsign(p.Origin); err != nil {
		return TLV{}, fmt.Errorf("path origin: %w", err)
	}
	v := make([]byte, 0, 3+len(p.Origin)+len(p.Hops)*8)
	v = append(v, uint8(len(p.Origin))) //nolint:gosec // bounded by ValidCallsign
	v = append(v, p.Origin...)
	v = append(v, uint8(p.Next), uint8(len(p.Hops))) //nolint:gosec // bounded by Validate
	for _, h := range p.Hops {
		v = append(v, uint8(len(h))) //nolint:gosec // bounded by ValidCallsign
		v = append(v, h...)
	}
	if len(v) > 255 {
		return TLV{}, fmt.Errorf("%w: path is %d octets", ErrMalformed, len(v))
	}
	return TLV{Type: ExtPath, Value: v}, nil
}

// DecodePath parses a path extension. Every field is checked and the value
// must be consumed exactly.
func DecodePath(t TLV) (Path, error) {
	if t.Type != ExtPath {
		return Path{}, fmt.Errorf("%w: extension 0x%02x is not a path", ErrMalformed, t.Type)
	}
	v := t.Value
	if len(v) < 1 {
		return Path{}, fmt.Errorf("%w: path is empty", ErrMalformed)
	}
	ol := int(v[0])
	if ol == 0 || len(v) < 1+ol+2 {
		return Path{}, fmt.Errorf("%w: path origin claims %d octets in a %d-octet value",
			ErrMalformed, ol, len(v))
	}
	origin := string(v[1 : 1+ol])
	v = v[1+ol:]
	next, n := int(v[0]), int(v[1])
	if n < 1 || n > MaxPathHops {
		return Path{}, fmt.Errorf("%w: %d hops is outside 1..%d", ErrMalformed, n, MaxPathHops)
	}
	p := Path{Hops: make([]string, 0, n), Next: next, Origin: origin}
	rest := v[2:]
	for i := 0; i < n; i++ {
		if len(rest) < 1 {
			return Path{}, fmt.Errorf("%w: path claims %d hops and ran out at %d", ErrMalformed, n, i)
		}
		l := int(rest[0])
		if l == 0 || len(rest) < 1+l {
			return Path{}, fmt.Errorf("%w: hop %d claims %d octets with %d left",
				ErrMalformed, i, l, len(rest)-1)
		}
		p.Hops = append(p.Hops, string(rest[1:1+l]))
		rest = rest[1+l:]
	}
	if len(rest) != 0 {
		return Path{}, fmt.Errorf("%w: %d octets after the path", ErrMalformed, len(rest))
	}
	if err := p.Validate(); err != nil {
		return Path{}, err
	}
	if err := ValidCallsign(p.Origin); err != nil {
		return Path{}, fmt.Errorf("path origin: %w", err)
	}
	return p, nil
}

// PathOf returns the path a frame carries, if any. The bool is false when the
// frame carries no path extension at all, which is an ordinary direct frame
// and not an error.
func PathOf(f *Frame) (Path, bool, error) {
	for _, t := range f.Extensions {
		if t.Type == ExtPath {
			p, err := DecodePath(t)
			return p, true, err
		}
	}
	return Path{}, false, nil
}

// SetPath attaches a path to a frame, replacing any path already there.
func SetPath(f *Frame, p Path) error {
	t, err := EncodePath(p)
	if err != nil {
		return err
	}
	for i := range f.Extensions {
		if f.Extensions[i].Type == ExtPath {
			f.Extensions[i] = t
			return nil
		}
	}
	f.Extensions = append(f.Extensions, t)
	return nil
}
