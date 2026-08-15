package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The maintainer's departure from the design, pinned where an operator meets
// it: -answer-probes defaults OFF.
//
// A probe responder transmits unattended, indefinitely, to anyone who learns
// the callsign. Every other layer of the rate limit is worth less than the
// operator having chosen this one, and explicit opt-in costs one flag. The
// flag package prints "(default true)" for a bool that defaults on, so a
// silent flip of this default fails here.
func TestAnswerProbesDefaultsOff(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, _ := exec.Command(bin, "run", "-h").CombinedOutput()
	help := string(out)

	block := flagBlock(t, help, "-answer-probes")
	if strings.Contains(block, "(default true)") {
		t.Fatalf("-answer-probes defaults on:\n%s", block)
	}
	if !strings.Contains(block, "unattended") {
		t.Errorf("the flag's help does not say what turning it on means:\n%s", block)
	}
	// The other two exist and carry the design's figures.
	if b := flagBlock(t, help, "-probe-budget"); !strings.Contains(b, "(default 1m0s)") {
		t.Errorf("-probe-budget does not default to one answer per minute:\n%s", b)
	}
	flagBlock(t, help, "-probe ")
}

// flagBlock returns the usage text for one flag: its own line and the
// indented description under it.
func flagBlock(t *testing.T, help, flag string) string {
	t.Helper()
	i := strings.Index(help, "  "+flag)
	if i < 0 {
		t.Fatalf("`sterna run -h` never mentions %s", flag)
	}
	rest := help[i+2:]
	// The next flag starts at the next line beginning with two spaces and a
	// dash; everything before it belongs to this one.
	if j := strings.Index(rest, "\n  -"); j >= 0 {
		return rest[:j]
	}
	return rest
}

// The host interface authenticates nothing, so reaching it is the same as
// holding the microphone. Binding it to a network must therefore be a
// deliberate act, not a plausible-looking flag value: an unattended node is
// exactly where "just bind it to the LAN" gets typed once and forgotten for
// six months.
func TestNonLoopbackBindNeedsSayingOutLoud(t *testing.T) {
	for _, tc := range []struct {
		addr string
		safe bool
	}{
		{"127.0.0.1", true},
		{"localhost", true},
		{"::1", true},
		{"0.0.0.0", false},
		{"", false},
		{"192.168.1.10", false},
		{"::", false},
	} {
		if got := isLoopbackBind(tc.addr); got != tc.safe {
			t.Errorf("isLoopbackBind(%q) = %v, want %v", tc.addr, got, tc.safe)
		}
	}
}
