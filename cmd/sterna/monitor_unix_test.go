//go:build !windows

package main

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A monitor-only station says what it will actually do. It started with
// listen=true, so the client saw PENDING and CANCELPENDING for every call the
// interlock then refused, and it warned that it would transmit probe answers
// it can never send. -audio null and -monitor: nothing here can key a radio.
func TestMonitorStationClaimsNothingItCannotDo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "sterna")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	port := freePortPair(t)
	cmd := exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor",
		"-answer-probes", "-port", strconv.Itoa(port))
	p := startStopping(t, cmd, "modem running")
	p.signal(t, syscall.SIGINT)
	if err := p.wait(t); err != nil {
		t.Fatalf("run exited with %v:\n%s", err, p.output())
	}
	out := p.output()
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "modem running") && !strings.Contains(l, "listen=false") {
			t.Errorf("a monitor station started listening: %s", l)
		}
	}
	if strings.Contains(out, "this station will transmit a measurement") {
		t.Errorf("a monitor station warned that it would transmit probe answers:\n%s", out)
	}
	if !strings.Contains(out, "monitor interlock refuses every answer") {
		t.Errorf("a monitor station given -answer-probes did not say the flag has no effect:\n%s", out)
	}
}
