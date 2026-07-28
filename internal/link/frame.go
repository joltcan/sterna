// Package link carries a connected session over a phy frame service.
//
// M0 implements stop-and-wait ARQ: one outstanding frame, acknowledged before
// the next is sent. It is the simplest thing that reliably moves a message, and
// it is enough to bring up a real Winlink session end to end. The windowed
// selective-repeat design with soft combining that the project actually wants
// replaces this in M2, behind the same interface.
package link

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Version is the wire-format version carried in every frame. Control frames
// are the one part of the protocol that must never change incompatibly: a
// station running a much older or newer build has to remain able to identify
// us and to tear a session down cleanly.
const Version = 1

// Type identifies a link frame.
type Type byte

const (
	TypeID      Type = 1 // station identification, cleartext, unconditional
	TypeConnect Type = 2
	TypeConnAck Type = 3
	TypeData    Type = 4
	TypeAck     Type = 5
	TypeNak     Type = 6
	TypeDisc    Type = 7
	TypeDiscAck Type = 8
)

func (t Type) String() string {
	switch t {
	case TypeID:
		return "ID"
	case TypeConnect:
		return "CONNECT"
	case TypeConnAck:
		return "CONNACK"
	case TypeData:
		return "DATA"
	case TypeAck:
		return "ACK"
	case TypeNak:
		return "NAK"
	case TypeDisc:
		return "DISC"
	case TypeDiscAck:
		return "DISCACK"
	default:
		return fmt.Sprintf("TYPE(%d)", byte(t))
	}
}

// MaxCallsign is the largest station identifier the wire format can carry. It
// is the field's structural limit, not a policy: the protocol deliberately does
// not decide what a valid identifier looks like.
//
// Fixed-width six-character callsigns are an AX.25 restriction that nothing
// here inherits. Real deployments use longer identifiers — portable prefixes
// with slashes, SSIDs, tactical addresses, and organisational identifiers that
// pair a number with a station ID. Any application-layer rules about which of
// those are acceptable belong to the application, not to the modem, so that a
// non-Winlink user of this protocol is not boxed in by Winlink's conventions.
const MaxCallsign = 255

// Frame is one link-layer protocol data unit.
//
// Callsigns travel in clear text and are never compressed or obscured. That is
// a hard rule, not a default: amateur licences everywhere require the station
// to be identifiable from the transmission itself.
//
// They are not, however, repeated in every frame. Once a session is
// established, the session identifier names the link, so data and
// acknowledgement frames carry no callsigns at all. That keeps long
// identifiers almost free: they cost airtime only in the connect handshake and
// in the periodic identification frame, instead of on every single frame.
type Frame struct {
	Version byte
	Type    Type
	Flags   byte
	Session uint16
	Seq     uint16
	Src     string
	Dst     string
	Payload []byte
}

const headerLen = 8

// CarriesCallsigns reports whether a frame type names its stations. Session
// frames identify the link by session number instead.
func (t Type) CarriesCallsigns() bool {
	switch t {
	case TypeData, TypeAck, TypeNak:
		return false
	default:
		return true
	}
}

// ValidCallsign checks a station identifier against the few constraints that
// are genuinely structural. It intentionally imposes no character-class or
// length policy beyond these: whitespace would break host-protocol parsing,
// control characters would corrupt terminals and logs, and the length bound is
// the wire field itself.
func ValidCallsign(s string) error {
	if s == "" {
		return fmt.Errorf("link: callsign is empty")
	}
	if len(s) > MaxCallsign {
		return fmt.Errorf("link: callsign of %d bytes exceeds the %d-byte field", len(s), MaxCallsign)
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("link: callsign %q contains whitespace or control characters", s)
		}
	}
	return nil
}

// known reports whether the type is one this version defines. Unknown types
// are rejected rather than ignored: a frame we cannot interpret is not one we
// should act on.
func (t Type) known() bool {
	return t >= TypeID && t <= TypeDiscAck
}

// Encode serialises a frame.
//
// Case is preserved exactly as given. Comparison elsewhere is case-insensitive,
// but the protocol has no business rewriting an operator's identifier.
func (f *Frame) Encode() ([]byte, error) {
	src, dst := f.Src, f.Dst
	if !f.Type.CarriesCallsigns() {
		src, dst = "", ""
	}
	if len(src) > MaxCallsign || len(dst) > MaxCallsign {
		return nil, fmt.Errorf("link: callsign exceeds the %d-byte field", MaxCallsign)
	}
	if !f.Type.known() {
		return nil, fmt.Errorf("link: refusing to encode unknown frame type %d", byte(f.Type))
	}
	out := make([]byte, headerLen, headerLen+len(src)+len(dst)+len(f.Payload))
	out[0] = Version<<4 | byte(f.Type)&0x0f
	out[1] = f.Flags
	binary.BigEndian.PutUint16(out[2:4], f.Session)
	binary.BigEndian.PutUint16(out[4:6], f.Seq)
	out[6] = byte(len(src))
	out[7] = byte(len(dst))
	out = append(out, src...)
	out = append(out, dst...)
	out = append(out, f.Payload...)
	return out, nil
}

// Decode parses a frame. It is strict: anything malformed is rejected rather
// than guessed at, because the caller cannot tell a corrupted frame from a
// hostile one.
func Decode(b []byte) (*Frame, error) {
	if len(b) < headerLen {
		return nil, fmt.Errorf("link: frame of %d bytes is shorter than the header", len(b))
	}
	if v := b[0] >> 4; v != Version {
		return nil, fmt.Errorf("link: unsupported protocol version %d", v)
	}
	f := &Frame{
		Version: b[0] >> 4,
		Type:    Type(b[0] & 0x0f),
		Flags:   b[1],
		Session: binary.BigEndian.Uint16(b[2:4]),
		Seq:     binary.BigEndian.Uint16(b[4:6]),
	}
	srcLen, dstLen := int(b[6]), int(b[7])
	if len(b) < headerLen+srcLen+dstLen {
		return nil, fmt.Errorf("link: frame truncated inside callsigns")
	}
	f.Src = string(b[headerLen : headerLen+srcLen])
	f.Dst = string(b[headerLen+srcLen : headerLen+srcLen+dstLen])
	// Callsigns arrive from the air and are echoed into the host protocol,
	// which is line- and space-delimited. An identifier containing a space,
	// newline or control character would let a remote station inject
	// fabricated responses into a client's command stream, so reject it here
	// rather than trusting every consumer downstream to escape it.
	if f.Src != "" {
		if err := ValidCallsign(f.Src); err != nil {
			return nil, fmt.Errorf("link: source %w", err)
		}
	}
	if f.Dst != "" {
		if err := ValidCallsign(f.Dst); err != nil {
			return nil, fmt.Errorf("link: destination %w", err)
		}
	}
	if !f.Type.known() {
		return nil, fmt.Errorf("link: unknown frame type %d", byte(f.Type))
	}
	payload := b[headerLen+srcLen+dstLen:]
	f.Payload = make([]byte, len(payload))
	copy(f.Payload, payload)
	return f, nil
}

// SameCall compares two station identifiers. Comparison is case-insensitive
// and ignores surrounding whitespace, but is otherwise exact — no prefix
// matching, no stripping of SSIDs or portable indicators, because those carry
// meaning that only the application understands.
func SameCall(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// IsBroadcast reports whether a destination addresses more than one station.
// Group and net addresses are ordinary identifiers, so this is the one place
// that assigns them meaning.
func IsBroadcast(dst string) bool {
	d := strings.ToUpper(strings.TrimSpace(dst))
	return d == "CQ" || d == "ALL"
}

// forMe reports whether we should act on a frame.
//
// Frames that name a destination are matched on the callsign. Frames that do
// not — data and acknowledgements — belong to whichever session they cite, so
// they are accepted only while that session is ours. Without the session check
// an unaddressed frame from any station on the channel would be treated as
// part of our conversation.
func forMe(f *Frame, mycall string, session uint16, connected bool) bool {
	if !f.Type.CarriesCallsigns() {
		return connected && f.Session == session
	}
	if f.Dst == "" || IsBroadcast(f.Dst) {
		return true
	}
	return SameCall(f.Dst, mycall)
}
