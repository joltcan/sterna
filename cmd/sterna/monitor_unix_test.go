//go:build !windows

package main

import (
	"bufio"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	var port string
	p := startOnFreePorts(t, "modem running", func(free string) *exec.Cmd {
		port = free
		return exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor",
			"-answer-probes", "-port", port)
	})
	// And tells a client so. The host interface's refusals are tested in its
	// own package with the interlock set by the test; that -monitor sets it
	// was not, and without it a client is told OK and watches every call fail
	// on the radio's refusal instead.
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("the command port is not listening: %v\n%s", err, p.output())
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	replies := bufio.NewReader(c)
	for _, cmd := range []string{"CONNECT N0CALL W1AW", "CQFRAME N0CALL", "PROBE W1AW", "LISTEN ON"} {
		if _, err := io.WriteString(c, cmd+"\r"); err != nil {
			t.Fatal(err)
		}
		// Each is answered OK or WRONG; anything else on the port is a
		// notification, not this command's answer.
		for {
			line, err := replies.ReadString('\r')
			if err != nil {
				t.Fatalf("reading the answer to %s: %v\n%s", cmd, err, p.output())
			}
			if line == "OK\r" {
				t.Errorf("a monitor station answered %s with OK; want WRONG", cmd)
			}
			if line == "OK\r" || line == "WRONG\r" {
				break
			}
		}
	}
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
