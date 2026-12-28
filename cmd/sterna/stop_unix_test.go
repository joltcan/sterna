//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// Every way a process is asked to stop has to run the shutdown that unkeys.
// Go's default for a signal nobody caught is to exit on the spot with every
// deferred call skipped, and a CM108 GPIO or a rigctld PTT then stays keyed
// with nothing left to release it. These run the real binary because the
// property is about the process, not about any function in it: -audio null,
// -ptt none or -monitor, and for ptt-test a stand-in rigctld on loopback, so
// nothing here can key a radio.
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
		p := startOnFreePorts(t, "modem running", func(port string) *exec.Cmd {
			return exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor", "-port", port)
		})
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
		p := startOnFreePorts(t, "modem running", func(port string) *exec.Cmd {
			return exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null", "-monitor", "-port", port)
		})
		p.closeOutput()
		if err := p.wait(t); err != nil {
			t.Fatalf("run exited with %v after its stderr reader went away", err)
		}
	})

	// ptt-test refuses -ptt none, which keys nothing, so these key a stand-in
	// rigctld on loopback. That also lets them check the line itself ended
	// unkeyed, rather than only that the process said so.
	t.Run("a lost stdout stops ptt-test in order", func(t *testing.T) {
		rig := startFakeRigctld(t)
		// 100 cycles take over three minutes; the first line written after
		// the reader goes, cycle 1's, has to end it well inside wait's 20 s.
		cmd := exec.Command(bin, "ptt-test", "-ptt", rig.spec(), "-cycles", "100", "-hold", "1s", "-gap", "1s")
		p := startStopping(t, cmd, "cycles,")
		p.closeOutput()
		if err := p.wait(t); err != nil {
			t.Fatalf("ptt-test exited with %v after its stdout reader went away", err)
		}
		if keyed, _ := rig.state(); keyed {
			t.Error("ptt-test exited with the line still keyed")
		}
	})

	t.Run("ptt-test unkeys on an interrupt", func(t *testing.T) {
		rig := startFakeRigctld(t)
		cmd := exec.Command(bin, "ptt-test", "-ptt", rig.spec(), "-hold", "30s")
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
		if keyed, keys := rig.state(); keyed || keys != 1 {
			t.Errorf("after Ctrl-C the line is keyed=%v, having been keyed %d times; want unkeyed after one key",
				keyed, keys)
		}
	})

	// SIGTERM is what a service manager sends, and systemd stops the station
	// with it every time; no test sent one. And the two commands that
	// transmit were only ever stopped with nothing to key, run under -monitor
	// and tx not at all, so nothing saw what their shutdown does to a line.
	// These hold a stand-in rigctld's.
	//
	// tx reads a recording of hiss, because a station that has heard nothing
	// calls the channel busy and never keys, and writes its audio nowhere.
	// It is stopped part way through a long run, once it has keyed.
	t.Run("a service manager's stop ends tx in order with the line released", func(t *testing.T) {
		rig := startFakeRigctld(t)
		cmd := exec.Command(bin, "tx", "-mycall", "N0CALL", "-audio", "wav", "-in", longHissWAV(t),
			"-ptt", rig.spec(), "-count", "1000", "-interval", "10ms")
		p := startStopping(t, cmd, "msg=sent")
		p.signal(t, syscall.SIGTERM)
		if err := p.wait(t); err != nil {
			t.Fatalf("tx exited with %v on SIGTERM; it must end in the orderly shutdown:\n%s", err, p.output())
		}
		if keyed, keys := rig.state(); keyed || keys == 0 {
			t.Errorf("after SIGTERM the line is keyed=%v, having been keyed %d times; "+
				"want it keyed at least once and left unkeyed", keyed, keys)
		}
		// One release more than there were keys: closing the radio releases
		// the line whatever it believes the state to be, which is what is
		// left to release a line the transmit path lost track of.
		if keys, unkeys := rig.releases(); unkeys <= keys {
			t.Errorf("tx keyed the line %d times and released it %d times; want one release more, "+
				"from closing the radio on the way out", keys, unkeys)
		}
	})

	// run over -audio null hears nothing and so keys nothing, which leaves
	// the release that closing the radio sends as the only thing the line
	// sees. It is not under -monitor here: a monitor station opens no line.
	for name, sig := range map[string]syscall.Signal{
		"a service manager's stop": syscall.SIGTERM, "an interrupt": syscall.SIGINT,
	} {
		t.Run(name+" ends run in order with the line released", func(t *testing.T) {
			rig := startFakeRigctld(t)
			p := startOnFreePorts(t, "modem running", func(port string) *exec.Cmd {
				return exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "null",
					"-ptt", rig.spec(), "-port", port)
			})
			p.signal(t, sig)
			if err := p.wait(t); err != nil {
				t.Fatalf("run exited with %v on %v; it must end in the orderly shutdown:\n%s", err, sig, p.output())
			}
			if keys, unkeys := rig.releases(); keys != 0 || unkeys == 0 {
				t.Errorf("run keyed the line %d times and released it %d times; want it never "+
					"keyed, and released once as the radio closed", keys, unkeys)
			}
		})
	}

	t.Run("ptt-test refuses to hold a carrier", func(t *testing.T) {
		rig := startFakeRigctld(t)
		out, err := exec.Command(bin, "ptt-test", "-ptt", rig.spec(), "-hold", "61s").CombinedOutput()
		if err == nil {
			t.Fatalf("a 61 s hold was accepted:\n%s", out)
		}
		if !strings.Contains(string(out), "-hold") {
			t.Errorf("the refusal does not name -hold:\n%s", out)
		}
		if _, keys := rig.state(); keys != 0 {
			t.Errorf("a refused -hold keyed the line %d times", keys)
		}
	})
}

// fakeRigctld answers rigctld's PTT commands on a loopback port and keeps the
// state they set. It is a line with nothing on the end of it: ptt-test's
// shutdown paths can be run against it with no radio anywhere.
type fakeRigctld struct {
	ln    net.Listener
	mu    sync.Mutex
	keyed bool
	keys  int
	// unkeys counts the releases, which outnumber the keys by the one a
	// command sends as it closes the line: rig.Controller.Close releases
	// whatever state it believes the line is in.
	unkeys int
	// stuck makes it refuse every release and stay keyed: a rig that will
	// not take "T 0". Set before anything connects.
	stuck bool
}

func startFakeRigctld(t *testing.T) *fakeRigctld {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRigctld{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

// serve answers every command with success, as rigctld does a PTT set.
func (f *fakeRigctld) serve(c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		f.mu.Lock()
		switch strings.TrimSpace(sc.Text()) {
		case "T 1":
			f.keyed = true
			f.keys++
		case "T 0":
			f.unkeys++
			if f.stuck {
				f.mu.Unlock()
				if _, err := c.Write([]byte("RPRT -1\n")); err != nil {
					return
				}
				continue
			}
			f.keyed = false
		}
		f.mu.Unlock()
		if _, err := c.Write([]byte("RPRT 0\n")); err != nil {
			return
		}
	}
}

func (f *fakeRigctld) spec() string { return "rig:" + f.ln.Addr().String() }

func (f *fakeRigctld) state() (keyed bool, keys int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keyed, f.keys
}

// releases reports how often the line was keyed and how often released.
func (f *fakeRigctld) releases() (keys, unkeys int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys, f.unkeys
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
	p, err := tryStart(t, cmd, ready)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// startOnFreePorts starts the run that build makes for a free pair of
// loopback ports, as startStopping does, and starts it again on another pair
// if it lost one of them before it could bind it. freePortPair can only find
// ports that are free when it looks, and has to let them go so the child can
// bind them; anything else on the machine may take one in between. Measured:
// one full -race run of the suite on a busy workstation lost a data port that
// way, and the test failed on a port, not on what it tests.
func startOnFreePorts(t *testing.T, ready string, build func(port string) *exec.Cmd) *stopping {
	t.Helper()
	for attempt := 1; ; attempt++ {
		p, err := tryStart(t, build(strconv.Itoa(freePortPair(t))), ready)
		if err == nil {
			return p
		}
		if attempt == 5 || !strings.Contains(err.Error(), "already in use") {
			t.Fatal(err)
		}
		t.Logf("attempt %d lost a port before binding it; trying another pair", attempt)
	}
}

// tryStart is startStopping, reporting a process that exited before ready, or
// never said it, as an error rather than failing the test.
func tryStart(t *testing.T, cmd *exec.Cmd, ready string) (*stopping, error) {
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
				return nil, fmt.Errorf("exited before %q:\n%s", ready, p.all.String())
			}
			p.all.WriteString(l + "\n")
			if strings.Contains(l, ready) {
				return p, nil
			}
		case <-deadline:
			return nil, fmt.Errorf("no %q within 20 s:\n%s", ready, p.all.String())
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
// command and data ports. Both are released before it returns, because the
// run under test has to bind them itself, so they are free when checked and
// no longer: anything else on the machine may take either in between. Its
// callers retry on that, five attempts in all. startOnFreePorts starts its
// process again on a new pair when it exits saying a port is already in use,
// and TestRunWiringEndsCleanlyAtTheEndOfItsAudio does the same around cmdRun.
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

// longHissWAV writes twenty seconds of low hiss, for a command that has to
// transmit: carrier sense calls a channel busy until the squelch has
// measured a noise floor, and one second of hiss is not enough for it to.
// The file is read faster than real time, so this costs no waiting.
func longHissWAV(t *testing.T) string {
	t.Helper()
	in := filepath.Join(t.TempDir(), "hiss.wav")
	rng := rand.New(rand.NewSource(1))
	hiss := make([]int16, 20*audio.SampleRate)
	for i := range hiss {
		hiss[i] = int16(rng.NormFloat64() * 300)
	}
	if err := audio.WriteWAV(in, hiss); err != nil {
		t.Fatal(err)
	}
	return in
}
