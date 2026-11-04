package ofdm

import (
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy"
)

// The specification's known-answer vectors (docs/SPEC.md 20.10) and its
// mode-ladder and profile tables (40.3), held against the code that makes
// the bits.
//
// Why this exists: every other test in the package puts our own transmitter
// in front of our own receiver, so a change that altered the bits on the air
// consistently at both ends would pass all of them and no check would notice.
// An independent implementation, written from the specification, would simply
// stop hearing us. These vectors are the only thing that ties the bits to the
// document, and until they were asserted here they had been checked once, by
// hand, against a re-implementation (SPEC 40.3 and Appendix B, Q19).
//
// Each vector is held two ways. The value is written out below and compared
// with what the code produces, which is the point; and the same text is
// looked for in docs/SPEC.md, so the specification and the test cannot drift
// apart either. The unexported primitives are reachable because this is
// package ofdm; nothing here needed a new export.

// squash collapses every run of white space to one space, so a vector the
// specification wraps across lines still matches the one written on a line.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// specSection returns the specification from the given heading to the next
// top-level heading. It skips the calling test when the document is not
// beside the code, as in a module copied without docs/.
func specSection(t *testing.T, heading string) string {
	t.Helper()
	raw, err := os.ReadFile("../../docs/SPEC.md")
	if err != nil {
		t.Skipf("docs/SPEC.md is not beside the code: %v", err)
	}
	s := string(raw)
	i := strings.Index(s, heading)
	if i < 0 {
		t.Fatalf("docs/SPEC.md has no %q", heading)
	}
	s = s[i:]
	if j := strings.Index(s, "\n# "); j >= 0 {
		s = s[:j]
	}
	return s
}

func bitString(b []uint8) string {
	var sb strings.Builder
	for _, v := range b {
		sb.WriteByte('0' + v)
	}
	return sb.String()
}

// grouped splits a bit string into runs of n, the way the specification
// prints coded bits.
func grouped(bits string, n int) string {
	var parts []string
	for len(bits) > n {
		parts = append(parts, bits[:n])
		bits = bits[n:]
	}
	if bits != "" {
		parts = append(parts, bits)
	}
	return strings.Join(parts, " ")
}

func signString(v []float64) string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = "-1"
		if x > 0 {
			out[i] = "+1"
		}
	}
	return strings.Join(out, " ")
}

func TestSpecKnownAnswerVectors(t *testing.T) {
	spec := squash(specSection(t, "## 20.10 Known-answer vectors"))

	// check compares what the code produced with the vector as written in the
	// specification, and then looks for that vector in the document.
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got  %s\n want %s\n(the bits on the air no longer match docs/SPEC.md 20.10)", name, got, want)
		}
		if !strings.Contains(spec, want) {
			t.Errorf("%s: %q is not in docs/SPEC.md 20.10, so this test and the specification disagree", name, want)
		}
	}

	t.Run("CRC-16", func(t *testing.T) {
		for _, c := range []struct {
			in   []byte
			want uint16
		}{
			{nil, 0xFFFF},
			{[]byte("123456789"), 0x29B1},
			{[]byte("A"), 0xB915},
			{[]byte("sterna"), 0x16B1},
			{make([]byte, 32), 0xF14C},
		} {
			if got := phy.CRC16(c.in); got != c.want {
				t.Errorf("CRC16(%q) = 0x%04X, want 0x%04X", c.in, got, c.want)
			}
			if !strings.Contains(spec, fmt.Sprintf("= 0x%04X", c.want)) {
				t.Errorf("0x%04X is not in docs/SPEC.md 20.10", c.want)
			}
		}
	})

	t.Run("MLS generator", func(t *testing.T) {
		for _, c := range []struct {
			seed uint32
			want string
		}{
			{0x1234, "+1 +1 -1 +1 -1 -1 +1 +1 +1 -1 +1 +1 -1 +1 +1 +1 -1 +1 +1 -1"},
			{0x4321, "-1 +1 +1 +1 +1 -1 +1 +1 -1 -1 +1 +1 +1 +1 -1 +1 -1 +1 +1 +1"},
			{0x2ACE, "+1 -1 -1 -1 +1 +1 -1 -1 +1 -1 +1 -1 +1 -1 +1 +1 +1 -1 +1 +1"},
		} {
			g := newMLS(c.seed)
			v := make([]float64, 20)
			for i := range v {
				v[i] = g.next()
			}
			check(fmt.Sprintf("MLS seed 0x%04X", c.seed), signString(v), c.want)
		}
	})

	t.Run("scrambler", func(t *testing.T) {
		for _, c := range []struct {
			seed uint16
			want string
		}{
			{0x7A5F, "11111010 01011110 00011101 11000100"},
			{0x1B3D, "10111100 11011001 10001010 11010101"},
		} {
			b := make([]uint8, 32)
			scramble(b, c.seed)
			check(fmt.Sprintf("scrambler seed 0x%04X", c.seed), grouped(bitString(b), 8), c.want)
		}
	})

	t.Run("sync symbol", func(t *testing.T) {
		// "First 13 occupied bins and signs (sign x sqrt2 is the transmitted
		// value)": energy sits on the even carriers only.
		fd := DataPort.syncSeq()
		lo, _, _ := DataPort.Carriers()
		var cells []string
		for k := lo; len(cells) < 13; k++ {
			v := fd[k]
			if v == 0 {
				continue
			}
			if imag(v) != 0 || math.Abs(math.Abs(real(v))-math.Sqrt2) > 1e-12 {
				t.Fatalf("bin %d holds %v, want +-sqrt2 on the real axis", k, v)
			}
			sign := "+1"
			if real(v) < 0 {
				sign = "-1"
			}
			cells = append(cells, fmt.Sprintf("%d:%s", k, sign))
		}
		got := strings.Join(cells, " ")
		const want = "8:+1 10:-1 12:-1 14:+1 16:+1 18:+1 20:-1 22:+1 24:-1 26:+1 28:-1 30:-1 32:+1"
		if got != want {
			t.Errorf("sync symbol:\n got  %s\n want %s", got, want)
		}
		// The specification breaks the row in two, with a second "bin".
		if !strings.Contains(strings.ReplaceAll(spec, "bin ", ""), want) {
			t.Errorf("%q is not in docs/SPEC.md 20.10", want)
		}
	})

	t.Run("pilot values", func(t *testing.T) {
		idx := []int{0, 7, 14, 21, 28, 35, 42, 49}
		for s, want := range []string{
			"-1 -1 -1 +1 +1 -1 -1 +1",
			"+1 -1 -1 -1 -1 +1 +1 -1",
			"+1 -1 -1 -1 -1 -1 -1 +1",
			"+1 +1 +1 +1 -1 -1 -1 +1",
		} {
			v := make([]float64, len(idx))
			for n, i := range idx {
				v[n] = pilotVal(i, s)
			}
			check(fmt.Sprintf("pilot values, symbol %d", s), signString(v), want)
		}
	})

	t.Run("header codeword", func(t *testing.T) {
		mi, _, ok := modeByName("QAM16-1/2")
		if !ok || mi != 3 {
			t.Fatalf("QAM16-1/2 has mode index %d (found %v), the vector says 3", mi, ok)
		}
		if word := uint32(mi)<<12 | 100; word != 0x3064 {
			t.Errorf("header word = 0x%04X, want 0x3064", word)
		}
		if c := phy.CRC16([]byte{0x30, 0x64}); c != 0x34B8 {
			t.Errorf("CRC16(0x30,0x64) = 0x%04X, want 0x34B8", c)
		}
		cw := headerCodeword(mi, 100)
		if len(cw) != 76 {
			t.Fatalf("header codeword is %d bits, want 76", len(cw))
		}
		check("header codeword", grouped(bitString(cw), 10),
			"0000111001 1100010100 1001111100 0100110101 0100010101 0101100100 1110100111 000000")
	})

	t.Run("block codeword", func(t *testing.T) {
		zeros := make([]byte, blockBytes)

		half := bitString(encodeBlock(zeros, false))
		if len(half) != 556 || strings.Contains(half[:504], "1") {
			t.Errorf("32 zero bytes at rate 1/2: %d bits, want 556 with 0..503 all zero", len(half))
		} else {
			check("block of zeros, rate 1/2, bits 504..555", grouped(half[504:], 10),
				"0000000011 1010010110 0101000010 1110101100 0001011100 00")
		}

		three := bitString(encodeBlock(zeros, true))
		if len(three) != 372 || strings.Contains(three[:332], "1") {
			t.Errorf("32 zero bytes at rate 3/4: %d bits, want 372 with 0..331 all zero", len(three))
		} else {
			check("block of zeros, rate 3/4, bits 332..371", grouped(three[332:], 10),
				"0000000000 1110101010 0001110111 0001110000")
		}

		inc := make([]byte, blockBytes)
		for i := range inc {
			inc[i] = byte(i)
		}
		if c := phy.CRC16(inc); c != 0x23B3 {
			t.Errorf("CRC16(0x00..0x1F) = 0x%04X, want 0x23B3", c)
		}
		check("block 0x00..0x1F, rate 1/2, bits 0..63", grouped(bitString(encodeBlock(inc, false))[:64], 10),
			"0000000000 0000000000 0000000000 1101001111 1011110100 1111101100 1110")
	})
}

// The integer-derived tables of 40.3: sample and carrier counts, which are
// platform-independent, unlike the sample values. A change to the numerology,
// the preamble length or the default frame sizing moves a number here.
func TestSpecLadderAndProfileTables(t *testing.T) {
	section := specSection(t, "## 40.3 FEC vectors")

	// row finds the table row that begins with the given first cell.
	row := func(first string) string {
		t.Helper()
		for _, line := range strings.Split(section, "\n") {
			if strings.HasPrefix(line, "| "+first+" |") {
				return line
			}
		}
		t.Fatalf("docs/SPEC.md 40.3 has no table row for %s", first)
		return ""
	}

	// Mode ladder, dataport profile, a 32-octet payload (one FEC block).
	for _, c := range []struct {
		mode    string
		payload int
		samples int
	}{
		{"BPSK-1/2", 96, 19176},
		{"QPSK-1/2", 192, 11868},
		{"QPSK-3/4", 320, 9780},
		{"QAM16-1/2", 416, 8736},
		{"QAM16-3/4", 640, 7692},
		{"QAM64-1/2", 640, 7692},
		{"QAM64-3/4", 992, 6648},
		{"QAM256-3/4", 1280, 6648},
	} {
		w, err := NewWaveform(c.mode)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := w.Modulate(make([]byte, blockBytes))
		if err != nil {
			t.Fatal(err)
		}
		if got := w.MaxPayload(); got != c.payload {
			t.Errorf("%s: max payload %d octets, SPEC 40.3.1 says %d", c.mode, got, c.payload)
		}
		if len(pcm) != c.samples {
			t.Errorf("%s: a 32-octet payload is %d samples, SPEC 40.3.1 says %d", c.mode, len(pcm), c.samples)
		}
		want := fmt.Sprintf("| %d | %d | %d |", c.payload/blockBytes, c.payload, c.samples)
		if !strings.Contains(row(c.mode), want) {
			t.Errorf("%s: docs/SPEC.md 40.3.1 does not carry %q", c.mode, want)
		}
	}

	// Carrier profiles.
	for _, p := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		lo, hi, n := p.Carriers()
		want := fmt.Sprintf("| %d..%d | %d | %.1f Hz | %.1f Hz | %s |",
			lo, hi, n, p.OccupiedHz(), p.TopHz(), p.Bandwidth())
		if !strings.Contains(row(p.Name()), want) {
			t.Errorf("%s: docs/SPEC.md 40.3.2 does not carry %q", p.Name(), want)
		}
	}
}
