//go:build !windows

package main

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Every way a process is asked to stop has to run the shutdown that unkeys.
// Go's default for a signal nobody caught is to exit on the spot with every
// deferred call skipped, and a CM108 GPIO or a rigctld PTT then stays keyed
// with nothing left to release it. These run the real binary because the
// property is about the process, not about any function in it: -audio null and
// -ptt none, so nothing here can key a radio.
func TestStoppingAlwaysRunsTheShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "sterna")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	t.Run("a hangup stops rx in order", func(t *testing.T) {
		p := startStopping(t, exec.Command(bin, "rx", "-audio", "null", "-ptt", "none"), "listening")
		p.signal(t, syscall.SIGHUP)
		if err := p.wait(t); err != nil {
			t.Fatalf("rx exited with %v on SIGHUP; a lost ssh session must end in the orderly shutdown", err)
		}
		if !strings.Contains(p.output(), "msg=stopped") {
			t.Errorf("no msg=stopped line, so the shutdown did not run:\n%s", p.output())
		}
	})

	t.Run("a hangup stops run in order", func(t *testing.T) {
		port := freePortPair(t)
		cmd := exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor",
			"-port", strconv.Itoa(port))
		p := startStopping(t, cmd, "modem running")
		p.signal(t, syscall.SIGHUP)
		if err := p.wait(t); err != nil {
			t.Fatalf("run exited with %v on SIGHUP; a lost ssh session must end in the orderly shutdown:\n%s",
				err, p.output())
		}
	})

	t.Run("nohup still means nohup", func(t *testing.T) {
		// exec keeps the pid, so the signal reaches sterna itself with SIGHUP
		// already ignored, exactly as under nohup.
		cmd := exec.Command("/bin/sh", "-c", `trap '' HUP; exec "$0" rx -audio null -ptt none`, bin)
		p := startStopping(t, cmd, "listening")
		p.signal(t, syscall.SIGHUP)
		select {
		case <-p.done:
			t.Fatalf("rx stopped on a hangup it was started ignoring:\n%s", p.output())
		case <-time.After(time.Second):
		}
		p.signal(t, syscall.SIGINT)
		if err := p.wait(t); err != nil {
			t.Fatalf("rx exited with %v on SIGINT", err)
		}
	})

	// The reader goes away, as when an ssh session without a pty drops, and
	// nothing else happens: no signal arrives. That is a hangup too. The
	// process must stop rather than carry on unseen holding the sound card,
	// the PTT device and the TNC ports, and must stop in order: the first
	// write into the broken pipe, and the shutdown's own log lines after it,
	// would otherwise kill it with SIGPIPE before it had unkeyed anything.
	// rx and run log a receive line every 5 s, which finds the pipe broken.
	t.Run("a lost stderr stops rx in order", func(t *testing.T) {
		p := startStopping(t, exec.Command(bin, "rx", "-audio", "null", "-ptt", "none"), "listening")
		p.closeOutput()
		if err := p.wait(t); err != nil {
			t.Fatalf("rx exited with %v after its stderr reader went away", err)
		}
	})

	t.Run("a lost stderr stops run in order", func(t *testing.T) {
		port := freePortPair(t)
		cmd := exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor",
			"-port", strconv.Itoa(port))
		p := startStopping(t, cmd, "modem running")
		p.closeOutput()
		if err := p.wait(t); err != nil {
			t.Fatalf("run exited with %v after its stderr reader went away", err)
		}
	})

	t.Run("a lost stdout stops ptt-test in order", func(t *testing.T) {
		// 100 cycles take over three minutes; the first line written after
		// the reader goes, cycle 1's, has to end it well inside wait's 20 s.
		cmd := exec.Command(bin, "ptt-test", "-ptt", "none", "-cycles", "100", "-hold", "1s", "-gap", "1s")
		p := startStopping(t, cmd, "cycles,")
		p.closeOutput()
		if err := p.wait(t); err != nil {
			t.Fatalf("ptt-test exited with %v after its stdout reader went away", err)
		}
	})

	t.Run("ptt-test unkeys on an interrupt", func(t *testing.T) {
		cmd := exec.Command(bin, "ptt-test", "-ptt", "none", "-hold", "30s")
		// Ready once keyed, so the interrupt lands in the hold the test is
		// about rather than, now and then, before cycle 1 has begun.
		p := startStopping(t, cmd, "Keyed;")
		start := time.Now()
		p.signal(t, syscall.SIGINT)
		if err := p.wait(t); err != nil {
			t.Fatalf("ptt-test exited with %v on Ctrl-C, so it never unkeyed:\n%s", err, p.output())
		}
		if !strings.Contains(p.output(), "Stopped during cycle 1") {
			t.Errorf("ptt-test did not say it stopped and unkeyed:\n%s", p.output())
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("ptt-test held the carrier %v after Ctrl-C", took)
		}
	})

	t.Run("ptt-test refuses to hold a carrier", func(t *testing.T) {
		out, err := exec.Command(bin, "ptt-test", "-ptt", "none", "-hold", "61s").CombinedOutput()
		if err == nil {
			t.Fatalf("a 61 s hold was accepted:\n%s", out)
		}
		if !strings.Contains(string(out), "-hold") {
			t.Errorf("the refusal does not name -hold:\n%s", out)
		}
	})
}

// stopping is a sterna process under test, with its output collected.
type stopping struct {
	cmd   *exec.Cmd
	pipe  *os.File
	lines chan string
	all   strings.Builder
	done  chan error
}

// startStopping starts cmd with its stdout and stderr on one pipe and returns
// once a line containing ready has appeared.
func startStopping(t *testing.T, cmd *exec.Cmd, ready string) *stopping {
	t.Helper()
	// A real pipe rather than an io.Writer: exec would otherwise copy through
	// a pipe of its own, which keeps reading after this side stops, and the
	// process would never see a reader go away.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = w, w
	p := &stopping{cmd: cmd, pipe: r, lines: make(chan string, 256), done: make(chan error, 1)}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close() // the process holds its own copy; EOF comes when it exits
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
		close(p.lines)
	}()
	go func() { p.done <- cmd.Wait() }()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case l, ok := <-p.lines:
			if !ok {
				t.Fatalf("exited before %q:\n%s", ready, p.all.String())
			}
			p.all.WriteString(l + "\n")
			if strings.Contains(l, ready) {
				return p
			}
		case <-deadline:
			t.Fatalf("no %q within 20 s:\n%s", ready, p.all.String())
		}
	}
}

func (p *stopping) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// closeOutput stops reading, so that whatever the process writes next goes
// into a pipe with no reader.
func (p *stopping) closeOutput() { _ = p.pipe.Close() }

// wait returns how the process exited, failing the test if it does not.
func (p *stopping) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-p.done:
		for l := range p.lines {
			p.all.WriteString(l + "\n")
		}
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("still running 20 s after being told to stop:\n%s", p.all.String())
		return nil
	}
}

func (p *stopping) output() string { return p.all.String() }

// freePortPair finds a loopback port whose successor is free too, for run's
// command and data ports. Free when checked, which is as much as any test
// that hands a port to another process can say.
func freePortPair(t *testing.T) int {
	t.Helper()
	for i := 0; i < 50; i++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l2, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port+1))
		_ = l.Close()
		if err == nil {
			_ = l2.Close()
			return port
		}
	}
	t.Fatal("no free pair of loopback ports")
	return 0
}
