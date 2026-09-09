package main

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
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
