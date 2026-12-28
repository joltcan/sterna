// Package contrib holds no Go code: these tests run the shell the link
// harnesses share, because a harness that misreads the bench produces a
// plausible number rather than an error.
package contrib

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// harnesses are the scripts that start and stop modems on the stations.
var harnesses = []string{
	"bench-link.sh", "link-asymmetry.sh", "linkcheck.sh", "txdelay-sweep.sh", "xfer-link.sh",
}

// needBash skips where the harnesses cannot run anyway. They drive Linux
// stations from a Unix shell; on Windows a bash may exist, but the stub
// commands below are shell scripts found through PATH, which it does not
// promise to run.
func needBash(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the link harnesses are not run from Windows")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash here")
	}
}

// stubbed runs body in bash after loading the process helpers for bin, as a
// station's shell would after ssh, with pgrep, pkill and ps replaced by
// scripts that answer from files in dir: "running" holds one process name a
// line with its pid, "args" holds "pid command line", and "killed" collects
// the names pkill was asked to interrupt.
func stubbed(t *testing.T, dir, bin, body string) (string, error) {
	t.Helper()
	return stubbedIn(t, "bash", dir, bin, body)
}

// stubbedIn is stubbed with the station's shell named: the text runs in
// whatever shell the station's account has, and that is not always bash.
func stubbedIn(t *testing.T, shell, dir, bin, body string) (string, error) {
	t.Helper()
	needBash(t)
	stubs := map[string]string{
		// pgrep -x NAME: exact match on the name, as procps does, printing pids.
		"pgrep": `#!/bin/sh
[ "$1" = -x ] || exit 2
awk -v n="$2" '$1 == n { print $2; found = 1 } END { exit !found }' "$STUB/running"`,
		"pkill": `#!/bin/sh
[ "$1" = -INT ] && [ "$2" = -x ] || exit 2
echo "$3" >> "$STUB/killed"`,
		// ps -o args= -p PID
		"ps": `#!/bin/sh
awk -v p="$4" '$1 == p { sub(/^[^ ]+ /, ""); print }' "$STUB/args"`,
		// The bounded wait sleeps a second a turn; counted, not slept.
		"sleep": `#!/bin/sh
echo "$1" >> "$STUB/slept"`,
	}
	for name, text := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"running", "args", "killed", "slept"} {
		fh, err := os.OpenFile(filepath.Join(dir, f), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fh.Close()
	}
	// The local half, as a harness does it: source the helpers, build the
	// text for the station from BIN, then hand that text to a fresh shell,
	// which is what ssh does with it.
	script := `. ./modem-procs.sh || exit 97
MODEM_PROCS=$(modem_procs "$1")
exec "$3" -c "$MODEM_PROCS; $2"`
	cmd := exec.Command("bash", "-c", script, "bash", bin, body, shell)
	cmd.Env = append(os.Environ(), "STUB="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A modem holds the sound card whatever its file is called. The harnesses
// looked for "sterna" and "sterna-ab" only, so a build run as sterna-HASH
// through BIN was missed by the stale-process check and never stopped
// afterwards, and the run hung. The name is cut to 15 characters because
// that is all of it the kernel keeps and all that pgrep -x compares: asked
// for the full name of a longer one, it matches nothing.
func TestAModemNamedAfterBINIsFoundAndStopped(t *testing.T) {
	for _, c := range []struct {
		bin, proc string
	}{
		{"$HOME/src/sterna/sterna", "sterna"},
		{"/usr/local/bin/sterna-ab", "sterna-ab"},
		{"$HOME/bin/sterna-1a2b3c4", "sterna-1a2b3c4"},
		{"/tmp/sterna-0123456789abcdef", "sterna-01234567"},
		// The service's name is looked for whatever BIN is: it is the
		// process most likely to be holding the card.
		{"/tmp/sterna-0123456789abcdef", "sterna-ab"},
		{"/tmp/modem-under-test", "sterna"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "running"), []byte(c.proc+" 4242\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := stubbed(t, dir, c.bin, "modem_running"); err != nil {
			t.Errorf("BIN=%s with %q running: not seen as running: %v %s", c.bin, c.proc, err, out)
		}
		if out, err := stubbed(t, dir, c.bin, "modem_stop"); err != nil {
			t.Errorf("BIN=%s: modem_stop: %v %s", c.bin, err, out)
		}
		killed, _ := os.ReadFile(filepath.Join(dir, "killed"))
		if !strings.Contains("\n"+string(killed), "\n"+c.proc+"\n") {
			t.Errorf("BIN=%s with %q running: it was not interrupted; pkill was asked for %q",
				c.bin, c.proc, strings.Fields(string(killed)))
		}
	}
}

// Each modem is interrupted once. BIN is usually "sterna" itself, and a list
// that named it twice sent two SIGINTs: the second can end a process before
// the shutdown the first started has written its recording.
func TestAModemIsInterruptedOnce(t *testing.T) {
	for _, bin := range []string{"$HOME/src/sterna/sterna", "/usr/local/bin/sterna-ab", "/tmp/sterna-0123456789abcdef"} {
		dir := t.TempDir()
		if out, err := stubbed(t, dir, bin, "modem_stop"); err != nil {
			t.Fatalf("BIN=%s: modem_stop: %v %s", bin, err, out)
		}
		killed, _ := os.ReadFile(filepath.Join(dir, "killed"))
		seen := map[string]int{}
		for _, n := range strings.Fields(string(killed)) {
			seen[n]++
		}
		for n, times := range seen {
			if times != 1 {
				t.Errorf("BIN=%s: %s was interrupted %d times", bin, n, times)
			}
		}
		if seen["sterna"] != 1 || seen["sterna-ab"] != 1 {
			t.Errorf("BIN=%s: pkill was asked for %v; sterna and sterna-ab must each be there", bin, seen)
		}
	}
}

// Nothing running is nothing running: a check that always says "busy" would
// refuse every run, and one that waits on a process that is gone would hang.
func TestAnIdleStationIsNotBusy(t *testing.T) {
	dir := t.TempDir()
	if out, err := stubbed(t, dir, "/tmp/sterna-0123456789abcdef", "modem_running"); err == nil {
		t.Errorf("an idle station reads as busy: %s", out)
	}
	if out, err := stubbed(t, dir, "/tmp/sterna-0123456789abcdef", "modem_wait_gone"); err != nil {
		t.Errorf("waiting for nothing to exit failed: %v %s", err, out)
	}
	// Something else that merely starts with the name is not the modem.
	if err := os.WriteFile(filepath.Join(dir, "running"), []byte("sterna-other 7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := stubbed(t, dir, "$HOME/src/sterna/sterna", "modem_running"); err == nil {
		t.Errorf("a process called sterna-other reads as this modem: %s", out)
	}
}

// The harnesses send the helpers and a command as one line, joined by a
// semicolon, to whatever shell the station's account has. These are the
// commands they send, run in each shell this machine has: a station that
// still has a modem after the bounded wait must be refused, and that wait
// must end, with status 3, rather than hang the run.
func TestTheCommandsTheHarnessesSendRunInAPlainShell(t *testing.T) {
	needBash(t)
	for _, shell := range []string{"bash", "sh", "dash"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		for _, c := range []struct {
			running string
			body    string
			status  int
			slept   int
		}{
			{"", "modem_running", 1, 0},
			{"sterna-01234567 7\n", "modem_running", 0, 0},
			{"", "modem_stop; modem_wait_gone", 0, 0},
			{"sterna-ab 7\n", "modem_stop; modem_wait_gone", 3, 20},
			{"", "modem_wait_gone; if modem_running; then exit 1; fi", 0, 0},
			{"sterna 7\n", "modem_wait_gone; if modem_running; then exit 1; fi", 1, 20},
			{"", "modem_stop_connect", 0, 0},
		} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "running"), []byte(c.running), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := stubbedIn(t, shell, dir, "/tmp/sterna-0123456789abcdef", c.body)
			status := 0
			if ee, ok := err.(*exec.ExitError); ok {
				status = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("%s: %q: %v", shell, c.body, err)
			}
			if status != c.status || strings.TrimSpace(out) != "" {
				t.Errorf("%s, running %q: %q ended with status %d, want %d; output %q",
					shell, strings.TrimSpace(c.running), c.body, status, c.status, out)
			}
			slept, _ := os.ReadFile(filepath.Join(dir, "slept"))
			if n := len(strings.Fields(string(slept))); n != c.slept {
				t.Errorf("%s, running %q: %q waited %d turns, want %d",
					shell, strings.TrimSpace(c.running), c.body, n, c.slept)
			}
		}
	}
}

// Stopping the transfer clients must stop the clients and leave the modems,
// which are the same binary under the same name: only the command word tells
// them apart. The old pattern, "[s]terna(-ab)? connect", did not match a
// client run as sterna-HASH, so a stalled transfer's clients were left
// running, and it had to dodge matching the ssh command line that carried it.
func TestStoppingTheClientsLeavesTheModems(t *testing.T) {
	needBash(t)
	dir := t.TempDir()
	start := func() *exec.Cmd {
		c := exec.Command("sleep", "30")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
		return c
	}
	client, modem := start(), start()
	name := "sterna-01234567"
	running := name + " " + strconv.Itoa(client.Process.Pid) + "\n" + name + " " + strconv.Itoa(modem.Process.Pid) + "\n"
	args := strconv.Itoa(client.Process.Pid) + " /tmp/sterna-0123456789abcdef connect -v -mycall N0CALL -recv /tmp/x\n" +
		strconv.Itoa(modem.Process.Pid) + " /tmp/sterna-0123456789abcdef run -v -mycall N0CALL -note connect\n"
	for f, text := range map[string]string{"running": running, "args": args} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := stubbed(t, dir, "/tmp/sterna-0123456789abcdef", "modem_stop_connect"); err != nil {
		t.Fatalf("modem_stop_connect: %v %s", err, out)
	}
	if err := client.Wait(); err == nil || !strings.Contains(err.Error(), "interrupt") {
		t.Errorf("the client was not interrupted: %v", err)
	}
	// Signal 0 asks only whether the process is still there.
	if err := exec.Command("kill", "-0", strconv.Itoa(modem.Process.Pid)).Run(); err != nil {
		t.Errorf("the modem was stopped along with the clients: %v", err)
	}
}

// Every harness takes its process names from the shared helpers. One that
// keeps a list of its own is the bug above waiting to be found again.
func TestEveryHarnessUsesTheSharedProcessHelpers(t *testing.T) {
	for _, name := range harnesses {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if !strings.Contains(text, "modem-procs.sh") || !strings.Contains(text, `modem_procs "$BIN"`) {
			t.Errorf("%s does not build its process checks from BIN with modem-procs.sh", name)
		}
		for _, old := range []string{"pgrep -x sterna", "pkill -INT -x sterna", "terna(-ab)? connect"} {
			if strings.Contains(text, old) {
				t.Errorf("%s still names the modem's process itself: %q", name, old)
			}
		}
	}
}

// Every script here at least parses. link-report.sh starts no modem, so it
// was not among the harnesses, and nothing had ever read it.
func TestEveryScriptParses(t *testing.T) {
	needBash(t)
	scripts, err := filepath.Glob("*.sh")
	if err != nil || len(scripts) < len(harnesses)+2 {
		t.Fatalf("found %d scripts here (%v); the harnesses, their helpers and the report are more", len(scripts), err)
	}
	for _, name := range scripts {
		if out, err := exec.Command("bash", "-n", name).CombinedOutput(); err != nil {
			t.Errorf("bash -n %s: %v %s", name, err, out)
		}
	}
}

// tnc-terminal.ps1 printed what it received straight to the console, and on
// the data port that is whatever the far station sent: an escape sequence in
// session data reached the operator's terminal (security review 2026-12-28,
// L-26). There is no PowerShell where these tests run, so this cannot show
// the filter working. It holds the one thing that can be read: nothing
// decoded from the socket is written to the host except through the filter.
func TestTheWindowsTerminalPrintsNothingUnfiltered(t *testing.T) {
	src, err := os.ReadFile("tnc-terminal.ps1")
	if err != nil {
		t.Fatal(err)
	}
	filtered := 0
	for n, line := range strings.Split(string(src), "\n") {
		code, _, _ := strings.Cut(line, "#")
		if !strings.Contains(code, "Write-Host") {
			continue
		}
		switch {
		case strings.Contains(code, "Format-Received"):
			filtered++
		case strings.Contains(code, "GetString"), strings.Contains(code, "$received"), strings.Contains(code, "$buf"):
			t.Errorf("line %d writes received bytes to the console unfiltered: %s", n+1, strings.TrimSpace(line))
		}
	}
	if filtered != 1 {
		t.Errorf("%d lines print through Format-Received, want the one that prints what was received", filtered)
	}
	if !strings.Contains(string(src), "function Format-Received") {
		t.Error("the filter is called and not defined")
	}
}
