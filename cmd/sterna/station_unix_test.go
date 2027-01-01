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

	"github.com/joltcan/sterna/internal/bench"
)

// builtSterna builds the binary under test once for a test.
func builtSterna(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sterna")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// awaitLine reads the process's output until a line containing want appears
// and returns that line. The process is waiting for a signal, so the line is
// waited for and not slept for.
func (p *stopping) awaitLine(t *testing.T, want string) string {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case l, ok := <-p.lines:
			if !ok {
				t.Fatalf("exited before %q:\n%s", want, p.all.String())
			}
			p.all.WriteString(l + "\n")
			if strings.Contains(l, want) {
				return l
			}
		case <-deadline:
			t.Fatalf("no %q within 20 s:\n%s", want, p.all.String())
		}
	}
}

// The station run starts is the one its command line describes, read from
// the running station and not from the configuration built on the way.
// linkConfig and hostConfig are held by tests of their own; what run then
// did with their results was held by nothing, so a slip one line later, a
// callsign or a relay set between the configuration and arq.New, a host
// configuration altered before tnc.New, or SetListen given the wrong value,
// started a station that relays for strangers or answers under another
// name with every test passing.
//
// Two things are read. The startup line, which run builds from the session
// itself: who the station is and whether it answers calls, answers probes
// and relays. And what the host interface gives back when a client that
// changed the callsign and the probe settings goes, which is its own
// configuration and is logged as it is restored.
//
// Over -audio null with no PTT device: nothing is heard, so nothing is
// answered, and nothing can key.
func TestRunStartsTheStationItsCommandLineDescribes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := builtSterna(t)
	for _, c := range []struct {
		args     []string
		standing string // the end of the startup line
		restored []string
	}{
		{[]string{"-mycall", "w1aw", "-listen=false", "-probe-budget", "10m"},
			"mycall=W1AW listen=false answer_probes=false digipeat=false",
			[]string{`msg="restored the station's probe answering" answer_probes=false budget=10m0s`,
				`msg="restored the station's configured callsign" mycall=W1AW`}},
		{[]string{"-mycall", "sm0abc-7", "-answer-probes", "-digipeat"},
			"mycall=SM0ABC-7 listen=true answer_probes=true digipeat=true",
			[]string{`msg="restored the station's probe answering" answer_probes=true budget=1m0s`,
				`msg="restored the station's configured callsign" mycall=SM0ABC-7`}},
	} {
		var port string
		p := startOnFreePorts(t, "modem running", func(free string) *exec.Cmd {
			port = free
			return exec.Command(bin, append([]string{"run", "-audio", "null", "-ptt", "none", "-port", port}, c.args...)...)
		})
		running := p.output()
		running = strings.TrimSpace(running[strings.LastIndex(running, "modem running"):])
		if running != "modem running\" "+c.standing {
			t.Errorf("run %s started as\n%s\nwant\nmodem running\" %s", strings.Join(c.args, " "), running, c.standing)
		}

		// A client that takes the station's name and turns its probe
		// answering over, and goes.
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			t.Fatalf("the command port is not listening: %v\n%s", err, p.output())
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		replies := bufio.NewReader(conn)
		turned := "PROBERESPOND ON"
		if strings.Contains(c.standing, "answer_probes=true") {
			turned = "PROBERESPOND OFF"
		}
		for _, cmd := range []string{"MYCALL N0CALL", turned, "PROBEBUDGET 30"} {
			if _, err := io.WriteString(conn, cmd+"\r"); err != nil {
				t.Fatal(err)
			}
			for {
				line, err := replies.ReadString('\r')
				if err != nil {
					t.Fatalf("reading the answer to %s: %v\n%s", cmd, err, p.output())
				}
				if line == "WRONG\r" {
					t.Fatalf("%s was refused:\n%s", cmd, p.output())
				}
				if line == "OK\r" {
					break
				}
			}
		}
		_ = conn.Close()
		// In the order hostGone restores them.
		for _, want := range c.restored {
			if l := p.awaitLine(t, "restored the station's"); !strings.HasSuffix(l, want) {
				t.Errorf("run %s: when its client went the host interface logged\n%s\nwant it to end\n%s",
					strings.Join(c.args, " "), l, want)
			}
		}
		p.signal(t, syscall.SIGINT)
		if err := p.wait(t); err != nil {
			t.Fatalf("run exited with %v:\n%s", err, p.output())
		}
	}
}

// And run does warn, at startup, of a waveform its own machine's record says
// it could not decode: warnOfHeadroom has a test, and this is run calling
// it. The record is one written here, under a configuration directory that
// is the test's own, so the developer's is neither read nor replaced.
func TestRunWarnsAtStartupFromTheCapabilityRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	// Built first: go build finds its cache through HOME.
	bin := builtSterna(t)
	home := t.TempDir()
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(v, home)
	}
	if where, err := bench.Path(); err != nil || !strings.HasPrefix(where, home) {
		t.Skipf("the configuration directory here does not follow the environment: %s, %v", where, err)
	}
	rf := defaultRadioFlags(t)
	modem, err := rf.buildModem()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bench.Save(bench.Summarise([]bench.Result{
		{Waveform: modem.Name(), PayloadBytes: 128, RealTimeFactor: 154.9, Decoded: false},
	})); err != nil {
		t.Fatal(err)
	}
	p := startOnFreePorts(t, "modem running", func(port string) *exec.Cmd {
		return exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor", "-port", port)
	})
	p.signal(t, syscall.SIGINT)
	if err := p.wait(t); err != nil {
		t.Fatalf("run exited with %v:\n%s", err, p.output())
	}
	if out := p.output(); !strings.Contains(out, "failed to decode when this machine was measured") {
		t.Errorf("run started on a record that says it cannot decode %s and did not warn:\n%s", modem.Name(), out)
	}
}
