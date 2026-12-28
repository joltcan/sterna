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

// -digipeat defaults OFF, for the reason -answer-probes does: a digipeater
// keys its operator's transmitter to carry somebody else's contact, under
// that operator's licence. Read where the default is set, as above.
func TestDigipeatDefaultsOff(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	out, _ := exec.Command(buildSterna(t), "run", "-h").CombinedOutput()
	block := flagBlock(t, string(out), "-digipeat")
	if strings.Contains(block, "(default true)") {
		t.Fatalf("-digipeat defaults on:\n%s", block)
	}
	if !strings.Contains(block, "keys YOUR") {
		t.Errorf("the flag's help does not say whose transmitter a digipeater keys:\n%s", block)
	}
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

// The refusal's advice has to work as printed: a client needs the data port
// as well as the command port, so a tunnel that forwards one of them is no
// tunnel. The refusal comes before anything is opened.
func TestBindRefusalTunnelsBothPorts(t *testing.T) {
	err := cmdRun([]string{"-mycall", "N0CALL", "-bind", "0.0.0.0", "-port", "9000"})
	if err == nil {
		t.Fatal("a non-loopback -bind without -expose-tnc was accepted")
	}
	for _, fwd := range []string{"-L 9000:127.0.0.1:9000", "-L 9001:127.0.0.1:9001"} {
		if !strings.Contains(err.Error(), fwd) {
			t.Errorf("the refusal's ssh tunnel lacks %q: %v", fwd, err)
		}
	}
	// A tunnel for a port the station will not serve is not offered, and
	// with -kiss the third port is: a KISS program at the far end of a
	// tunnel that forwards two ports finds nothing to connect to.
	const third = "-L 9002:127.0.0.1:9002"
	if strings.Contains(err.Error(), third) {
		t.Errorf("the refusal tunnels a KISS port that was not asked for: %v", err)
	}
	err = cmdRun([]string{"-mycall", "N0CALL", "-bind", "0.0.0.0", "-port", "9000", "-kiss"})
	if err == nil {
		t.Fatal("a non-loopback -bind with -kiss and without -expose-tnc was accepted")
	}
	if !strings.Contains(err.Error(), third) {
		t.Errorf("with -kiss the refusal's ssh tunnel lacks %q: %v", third, err)
	}
}
