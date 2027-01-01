// Package wire is the on-air frame format.
//
// This package is the normative reference implementation of the frame layer of
// the sterna specification. It is deliberately public, small and free of both
// dependencies and I/O: an independent implementation should be able to read it
// alongside the specification, and the test vectors beside it are the
// conformance suite. Nothing here knows about audio, radios or sessions.
//
// # Invariants
//
// Three fields, four octets, may never change position or meaning, in any
// future version.
// They are what lets a station parse enough of a frame from a version it does
// not understand to log the sender, skip the frame cleanly, and tell the peer
// so:
//
//	octet 0      Type
//	octet 1      Version
//	octets 2..3  Length (uint16, big endian) — the whole PDU, header included
//
// Everything else is version-specific. A receiver that does not recognise the
// version MUST NOT act on the frame, but MUST still be able to skip it, which
// is why Length sits in the invariant prefix.
//
// # Why a length field exists at all
//
// The physical layer already delivers frame boundaries, so a length looks
// redundant. It is not, for three reasons that only appear later and cannot be
// retrofitted: several PDUs can share one transmission (which matters enormously
// on a half-duplex channel where keying costs hundreds of milliseconds), a
// trailer can be appended after the payload, and a fixed-size forward-error-
// correction codeword pads the payload so the real length must be carried
// explicitly. Adding it after deployment has no incremental path — an old
// station cannot find the end of a new frame — so it is here from the start.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Version is the wire format this package implements.
const Version uint8 = 1

// HeaderLen is the fixed header present on every frame.
const HeaderLen = 9

// MaxPDU bounds a single frame. It is generous for the waveforms in view and
// exists to make a corrupt length field a rejection rather than an allocation.
const MaxPDU = 8192

// Type identifies a frame.
//
// The numbering is a contract in itself: the range a type falls in tells a
// receiver what to do when it does not recognise it, so new frame types can be
// introduced without every existing station having to be taught about them
// first. This is the mechanism AX.25 lacked and spent decades regretting.
type Type uint8

const (
	// 0x00–0x3F: core types, frozen in v1. Unknown values here mean the sender
	// is using a later revision of the core protocol; reject and report.
	TypeInvalid Type = 0x00
	TypeID      Type = 0x01 // station identification, cleartext, unconditional
	TypeConnect Type = 0x02
	TypeConnAck Type = 0x03
	TypeData    Type = 0x04
	TypeAck     Type = 0x05
	TypeNak     Type = 0x06
	TypeDisc    Type = 0x07
	TypeDiscAck Type = 0x08
	TypeBeacon  Type = 0x09 // an unconnected datagram, one-to-many: Dst ALL, payload a kind octet and content (SPEC §30.15)
	TypeCQ      Type = 0x0A // calling, the discovery half of chat applications
	TypeSREJ    Type = 0x0B // selective reject: a bitmap of what is missing
	TypeMode    Type = 0x0C // rate and mode negotiation
	TypePing    Type = 0x0D
	TypePong    Type = 0x0E

	// 0x80–0xBF: critical extensions. An unknown type here MUST be refused
	// with a reason code — the sender needs to know it was not understood.
	TypeCriticalBase Type = 0x80
	// 0xC0–0xEF: optional extensions. An unknown type here MUST be ignored
	// silently, leaving the session undisturbed.
	TypeOptionalBase Type = 0xC0
	// 0xF0–0xFF: experimental. Never assigned by the specification, so private
	// work never collides with a future standard type.
	TypeExperimentalBase Type = 0xF0
)

// Handling says what a receiver must do with a type it does not implement.
type Handling int

const (
	// HandlingReject: refuse the frame and tell the sender why.
	HandlingReject Handling = iota
	// HandlingIgnore: discard silently and carry on.
	HandlingIgnore
)

// Handling reports the required behaviour for an unrecognised type.
func (t Type) Handling() Handling {
	if t >= TypeOptionalBase {
		return HandlingIgnore
	}
	return HandlingReject
}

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
	case TypeBeacon:
		return "BEACON"
	case TypeCQ:
		return "CQ"
	case TypeSREJ:
		return "SREJ"
	case TypeMode:
		return "MODE"
	case TypePing:
		return "PING"
	case TypePong:
		return "PONG"
	default:
		return fmt.Sprintf("TYPE(0x%02x)", uint8(t))
	}
}

// known reports whether this build implements the type.
func (t Type) known() bool {
	return t >= TypeID && t <= TypePong
}

// CarriesCallsigns reports whether a type names its stations.
//
// Session frames do not: the session identifier names the link, so a long
// identifier costs airtime only when a session is set up and when the station
// identifies, rather than on every frame.
func (t Type) CarriesCallsigns() bool {
	switch t {
	case TypeData, TypeAck, TypeNak, TypeSREJ, TypeMode:
		return false
	default:
		return true
	}
}

// Flags occupy one octet, split so that a receiver knows whether it is safe to
// proceed when it meets a bit it does not recognise.
//
// The high nibble is critical: an unrecognised critical bit means the frame
// cannot be interpreted correctly and MUST be rejected. The low nibble is
// advisory: unrecognised bits there MUST be ignored. Reserved bits MUST be sent
// as zero. Without that last sentence written down, none of these bits could
// ever be used, because a sender could never know how an older station would
// react — which is exactly how the flags octet in the first draft of this
// protocol became unusable.
const (
	FlagAuth     uint8 = 0x80 // an authentication trailer follows the payload
	FlagExt      uint8 = 0x40 // an extension (TLV) block follows the header
	FlagReserved uint8 = 0x10 // reserved, critical; MUST be zero in v1

	FlagHasData uint8 = 0x08 // the sender has more to send and wants the channel
	FlagPoll    uint8 = 0x04 // a reply is expected promptly
	// FlagAnswerer says which end of a session sent a session frame (DATA,
	// ACK, NAK, SREJ, MODE): set by the station that answered the session's
	// CONNECT, clear from the station that sent it. Those frames carry no
	// callsigns, so without it nothing in one says whose it is, and a
	// station that hears its own frame again, off a repeater that plays
	// back what it heard or from anybody who recorded it, takes it for its
	// peer's. A station drops a session frame marked as its own end's
	// (SPEC §30.3). On every other type the bit means nothing and is sent
	// clear: those frames name their sender.
	FlagAnswerer uint8 = 0x02

	// criticalFlags is the high nibble itself, not the set of critical bits
	// this version happens to name. The distinction is the whole
	// forward-compatibility rule: a bit up here that a reader does not
	// recognise must be refused, and it stops being refused the moment the
	// test is written against a list that a later edit can shorten. 0x20 —
	// the retired fragment bit — is the worked example: removing it from a
	// named-flags mask would have turned a critical bit into one silently
	// stripped as advisory, which is exactly backwards.
	criticalFlags = 0xF0
	knownFlags    = FlagAuth | FlagExt | FlagReserved | FlagHasData | FlagPoll | FlagAnswerer
)

// Reason explains a refusal or a teardown.
//
// A single octet turns "the far end did not answer" into "the far end is busy",
// which is the difference between an operator retrying blindly for half a minute
// and knowing to come back later.
type Reason uint8

const (
	ReasonNormal              Reason = 0x00
	ReasonBusy                Reason = 0x01
	ReasonUnsupportedVersion  Reason = 0x02
	ReasonUnsupportedCritical Reason = 0x03
	ReasonNotAccepting        Reason = 0x04
	ReasonAuthRequired        Reason = 0x05
	ReasonAuthFailed          Reason = 0x06
	ReasonRetryLater          Reason = 0x07
	ReasonProtocolError       Reason = 0x08
	ReasonIdleTimeout         Reason = 0x09
)

func (r Reason) String() string {
	switch r {
	case ReasonNormal:
		return "normal"
	case ReasonBusy:
		return "busy"
	case ReasonUnsupportedVersion:
		return "unsupported protocol version"
	case ReasonUnsupportedCritical:
		return "unsupported required capability"
	case ReasonNotAccepting:
		return "not accepting connections"
	case ReasonAuthRequired:
		return "authentication required"
	case ReasonAuthFailed:
		return "authentication failed"
	case ReasonRetryLater:
		return "retry later"
	case ReasonProtocolError:
		return "protocol error"
	case ReasonIdleTimeout:
		return "idle timeout"
	default:
		return fmt.Sprintf("reason(0x%02x)", uint8(r))
	}
}

// Errors returned by Decode. They are distinguishable because the caller's
// correct response differs: a version mismatch deserves a reply naming the
// versions we speak, an unknown critical type deserves a refusal, and an
// unknown optional type deserves silence.
//
// There is no error for an unknown critical extension, deliberately. Whether
// an extension is implemented is the receiving application's knowledge, not
// this package's, so Decode preserves every extension and the caller asks
// Frame.UnknownCriticalExtensions with its own set (SPEC §10.10.2).
var (
	ErrShort           = errors.New("wire: frame shorter than the header")
	ErrLength          = errors.New("wire: length field disagrees with the frame")
	ErrVersion         = errors.New("wire: unsupported protocol version")
	ErrUnknownCritical = errors.New("wire: unknown critical frame type")
	ErrUnknownOptional = errors.New("wire: unknown optional frame type")
	ErrCriticalFlag    = errors.New("wire: unknown critical flag")
	ErrMalformed       = errors.New("wire: malformed frame")
	ErrCallsign        = errors.New("wire: invalid callsign")
)

// MaxCallsign is the largest station identifier the format can carry.
//
// It is a structural bound, not a policy. Fixed six-character callsigns are an
// AX.25 restriction that nothing here inherits: portable prefixes with slashes,
// SSIDs, tactical addresses and organisational identifiers are all ordinary
// identifiers. Which of them are acceptable is the application's business, so
// that users outside one particular network are not boxed in by its
// conventions.
const MaxCallsign = 255

// Frame is one protocol data unit.
type Frame struct {
	Version uint8
	Type    Type
	Flags   uint8
	Session uint32

	// Src and Dst are carried by addressed frames only. Case is preserved
	// exactly as given; comparison elsewhere is case-insensitive.
	Src string
	Dst string

	// Seq numbers this frame. Ack is cumulative and inclusive: it
	// acknowledges the frame numbered Ack and every frame before it in
	// serial-number order, and a SREJ's bitmap starts at Ack+1. That is what
	// lets one acknowledgement confirm a run of frames and lets an
	// acknowledgement ride along on data flowing the other way.
	Seq uint16
	Ack uint16

	// Reason is meaningful on CONNACK, DISC, DISCACK and NAK.
	Reason Reason

	// Extensions are the negotiated and optional parameters. They are present
	// on the wire only when FlagExt is set.
	Extensions []TLV

	Payload []byte
}

// TLV is one extension: a type octet whose high bit marks it critical, a length
// octet, then the value.
//
// Note that extensions and frame types use different conventions for the same
// idea, because they are separate namespaces with different pressures. A frame
// type is partitioned by range, which buys room for an experimental block that
// can never collide with a future assignment. An extension has only one octet
// and needs no such block, so the high bit alone marks it critical — the
// convention IPv6 options and TLS extensions both use.
type TLV struct {
	Type  uint8
	Value []byte
}

// Critical reports whether a receiver must refuse the frame if it does not
// understand this extension.
func (t TLV) Critical() bool { return t.Type&0x80 != 0 }

// Extension types reserved by v1. Unknown non-critical extensions must be
// ignored but preserved, because a future authentication trailer will cover
// them and stripping one silently would go undetected.
const (
	ExtVersions       uint8 = 0x01 // versions the sender speaks
	ExtAuthSuites     uint8 = 0x02 // authentication suites offered
	ExtNonce          uint8 = 0x04 // session nonce, ≥8 octets
	ExtKeyID          uint8 = 0x05
	ExtMaxRecvPayload uint8 = 0x08 // largest payload the sender can receive
	ExtARQWindow      uint8 = 0x09 // receive window depth
	ExtCompression    uint8 = 0x0A // algorithm and dictionary identifier
	ExtCapability     uint8 = 0x0B // measured receive capability
	ExtDuration       uint8 = 0x0C // expected channel occupancy, units of 100 ms
	ExtHopLimit       uint8 = 0x0D // forwarding limit; senders emit 0

	// The critical forms of the same numbers are the type with 0x80 set.
	ExtAuthSuiteSelect uint8 = 0x83
)

// Encode serialises a frame.
func (f *Frame) Encode() ([]byte, error) {
	if !f.Type.known() {
		return nil, fmt.Errorf("%w: refusing to encode 0x%02x", ErrMalformed, uint8(f.Type))
	}
	if f.Flags&^knownFlags != 0 {
		return nil, fmt.Errorf("%w: flags 0x%02x include undefined bits", ErrMalformed, f.Flags)
	}
	// FlagReserved is in knownFlags because Decode has to recognise it well
	// enough to reject it, which left the encoder willing to emit a frame no
	// conforming decoder — this one included — will accept. An encoder that
	// can build a frame only the air will carry and nothing will read is a
	// dead end with a compiler's blessing; refuse it here instead.
	if f.Flags&FlagReserved != 0 {
		return nil, fmt.Errorf("%w: FlagReserved must be zero in v1", ErrMalformed)
	}

	src, dst := f.Src, f.Dst
	if !f.Type.CarriesCallsigns() {
		src, dst = "", ""
	} else {
		if src != "" {
			if err := ValidCallsign(src); err != nil {
				return nil, err
			}
		}
		if dst != "" {
			if err := ValidCallsign(dst); err != nil {
				return nil, err
			}
		}
	}

	out := make([]byte, HeaderLen, HeaderLen+len(src)+len(dst)+len(f.Payload)+16)
	out[0] = uint8(f.Type)
	out[1] = Version
	// octets 2..3 are the length, filled in once the frame is built.
	flags := f.Flags
	if len(f.Extensions) > 0 {
		flags |= FlagExt
	} else {
		flags &^= FlagExt
	}
	out[4] = flags
	binary.BigEndian.PutUint32(out[5:9], f.Session)

	if f.Type.CarriesCallsigns() {
		out = append(out, uint8(len(src)), uint8(len(dst)))
		out = append(out, src...)
		out = append(out, dst...)
	} else {
		out = binary.BigEndian.AppendUint16(out, f.Seq)
		out = binary.BigEndian.AppendUint16(out, f.Ack)
	}

	if carriesReason(f.Type) {
		out = append(out, uint8(f.Reason))
	}

	if flags&FlagExt != 0 {
		var ext []byte
		for _, t := range f.Extensions {
			if len(t.Value) > 255 {
				return nil, fmt.Errorf("%w: extension 0x%02x is %d octets", ErrMalformed, t.Type, len(t.Value))
			}
			ext = append(ext, t.Type, uint8(len(t.Value)))
			ext = append(ext, t.Value...)
		}
		if len(ext) > 0xFFFF {
			return nil, fmt.Errorf("%w: extension block too large", ErrMalformed)
		}
		out = binary.BigEndian.AppendUint16(out, uint16(len(ext)))
		out = append(out, ext...)
	}

	out = append(out, f.Payload...)

	if len(out) > MaxPDU {
		return nil, fmt.Errorf("%w: %d octets exceeds the %d maximum", ErrMalformed, len(out), MaxPDU)
	}
	binary.BigEndian.PutUint16(out[2:4], uint16(len(out)))
	return out, nil
}

func carriesReason(t Type) bool {
	switch t {
	case TypeConnAck, TypeDisc, TypeDiscAck, TypeNak:
		return true
	default:
		return false
	}
}

// PeekLength reads the length from a frame of any version.
//
// This is the whole point of freezing the field's position: a station can skip
// a frame it cannot otherwise interpret, which is what keeps a channel carrying
// mixed versions usable instead of opaque.
func PeekLength(b []byte) (int, bool) {
	if len(b) < 4 {
		return 0, false
	}
	return int(binary.BigEndian.Uint16(b[2:4])), true
}

// PeekVersion reads the version from a frame of any version.
func PeekVersion(b []byte) (uint8, bool) {
	if len(b) < 2 {
		return 0, false
	}
	return b[1], true
}

// Decode parses a frame.
//
// It is deliberately strict. The caller cannot distinguish a corrupted frame
// from a hostile one, so anything that does not parse exactly is refused rather
// than guessed at.
func Decode(b []byte) (*Frame, error) {
	if len(b) < HeaderLen {
		return nil, fmt.Errorf("%w: %d octets", ErrShort, len(b))
	}
	if len(b) > MaxPDU {
		// MaxPDU binds the receiver, not only the encoder: the constant
		// exists to make an oversized claim a rejection rather than an
		// allocation, and only this path can keep that promise for received
		// frames. Checked before any field is copied out. Today every
		// waveform in the tree caps a burst at 4095 octets, so nothing this
		// large arrives from the air and the check is belt-and-braces — but
		// the wire layer must not depend on every future waveform staying
		// under its limit.
		return nil, fmt.Errorf("%w: %d octets exceeds the %d maximum", ErrMalformed, len(b), MaxPDU)
	}
	length := int(binary.BigEndian.Uint16(b[2:4]))
	if length != len(b) {
		return nil, fmt.Errorf("%w: header says %d, got %d", ErrLength, length, len(b))
	}
	if v := b[1]; v != Version {
		return nil, fmt.Errorf("%w: %d", ErrVersion, v)
	}

	f := &Frame{
		Version: b[1],
		Type:    Type(b[0]),
		Flags:   b[4],
		Session: binary.BigEndian.Uint32(b[5:9]),
	}
	if !f.Type.known() {
		if f.Type.Handling() == HandlingIgnore {
			return nil, fmt.Errorf("%w: 0x%02x", ErrUnknownOptional, uint8(f.Type))
		}
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnknownCritical, uint8(f.Type))
	}
	if unknown := f.Flags &^ knownFlags; unknown&criticalFlags != 0 || f.Flags&FlagReserved != 0 {
		return nil, fmt.Errorf("%w: 0x%02x", ErrCriticalFlag, f.Flags)
	}
	// Drop the advisory bits this version does not know, rather than carrying
	// them. "Ignored" has to mean gone: kept, they would let a caller act on a
	// flag whose meaning it cannot know, and — found by fuzzing — they make a
	// decoded frame impossible to re-encode, because Encode rightly refuses to
	// emit bits it does not understand. That breaks every decode-then-send
	// path, which is exactly the forward compatibility this nibble exists to
	// provide: a station meeting a newer peer could relay nothing.
	f.Flags &= knownFlags

	rest := b[HeaderLen:]
	take := func(n int) ([]byte, bool) {
		if len(rest) < n {
			return nil, false
		}
		out := rest[:n]
		rest = rest[n:]
		return out, true
	}

	if f.Type.CarriesCallsigns() {
		lens, ok := take(2)
		if !ok {
			return nil, fmt.Errorf("%w: truncated before the callsign lengths", ErrMalformed)
		}
		srcLen, dstLen := int(lens[0]), int(lens[1])
		raw, ok := take(srcLen + dstLen)
		if !ok {
			return nil, fmt.Errorf("%w: truncated inside the callsigns", ErrMalformed)
		}
		f.Src, f.Dst = string(raw[:srcLen]), string(raw[srcLen:])
		// Callsigns arrive from the air and are echoed into host protocols that
		// are line- and space-delimited, so an identifier carrying whitespace
		// or control characters would let a remote station inject text into a
		// client's command stream. Reject here rather than trusting every
		// consumer downstream to escape it.
		for _, c := range []string{f.Src, f.Dst} {
			if c == "" {
				continue
			}
			if err := ValidCallsign(c); err != nil {
				return nil, err
			}
		}
	} else {
		nums, ok := take(4)
		if !ok {
			return nil, fmt.Errorf("%w: truncated before the sequence numbers", ErrMalformed)
		}
		f.Seq = binary.BigEndian.Uint16(nums[0:2])
		f.Ack = binary.BigEndian.Uint16(nums[2:4])
	}

	if carriesReason(f.Type) {
		r, ok := take(1)
		if !ok {
			return nil, fmt.Errorf("%w: truncated before the reason code", ErrMalformed)
		}
		f.Reason = Reason(r[0])
	}

	if f.Flags&FlagExt != 0 {
		sizeRaw, ok := take(2)
		if !ok {
			return nil, fmt.Errorf("%w: truncated before the extension block", ErrMalformed)
		}
		size := int(binary.BigEndian.Uint16(sizeRaw))
		block, ok := take(size)
		if !ok {
			return nil, fmt.Errorf("%w: extension block truncated", ErrMalformed)
		}
		for len(block) > 0 {
			if len(block) < 2 {
				return nil, fmt.Errorf("%w: truncated extension header", ErrMalformed)
			}
			t, n := block[0], int(block[1])
			if len(block) < 2+n {
				return nil, fmt.Errorf("%w: extension 0x%02x truncated", ErrMalformed, t)
			}
			val := make([]byte, n)
			copy(val, block[2:2+n])
			f.Extensions = append(f.Extensions, TLV{Type: t, Value: val})
			block = block[2+n:]
		}
	}

	if len(rest) > 0 {
		f.Payload = make([]byte, len(rest))
		copy(f.Payload, rest)
	}
	return f, nil
}

// UnknownCriticalExtensions lists extensions this build must refuse.
//
// The rule is what makes negotiation safe: a sender marks a parameter critical
// when proceeding without it would be wrong, so a receiver that does not
// implement it must say so rather than carry on and produce a subtly broken
// session.
func (f *Frame) UnknownCriticalExtensions(implemented map[uint8]bool) []uint8 {
	var out []uint8
	for _, t := range f.Extensions {
		if t.Critical() && !implemented[t.Type] {
			out = append(out, t.Type)
		}
	}
	return out
}

// Extension returns the first extension of the given type.
func (f *Frame) Extension(typ uint8) ([]byte, bool) {
	for _, t := range f.Extensions {
		if t.Type == typ {
			return t.Value, true
		}
	}
	return nil, false
}

// ValidCallsign checks a station identifier against the constraints that are
// genuinely structural (SPEC §10.12): the length bound is the wire field
// itself, and the identifier is well-formed UTF-8 with no whitespace, control
// or format character in it. It imposes no policy on which characters a
// callsign uses beyond those.
//
// Callsigns arrive from the air and go on into line- and space-delimited host
// protocols, logs and operators' terminals, and each excluded class does harm
// there. Whitespace splits a field — not only ASCII space: a client that
// tokenises on Unicode whitespace, as Go's strings.Fields does, splits
// "N0CALL\u00a0EVIL" in two, which the octet rule this replaces let through.
// Control characters include the C1 set, whose CSI (U+009B) and OSC (U+009D)
// begin escape sequences on a terminal that honours them. Format characters
// are invisible: a bidirectional override makes one callsign display as
// another. And the classes are defined over characters, so an octet string
// that is not UTF-8 is one nothing downstream can check.
func ValidCallsign(s string) error {
	if s == "" {
		return fmt.Errorf("%w: empty", ErrCallsign)
	}
	if len(s) > MaxCallsign {
		return fmt.Errorf("%w: %d octets exceeds %d", ErrCallsign, len(s), MaxCallsign)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %q is not valid UTF-8", ErrCallsign, s)
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("%w: %q contains whitespace, control or format characters", ErrCallsign, s)
		}
	}
	return nil
}

// SameCall compares two identifiers case-insensitively, ignoring surrounding
// whitespace but otherwise exactly: no prefix matching and no stripping of
// SSIDs or portable indicators, because those carry meaning only the
// application understands.
//
// Case is folded in ASCII alone, a-z with A-Z, and every other octet must
// match exactly (SPEC §10.12). Unicode case folding is not one rule: it varies
// between libraries and Unicode versions, and under Go's the Kelvin sign
// U+212A matches K, so two conforming stations could disagree about whether a
// frame was addressed to one of them.
func SameCall(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if upperASCII(a[i]) != upperASCII(b[i]) {
			return false
		}
	}
	return true
}

// upperASCII folds one octet as SameCall does. Folding octets rather than
// characters is exact on UTF-8: every octet of a multi-octet character is
// 0x80 or above, which no ASCII letter is.
func upperASCII(c byte) byte {
	if 'a' <= c && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

// IsBroadcast reports whether a destination addresses more than one station.
func IsBroadcast(dst string) bool {
	return SameCall(dst, "CQ") || SameCall(dst, "ALL")
}

// CRC16 computes CRC-16/CCITT-FALSE. The physical layer uses it to verify a
// frame before this package ever sees it; it lives here so that an independent
// implementation has one definition to check against.
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
