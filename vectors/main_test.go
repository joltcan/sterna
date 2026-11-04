package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/wire"
)

// docs/SPEC.md §40 promises that `go run ./vectors` reproduces its vectors.
// This test holds both sides to it: every hex dump, every byte token in a
// table, and every CRC in the chapter must be what the generator emits now.
// The prose around them is maintained by hand and is free to differ — only the
// normative bytes are compared — so a change to wire or phy that alters what
// goes on the air fails here until the spec is regenerated, instead of the two
// drifting apart silently.
func TestGeneratorReproducesTheSpecVectors(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool on PATH to run the generator")
	}
	cmd := exec.Command("go", "run", ".")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	gen, err := cmd.Output()
	if err != nil {
		t.Fatalf("the generator failed: %v\n%s", err, stderr.String())
	}
	spec, err := os.ReadFile("../docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	ch := chapter40(string(spec))
	if ch == "" {
		t.Fatal("docs/SPEC.md has no chapter 40")
	}

	if g, s := fences(string(gen)), fences(ch); g != s {
		t.Errorf("the hex dumps in docs/SPEC.md §40 are not what the generator emits;\nregenerate with `go run ./vectors` and splice the vectors in.\n--- generator ---\n%s\n--- spec ---\n%s", g, s)
	}
	if g, s := tableHex(string(gen)), tableHex(ch); g != s {
		t.Errorf("the byte values in docs/SPEC.md §40 tables are not what the generator emits\n--- generator ---\n%s\n--- spec ---\n%s", g, s)
	}
	if g, s := crcs(string(gen)), crcs(ch); g != s {
		t.Errorf("the CRCs in docs/SPEC.md §40 are not what the generator emits\n--- generator ---\n%s\n--- spec ---\n%s", g, s)
	}
}

// chapter40 returns the text of chapter 40, from its heading to the next
// top-level heading.
func chapter40(spec string) string {
	i := strings.Index(spec, "\n# 40")
	if i < 0 {
		return ""
	}
	rest := spec[i+1:]
	if j := strings.Index(rest, "\n# 50"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// fences concatenates the contents of every ``` block, one per line.
func fences(s string) string {
	var out strings.Builder
	in := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "```") {
			in = !in
			continue
		}
		if in {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

var hexToken = regexp.MustCompile("`(?:0x)?[0-9A-Fa-f]{2}(?: [0-9A-Fa-f]{2})*`")

// tableHex lists, in order, every backticked hex token that appears in a
// table row. Table rows carry the normative bytes; their descriptive cells may
// carry hand-written prose, which is why only the hex tokens are compared.
func tableHex(s string) string {
	var out strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		for _, tok := range hexToken.FindAllString(line, -1) {
			out.WriteString(tok)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

var crcValue = regexp.MustCompile("`0x[0-9A-Fa-f]{4}`")

// crcs lists the CRC values printed after each vector.
func crcs(s string) string {
	var out strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if !strings.Contains(line, "CRC-16") {
			continue
		}
		for _, tok := range crcValue.FindAllString(line, -1) {
			out.WriteString(tok)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// docs/SPEC.md §10.15 prints three worked examples, byte by byte, and says
// they "double as test vectors". Nothing held them to that: the generator
// above covers §40 only, so a change to the encoder that altered these octets
// would leave a document that tells an independent implementer something the
// code no longer does. This builds each frame from the inputs the text states,
// encodes it through the public API, and requires the octets in the document
// (and the length and CRC-16 it quotes) to be what comes out.
func TestSpecWorkedExamplesAreWhatTheEncoderEmits(t *testing.T) {
	raw, err := os.ReadFile("../docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(raw)
	i := strings.Index(spec, "\n## 10.15 Worked examples")
	if i < 0 {
		t.Fatal("docs/SPEC.md has no §10.15")
	}
	sec := spec[i+1:]
	if j := strings.Index(sec, "\n## 10.16"); j >= 0 {
		sec = sec[:j]
	}

	nonce := []byte{0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10, 0x11}
	examples := []struct {
		name  string
		frame wire.Frame
	}{
		{"10.15.1 CONNECT with an extension", wire.Frame{
			Type: wire.TypeConnect, Session: 0x5EBA0001, Src: "SM0ABC-7", Dst: "N0CALL",
			Extensions: []wire.TLV{{Type: wire.ExtNonce, Value: nonce}},
		}},
		{"10.15.2 DATA with piggybacked acknowledgement", wire.Frame{
			Type: wire.TypeData, Flags: wire.FlagHasData, Session: 0x5EBA0001,
			Seq: 7, Ack: 3, Payload: []byte("HELLO"),
		}},
		{"10.15.3 DISCACK with a reason", wire.Frame{
			Type: wire.TypeDiscAck, Src: "SM0ABC-7", Dst: "N0CALL",
			Reason: wire.ReasonIdleTimeout,
		}},
	}

	blocks := fenceBlocks(sec)
	quoted := regexp.MustCompile(`(\d+) octets; CRC-16 = (0x[0-9A-Fa-f]{4})`).FindAllStringSubmatch(sec, -1)
	if len(blocks) != len(examples) || len(quoted) != len(examples) {
		t.Fatalf("§10.15 has %d dumps and %d quoted CRCs; this test knows %d examples",
			len(blocks), len(quoted), len(examples))
	}

	for n, ex := range examples {
		want, err := ex.frame.Encode()
		if err != nil {
			t.Fatalf("%s: %v", ex.name, err)
		}
		got, err := specOctets(blocks[n])
		if err != nil {
			t.Fatalf("%s: reading the dump in docs/SPEC.md: %v", ex.name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the octets in docs/SPEC.md are not what the encoder emits\n spec    %x\n encoder %x",
				ex.name, got, want)
		}
		if q := quoted[n]; q[1] != strconv.Itoa(len(want)) {
			t.Errorf("%s: docs/SPEC.md says %s octets, the encoder emits %d", ex.name, q[1], len(want))
		} else if c := fmt.Sprintf("0x%04X", phy.CRC16(want)); !strings.EqualFold(q[2], c) {
			t.Errorf("%s: docs/SPEC.md quotes CRC-16 %s, the octets give %s", ex.name, q[2], c)
		}
		// Every example must also survive the decoder and come back identical.
		dec, err := wire.Decode(want)
		if err != nil {
			t.Errorf("%s: the decoder refuses it: %v", ex.name, err)
			continue
		}
		if re, err := dec.Encode(); err != nil || !bytes.Equal(re, want) {
			t.Errorf("%s: decode then encode gave %x (%v), want %x", ex.name, re, err, want)
		}
	}

	// §10.14.1 steps one octet through the CRC by hand and ends on a value.
	if c := phy.CRC16([]byte{0x01}); c != 0xF1D1 {
		t.Errorf("CRC16(0x01) = 0x%04X, §10.14.1 says 0xF1D1", c)
	}
	if !strings.Contains(spec, "CRC16(0x01) = **0xF1D1**") {
		t.Error("§10.14.1 no longer states CRC16(0x01) = 0xF1D1; update this test with it")
	}
}

// fenceBlocks returns the contents of each fenced block in s, in order.
func fenceBlocks(s string) []string {
	var out []string
	var cur strings.Builder
	in := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "```") {
			if in {
				out = append(out, cur.String())
				cur.Reset()
			}
			in = !in
			continue
		}
		if in {
			cur.WriteString(line)
			cur.WriteByte('\n')
		}
	}
	return out
}

var isOctet = regexp.MustCompile(`^[0-9a-f]{2}$`)

// specOctets reads a §10.15 dump: a header line, then rows of an offset (N or
// N..M), the octets in hex, and a field description. It insists the offsets
// are contiguous and agree with the number of octets on each row, so the
// document's own annotation is checked as well as its bytes.
func specOctets(block string) ([]byte, error) {
	var out []byte
	for k, line := range strings.Split(strings.TrimSpace(block), "\n") {
		if k == 0 {
			continue // "offset  octets  field"
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			return nil, fmt.Errorf("row %q has no octets", line)
		}
		var row []byte
		for _, tok := range f[1:] {
			if !isOctet.MatchString(tok) {
				break
			}
			b, _ := hex.DecodeString(tok)
			row = append(row, b...)
		}
		lo, hi := f[0], f[0]
		if a, b, ok := strings.Cut(f[0], ".."); ok {
			lo, hi = a, b
		}
		first, err1 := strconv.Atoi(lo)
		last, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("row %q has an unreadable offset", line)
		}
		if first != len(out) || last-first+1 != len(row) {
			return nil, fmt.Errorf("row %q: offset %s does not match %d octets starting at %d",
				line, f[0], len(row), len(out))
		}
		out = append(out, row...)
	}
	return out, nil
}
