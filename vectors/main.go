// Command vectors generates the byte-exact test vectors for the sterna
// specification (section 40). It imports only the sterna module's public
// packages plus the standard library, so every byte it prints is produced by
// the normative implementation, not by a re-implementation in this file.
//
// Deterministic by construction: fixed inputs, no time, no randomness.
// Run from the sterna module root:
//
//	go run ./vectors   # then splice the output into docs/SPEC.md, section 40
//
// Every vector is self-checked before printing: each frame is decoded again
// and re-encoded, and the bytes must match exactly; the decomposition table is
// cross-checked field by field against wire.Decode's result. Any disagreement
// aborts with a non-zero exit instead of printing a wrong document.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strings"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "vectors: "+format+"\n", args...)
	os.Exit(1)
}

// ---- formatting helpers ----

func hexDump(b []byte) string {
	var sb strings.Builder
	for off := 0; off < len(b); off += 16 {
		end := off + 16
		if end > len(b) {
			end = len(b)
		}
		sb.WriteString(fmt.Sprintf("%04x ", off))
		for i := off; i < end; i++ {
			if i == off+8 {
				sb.WriteString(" ")
			}
			sb.WriteString(fmt.Sprintf(" %02x", b[i]))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func hexBytes(b []byte) string {
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = fmt.Sprintf("%02x", v)
	}
	return strings.ToUpper(strings.Join(parts, " "))
}

func flagNames(f uint8) string {
	if f == 0 {
		return "none set"
	}
	var names []string
	for _, e := range []struct {
		bit  uint8
		name string
	}{
		{0x80, "AUTH"}, {0x40, "EXT"}, {0x20, "MORE"}, {0x10, "RESERVED"},
		{0x08, "HAS-DATA"}, {0x04, "POLL"}, {0x02, "ANSWERER"},
	} {
		if f&e.bit != 0 {
			names = append(names, e.name)
		}
	}
	if rest := f &^ 0xFE; rest&0x01 != 0 {
		names = append(names, fmt.Sprintf("undefined(0x%02x)", rest))
	}
	return strings.Join(names, "|")
}

func extName(t uint8) string {
	switch t {
	case 0x01:
		return "VERSIONS"
	case 0x02:
		return "AUTH-SUITES"
	case 0x04:
		return "NONCE"
	case 0x05:
		return "KEY-ID"
	case 0x08:
		return "MAX-RECV-PAYLOAD"
	case 0x09:
		return "ARQ-WINDOW"
	case 0x0A:
		return "COMPRESSION"
	case 0x0B:
		return "CAPABILITY"
	case 0x0C:
		return "DURATION"
	case 0x0D:
		return "HOP-LIMIT"
	case 0x83:
		return "AUTH-SUITE-SELECT"
	default:
		return fmt.Sprintf("ext(0x%02x)", t)
	}
}

func printable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7E {
			return false
		}
	}
	return len(b) > 0
}

// ---- decomposition ----

// row is one line of a field-by-field table.
type row struct {
	off   int
	bytes []byte
	field string
	value string
}

// decompose walks the encoded frame according to the v1 layout and
// cross-checks every extracted value against the decoded Frame. The layout
// knowledge here is the same knowledge the spec prose states; the cross-check
// against wire.Decode is what keeps this table honest.
func decompose(raw []byte, f *wire.Frame) []row {
	var rows []row
	add := func(off, n int, field, value string) {
		rows = append(rows, row{off, raw[off : off+n], field, value})
	}

	t := wire.Type(raw[0])
	add(0, 1, "Type", fmt.Sprintf("0x%02x %s (frozen position)", raw[0], t))
	add(1, 1, "Version", fmt.Sprintf("%d (frozen position)", raw[1]))
	length := int(binary.BigEndian.Uint16(raw[2:4]))
	add(2, 2, "Length", fmt.Sprintf("%d octets, whole PDU incl. header (frozen position, big endian)", length))
	add(4, 1, "Flags", fmt.Sprintf("0x%02x (%s)", raw[4], flagNames(raw[4])))
	sess := binary.BigEndian.Uint32(raw[5:9])
	add(5, 4, "Session", fmt.Sprintf("0x%08x", sess))

	if t != f.Type || raw[1] != f.Version || length != len(raw) || raw[4] != f.Flags || sess != f.Session {
		die("decomposition disagrees with wire.Decode on the fixed header")
	}

	var off int // where the fields every type may have begin
	if t.CarriesCallsigns() {
		srcLen, dstLen := int(raw[9]), int(raw[10])
		add(9, 1, "Src length", fmt.Sprintf("%d", srcLen))
		add(10, 1, "Dst length", fmt.Sprintf("%d", dstLen))
		off = 11
		if srcLen > 0 {
			add(off, srcLen, "Src", fmt.Sprintf("%q", string(raw[off:off+srcLen])))
		}
		if string(raw[off:off+srcLen]) != f.Src {
			die("decomposed Src disagrees with wire.Decode")
		}
		off += srcLen
		if dstLen > 0 {
			add(off, dstLen, "Dst", fmt.Sprintf("%q", string(raw[off:off+dstLen])))
		}
		if string(raw[off:off+dstLen]) != f.Dst {
			die("decomposed Dst disagrees with wire.Decode")
		}
		off += dstLen
	} else {
		seq := binary.BigEndian.Uint16(raw[9:11])
		ack := binary.BigEndian.Uint16(raw[11:13])
		add(9, 2, "Seq", fmt.Sprintf("%d", seq))
		add(11, 2, "Ack", fmt.Sprintf("%d (cumulative: everything up to and including %d is acknowledged)", ack, ack))
		if seq != f.Seq || ack != f.Ack {
			die("decomposed Seq/Ack disagree with wire.Decode")
		}
		off = 13
	}

	switch t {
	case wire.TypeConnAck, wire.TypeDisc, wire.TypeDiscAck, wire.TypeNak:
		r := wire.Reason(raw[off])
		add(off, 1, "Reason", fmt.Sprintf("0x%02x (%s)", raw[off], r))
		if r != f.Reason {
			die("decomposed Reason disagrees with wire.Decode")
		}
		off++
	}

	if raw[4]&0x40 != 0 { // FlagExt
		size := int(binary.BigEndian.Uint16(raw[off : off+2]))
		add(off, 2, "Ext block length", fmt.Sprintf("%d octets", size))
		off += 2
		end := off + size
		i := 0
		for off < end {
			et, en := raw[off], int(raw[off+1])
			crit := "non-critical"
			if et&0x80 != 0 {
				crit = "critical"
			}
			add(off, 1, fmt.Sprintf("Ext[%d] type", i), fmt.Sprintf("0x%02x %s (%s)", et, extName(et), crit))
			add(off+1, 1, fmt.Sprintf("Ext[%d] length", i), fmt.Sprintf("%d", en))
			if en > 0 {
				val := raw[off+2 : off+2+en]
				desc := hexBytes(val)
				if printable(val) {
					desc += fmt.Sprintf(" (%q)", string(val))
				}
				add(off+2, en, fmt.Sprintf("Ext[%d] value", i), desc)
			}
			if i >= len(f.Extensions) || f.Extensions[i].Type != et ||
				!bytes.Equal(f.Extensions[i].Value, raw[off+2:off+2+en]) {
				die("decomposed extension %d disagrees with wire.Decode", i)
			}
			off += 2 + en
			i++
		}
		if i != len(f.Extensions) {
			die("extension count disagrees with wire.Decode")
		}
	} else if len(f.Extensions) != 0 {
		die("wire.Decode found extensions but FlagExt is clear")
	}

	if off < len(raw) {
		val := raw[off:]
		desc := fmt.Sprintf("%d octets", len(val))
		if printable(val) {
			desc += fmt.Sprintf(" (%q)", string(val))
		}
		add(off, len(val), "Payload", desc)
		if !bytes.Equal(val, f.Payload) {
			die("decomposed Payload disagrees with wire.Decode")
		}
	} else if len(f.Payload) != 0 {
		die("wire.Decode found a payload but the frame is exhausted")
	}

	return rows
}

func printTable(rows []row) {
	fmt.Println("| Offset | Octets | Field | Value |")
	fmt.Println("|-------:|--------|-------|-------|")
	for _, r := range rows {
		fmt.Printf("| %d | `%s` | %s | %s |\n", r.off, hexBytes(r.bytes), r.field, r.value)
	}
	fmt.Println()
}

// vector encodes one frame, self-checks it and prints the whole section.
func vector(n int, title, intro string, f *wire.Frame) {
	raw, err := f.Encode()
	if err != nil {
		die("encode %s: %v", title, err)
	}
	dec, err := wire.Decode(raw)
	if err != nil {
		die("decode %s: %v", title, err)
	}
	re, err := dec.Encode()
	if err != nil {
		die("re-encode %s: %v", title, err)
	}
	if !bytes.Equal(raw, re) {
		die("%s does not survive a decode/encode round trip", title)
	}
	if n, ok := wire.PeekLength(raw); !ok || n != len(raw) {
		die("%s: PeekLength = %d, %v; want %d", title, n, ok, len(raw))
	}
	if v, ok := wire.PeekVersion(raw); !ok || v != wire.Version {
		die("%s: PeekVersion = %d, %v", title, v, ok)
	}

	fmt.Printf("### 40.1.%d %s\n\n", n, title)
	fmt.Println(intro)
	fmt.Println()
	fmt.Printf("Encoded frame, %d octets:\n\n", len(raw))
	fmt.Println("```")
	fmt.Print(hexDump(raw))
	fmt.Println("```")
	fmt.Println()
	printTable(decompose(raw, dec))
	fmt.Printf("CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0x%04X`.\n\n", crcBoth(raw))
}

// crcBoth computes the frame CRC through both public entry points and insists
// they agree, so the document cannot silently describe two different CRCs.
func crcBoth(b []byte) uint16 {
	w, p := wire.CRC16(b), phy.CRC16(b)
	if w != p {
		die("wire.CRC16 and phy.CRC16 disagree: %04x vs %04x", w, p)
	}
	return w
}

func main() {
	fmt.Print(`# 40. Test vectors

This section is generated by ` + "`vectors/main.go`" + `, which produces every
byte below by calling the public API of the reference implementation
(` + "`github.com/joltcan/sterna/wire`" + `, ` + "`.../phy`" + `, ` + "`.../phy/ofdm`" + `). The vectors are
normative: an independent implementation MUST encode the listed inputs to
byte-identical frames and MUST decode the listed frames to the listed fields.
Each vector has been machine-verified to survive a decode/re-encode round trip
byte-exactly.

All vectors are protocol version 1. All multi-octet integers are big endian.

License: this document, like the rest of the sterna specification, is
released under CC BY 4.0.

## 40.1 Frame vectors

Every frame starts with the frozen four-octet prefix — Type (octet 0),
Version (octet 1), Length (octets 2..3, uint16 big endian, counting the whole
PDU including the header). A receiver that does not recognise the Version
MUST NOT act on the frame but MUST be able to skip it using Length alone.

`)

	// -- 1: ID --
	vector(1, "ID frame",
		"Station identification, cleartext, unconditional. `Src` is `\"N0CALL\"`;\n"+
			"`Dst` is empty (an ID does not have to be directed at anyone), which is\n"+
			"encoded as a zero destination length. Session is 0 and no flags are set.",
		&wire.Frame{Type: wire.TypeID, Src: "N0CALL"})

	// -- 2: CONNECT with TLVs --
	vector(2, "CONNECT with extensions (TLVs)",
		"A connection request from `\"N0CALL-7\"` to `\"W1AW\"`, session identifier\n"+
			"`0x01020304`, carrying two extensions: VERSIONS (`0x01`) with the single\n"+
			"version octet `01`, and NONCE (`0x04`) with the eight octets\n"+
			"`01 02 03 04 05 06 07 08`. The encoder sets `FlagExt` (0x40) itself\n"+
			"whenever extensions are present; a frame whose flags have `FlagExt` set\n"+
			"carries a two-octet extension-block length immediately after the\n"+
			"addressing fields, then the TLVs. A TLV type with the high bit set is\n"+
			"critical: a receiver that does not implement it MUST refuse the frame.",
		&wire.Frame{
			Type:    wire.TypeConnect,
			Session: 0x01020304,
			Src:     "N0CALL-7",
			Dst:     "W1AW",
			Extensions: []wire.TLV{
				{Type: wire.ExtVersions, Value: []byte{0x01}},
				{Type: wire.ExtNonce, Value: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
			},
		})

	// -- 3: DATA with acknowledgement fields --
	vector(3, "DATA with acknowledgement fields",
		"A session (unaddressed) frame: DATA carries no callsigns — the session\n"+
			"identifier names the link — so octets 9..12 are `Seq` and `Ack` instead\n"+
			"of the callsign length pair. `Seq` numbers this frame; `Ack` cumulatively\n"+
			"acknowledges everything up to and including it, which lets an acknowledgement ride\n"+
			"along on data flowing the other way. Here `Seq` = 7, `Ack` = 3, and the\n"+
			"payload is the ASCII text `\"Hello via sterna\"`.",
		&wire.Frame{
			Type:    wire.TypeData,
			Session: 0x01020304,
			Seq:     7,
			Ack:     3,
			Payload: []byte("Hello via sterna"),
		})

	// -- 4: ACK with advisory flags --
	vector(4, "ACK with advisory flags set",
		"The flags octet is split by nibble: the high nibble is critical (an\n"+
			"unrecognised set bit there MUST cause rejection), the low nibble is\n"+
			"advisory (unrecognised bits MUST be ignored, and a v1 decoder drops\n"+
			"advisory bits it does not know rather than carrying them). This ACK sets\n"+
			"two of the advisory bits defined in v1: HAS-DATA (0x08, the sender has traffic\n"+
			"queued and wants the channel) and POLL (0x04, a prompt reply is\n"+
			"expected), giving flags `0x0C`. The third, ANSWERER (0x02), is clear:\n"+
			"this ACK is from the station that sent the session's CONNECT.",
		&wire.Frame{
			Type:    wire.TypeAck,
			Session: 0x01020304,
			Flags:   0x08 | 0x04, // FlagHasData | FlagPoll
			Ack:     8,
		})

	// -- 5: CONNACK with a reason code --
	vector(5, "CONNACK carrying a reason code",
		"CONNACK, DISC, DISCACK and NAK carry a one-octet reason immediately\n"+
			"after the addressing fields. This CONNACK refuses the connection with\n"+
			"reason `0x01` (busy). CONNACK is an addressed frame, so it carries\n"+
			"callsigns; note the reason octet sits after them.",
		&wire.Frame{
			Type:    wire.TypeConnAck,
			Session: 0x01020304,
			Src:     "W1AW",
			Dst:     "N0CALL-7",
			Reason:  wire.ReasonBusy,
		})

	// -- 6: BEACON carrying a datagram --
	vector(6, "BEACON carrying an unconnected datagram",
		"An unconnected datagram (§30.15) from `\"N0CALL\"`: a BEACON addressed to\n"+
			"the broadcast name `ALL`, Session 0, no flags and no extensions. The\n"+
			"payload is one kind octet, `0x02` (application-defined octets), and then\n"+
			"the content, here the two ASCII octets `\"hi\"`. The frame layer does not\n"+
			"know the split: the table below shows the payload as the three octets\n"+
			"it carries.",
		&wire.Frame{
			Type:    wire.TypeBeacon,
			Src:     "N0CALL",
			Dst:     "ALL",
			Payload: []byte{0x02, 'h', 'i'},
		})

	// -- 7: SREJ with a padded bitmap --
	vector(7, "SREJ with its bitmap padded",
		"A selective reject (§10.9.2, §30.5.5), from the station that answered the\n"+
			"session's CONNECT: a session frame from that end has ANSWERER (0x02) set,\n"+
			"and one from the calling end has it clear, as the DATA frame of §40.1.3\n"+
			"does (§30.3). The receiver has everything up to\n"+
			"and including 5, is missing 6, and holds 7 and 8 above the hole. `Ack` = 5\n"+
			"and the payload is the bitmap, which starts at sequence number 6, least\n"+
			"significant bit first: bit 0 set (6 is missing), bits 1 and 2 clear (7 and\n"+
			"8 have arrived). The bitmap ends at the highest frame held, 8, and the\n"+
			"five bits left in its octet are padding, sent as **ones**: the octet is\n"+
			"`0xF9`, not `0x01`. `Seq` is unused on a SREJ and sent as 0.",
		&wire.Frame{
			Type:    wire.TypeSREJ,
			Session: 0x01020304,
			Flags:   wire.FlagAnswerer,
			Ack:     5,
			Payload: []byte{0xF9},
		})

	// ---- CRC ----

	fmt.Print(`## 40.2 CRC-16 worked examples

The checksum everywhere in sterna is CRC-16/CCITT-FALSE: polynomial 0x1021,
initial value 0xFFFF, no input or output reflection, no final XOR. The frame
layer (` + "`wire.CRC16`" + `) and the physical layer (` + "`phy.CRC16`" + `) expose the same
function; this generator computes every value below through both and aborts
if they ever disagree.

| Input | Octets | CRC-16 |
|-------|--------|-------:|
`)
	type crcVec struct {
		name string
		data []byte
	}
	idFrame, err := (&wire.Frame{Type: wire.TypeID, Src: "N0CALL"}).Encode()
	if err != nil {
		die("encode ID frame for CRC vector: %v", err)
	}
	crcVecs := []crcVec{
		{"empty input", nil},
		{"`\"123456789\"` (the standard check string)", []byte("123456789")},
		{"`\"A\"`", []byte("A")},
		{"32 zero octets (one FEC block payload)", make([]byte, 32)},
		{"the encoded ID frame of section 40.1.1", idFrame},
	}
	for _, v := range crcVecs {
		oct := "—"
		if len(v.data) > 0 && len(v.data) <= 16 {
			oct = "`" + hexBytes(v.data) + "`"
		} else if len(v.data) > 16 {
			oct = fmt.Sprintf("(%d octets)", len(v.data))
		}
		fmt.Printf("| %s | %s | `0x%04X` |\n", v.name, oct, crcBoth(v.data))
	}
	fmt.Print(`
The check value for ` + "`\"123456789\"`" + ` MUST come out to ` + "`0x29B1`" + `; that single
value distinguishes CCITT-FALSE from every commonly confused CRC-16 variant
(XMODEM, KERMIT, X-25, AUG-CCITT). The intermediate state after each input
byte of the check string, for debugging a fresh implementation:

| Prefix consumed | CRC so far |
|-----------------|-----------:|
`)
	check := []byte("123456789")
	for i := 1; i <= len(check); i++ {
		fmt.Printf("| `%s` | `0x%04X` |\n", string(check[:i]), crcBoth(check[:i]))
	}

	// ---- FEC ----

	fmt.Print(`
## 40.3 FEC vectors

**Not producible from the public API — deliberately flagged rather than
faked.** The OFDM block FEC (rate-1/2 K=7 convolutional code with polynomials
0o171/0o133, optional puncturing to 3/4, one CRC-16 per 32-octet block, the
frame interleaver, and the transmit scrambler) is implemented entirely in
unexported functions of ` + "`sterna/phy/ofdm`" + ` (` + "`encodeBlock`" + `, ` + "`convEncode`" + `,
` + "`puncture`" + `, ` + "`scramble`" + `). The only exported path through them is
` + "`Waveform.Modulate`" + `, whose output is PCM audio after IFFT, clipping and
scaling — floating-point arithmetic whose low bits are not guaranteed
identical across architectures (Go may or may not fuse multiply-adds), so a
byte-exact PCM vector would falsely fail correct implementations. Publishing
a bit-exact vector produced by re-implementing the encoder in this generator
would violate the rule that every byte here comes from the reference
implementation, so none is published.

For byte-exact FEC conformance vectors, the implementation SHOULD export,
or provide in a small vectors/conformance subpackage:

- ` + "`EncodeBlock(payload []byte, rate34 bool) []uint8`" + ` — the coded on-air
  bits for one 32-octet block (payload + CRC-16 + 6 tail bits, convolved,
  punctured);
- ` + "`Scramble(bits []uint8, seed uint16)`" + ` — the 15-bit LFSR transmit
  scrambler — together with the fixed seeds the modulator uses;
- the frame interleaver's write/read geometry, or a function producing the
  post-interleave bit grid for a given mode, profile and payload.

What the exported surface does pin down, and which an implementation can be
checked against today, are the structural constants below. Sample and
carrier counts are exact integers; durations and frequencies are those
integers divided by the fixed 48000 S/s sample rate (or the 46.875 Hz
carrier spacing), so they too are platform-independent.

`)

	w, err := ofdm.NewWaveform("QPSK-1/2")
	if err != nil {
		die("NewWaveform: %v", err)
	}
	fmt.Print(`### 40.3.1 Mode ladder and per-frame capacity (dataport profile)

Payload capacity is per frame at the default payload sizing (frames near one
second). "PCM samples" is the exact sample count at 48000 S/s that
` + "`Modulate`" + ` produces for a 32-octet payload (one FEC block); the sample
count is integer-derived and platform-independent even though the sample
values are not.

| Mode | Bits/cell | Rate | Blocks/frame | Max payload (octets) | PCM samples (32-octet payload) | Duration |
|------|----------:|------|-------------:|---------------------:|------------------------------:|---------:|
`)
	for _, m := range ofdm.Modes {
		wm, err := ofdm.NewWaveform(m.Name)
		if err != nil {
			die("NewWaveform(%s): %v", m.Name, err)
		}
		rate := "1/2"
		if m.Rate34 {
			rate = "3/4"
		}
		pcm, err := wm.Modulate(make([]byte, 32))
		if err != nil {
			die("Modulate(%s): %v", m.Name, err)
		}
		fmt.Printf("| %s | %d | %s | %d | %d | %d | %s |\n",
			m.Name, m.Bits, rate, m.BlocksFor(wm.Profile()), wm.MaxPayload(),
			len(pcm), wm.FrameDuration(32))
	}

	fmt.Print(`
### 40.3.2 Carrier profiles

From the exported ` + "`Profile`" + ` accessors. Carrier spacing is 48000/1024 =
46.875 Hz; the occupied and top frequencies below are exact multiples of it.

| Profile | Bins (lo..hi) | Carriers | Occupied width | Top frequency | Bandwidth class |
|---------|---------------|---------:|---------------:|--------------:|-----------------|
`)
	for _, p := range ofdm.Profiles() {
		lo, hi, n := p.Carriers()
		fmt.Printf("| %s | %d..%d | %d | %.1f Hz | %.1f Hz | %s |\n",
			p.Name(), lo, hi, n, p.OccupiedHz(), p.TopHz(), p.Bandwidth())
	}
	fmt.Print(`
The sample rate is fixed: ` + "`Waveform.SampleRate()`" + ` returns `)
	fmt.Printf("%d.\n", w.SampleRate())
}
