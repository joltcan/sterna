package contrib

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubSSH stands in for ssh on PATH while a whole harness runs. It runs
// nothing it is given: each remote command is appended to "ssh.log" in the
// stub directory as "host<TAB>command", on one line whatever it held, and
// answered from a fixed table, the way the station would have answered it. What differs between tests is read
// from files in that directory:
//
//	sha.HOST       the build checksum HOST reports (absent: the same everywhere)
//	running.HOST   present when HOST already has a modem running
//	completes      present when the transfer finishes by itself; absent, the
//	               receiver's file never grows and the sender never returns
//
// mktemp is answered with a directory named after the host, so a test can
// see which of a run's files went where.
//
// The two clients stay up until the harness stops them (modem_stop_connect),
// as the real ones do, or until "over" appears, which the test's cleanup
// writes so that nothing outlives it.
const stubSSH = `#!/bin/sh
for a; do host=$prev; prev=$a; cmd=$a; done
printf '%s\t%s\n' "$host" "$(printf '%s' "$cmd" | tr '\n' ' ')" >> "$STUB/ssh.log"
held() { # stay up, as a client does, until this host's clients are stopped
  i=0
  while [ ! -e "$STUB/clients-stopped.$host" ] && [ ! -e "$STUB/over" ] && [ $i -lt 2400 ]; do
    /bin/sleep 0.05; i=$((i + 1))
  done
}
case $cmd in
  true) ;;
  mktemp*) echo "/tmp/sterna-stub.$host" ;;
  *" version") echo "sterna test-build" ;;
  sha256sum*xfer-dst.bin*) [ -e "$STUB/completes" ] && echo "feedface  /tmp/xfer-dst.bin" ;;
  sha256sum*) cat "$STUB/sha.$host" 2>/dev/null || echo 0123456789abcdef ;;
  *modem_stop_connect) : > "$STUB/clients-stopped.$host" ;;
  *"modem_stop; modem_wait_gone") ;;
  *modem_running) [ -e "$STUB/running.$host" ] ;;
  *vcgencmd*) exit 1 ;;
  *" run -v "*) echo 'time=2026-01-01T00:00:00.000Z level=INFO msg="receive level" peak="-30 dBFS"' ;;
  head*xfer-src.bin*) echo "feedface  /tmp/xfer-src.bin" ;;
  *" connect -v "*" -recv "*)
    echo "Listening as the receiver"
    [ -e "$STUB/completes" ] && echo "Session ended."
    held ;;
  *" connect -v "*" -send "*)
    echo "Sending /tmp/xfer-src.bin"
    [ -e "$STUB/completes" ] && exit 0
    held; exit 130 ;;
  stat*) if [ -e "$STUB/completes" ]; then echo 800; else echo 0; fi ;;
  *ABORT*) ;;
  *" rx -waveform "*) ;;
  *) echo "stub ssh: no answer for: $cmd" >&2; exit 98 ;;
esac
`

// xferLink runs xfer-link.sh between two stations that do not exist, with
// stubSSH as its ssh, and returns what it printed and every remote command it
// issued. Nothing can reach a real station: the hosts are under .invalid, ssh
// is the stub, PATH holds the stub and the system's own tools only, and HOME
// is empty, so no bench.env of the operator's is read.
func xferLink(t *testing.T, setup map[string]string, env ...string) (out string, calls []string, err error) {
	t.Helper()
	return runHarness(t, "xfer-link.sh", setup, env...)
}

// runHarness is xferLink for any of the harnesses that take the receiving
// and the transmitting host as their two arguments.
func runHarness(t *testing.T, script string, setup map[string]string, env ...string) (out string, calls []string, err error) {
	t.Helper()
	needBash(t)
	dir := t.TempDir()
	// The harness waits by polling a condition a second or five at a time.
	// The conditions are what is under test, not the pace, so every sleep is
	// cut to a fifth of a second: the order of events is unchanged. Not
	// shorter, because the harness gives a station thirty turns to say it is
	// listening, and on a loaded machine the stub needs some of them.
	for name, text := range map[string]string{"ssh": stubSSH, "sleep": "#!/bin/sh\nexec /bin/sleep 0.2\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil { //nolint:gosec // a test's stand-in tool has to be executable
			t.Fatal(err)
		}
	}
	for name, text := range setup {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil { //nolint:gosec // read by the stub
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "over"), nil, 0o644) }) //nolint:gosec // a flag file
	// Bounded, because the faults this guards against are the ones that never
	// return: a guard that does not fire leaves the harness waiting on the
	// sender for good.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", script, "rx.invalid", "tx.invalid")
	cmd.Env = append([]string{
		"PATH=" + dir + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin",
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "STUB=" + dir,
		"RXCALL=N0CALL-1", "TXCALL=N0CALL-2",
	}, env...)
	// Its children hold the pipe, and a stub client that outlived a killed
	// harness must not hold the test with it.
	cmd.WaitDelay = 5 * time.Second
	b, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("%s was still running after 3 minutes and was killed:\n%s", script, b)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "ssh.log"))
	if strings.Contains(string(b), "stub ssh: no answer") || strings.Contains(string(log), "stub ssh: no answer") {
		t.Fatalf("the harness issued a remote command the stub does not know:\n%s", b)
	}
	return string(b), strings.Split(strings.TrimSuffix(string(log), "\n"), "\n"), err
}

// issued reports the position of the first remote command to host that
// contains what, or -1. A command that begins with the process helpers is
// judged by what it runs after defining them: the definitions name every
// helper, whichever one is called.
func issued(calls []string, host, what string) int {
	for i, c := range calls {
		cmd, ok := strings.CutPrefix(c, host+"\t")
		if !ok {
			continue
		}
		if strings.HasPrefix(cmd, "modem_names=") {
			cmd = cmd[strings.LastIndex(cmd, "}; ")+1:]
		}
		if strings.Contains(cmd, what) {
			return i
		}
	}
	return -1
}

// A transfer that carries nothing is stopped, and stopped the whole way: both
// clients interrupted, then both modems told to ABORT, and the run reported
// as STALLED with no time and no throughput beside it. The guard exists
// because a dead link once keyed two stations in turn for 157 minutes, and
// nothing ran it: no harness body was ever executed by a test.
func TestXferLinkStopsATransferThatCarriesNothing(t *testing.T) {
	out, calls, err := xferLink(t, nil, "STALL=1")
	if !strings.Contains(out, "STALLED: no new byte at rx.invalid") {
		t.Fatalf("a transfer whose file never grew was not reported as stalled:\n%s", out)
	}
	// And the run fails to whatever started it, by its status and not only
	// in words: it ended on an echo, and so exited 0.
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 1 {
		t.Errorf("a stalled transfer ended with %v; want exit status 1", err)
	}
	for _, h := range []string{"tx.invalid", "rx.invalid"} {
		stopped, aborted := issued(calls, h, "modem_stop_connect"), issued(calls, h, `printf "ABORT\r" >&3`)
		if stopped < 0 || aborted < 0 || aborted < stopped {
			t.Errorf("%s: its client was stopped at remote command %d and its modem aborted at %d; "+
				"want the client stopped, then the modem aborted:\n%s", h, stopped, aborted, strings.Join(calls, "\n"))
		}
		// On the modem's own command port, which is where ABORT is heard.
		if aborted >= 0 && !strings.Contains(calls[aborted], "/dev/tcp/127.0.0.1/8300") {
			t.Errorf("%s: ABORT was not sent to the modem's command port: %s", h, calls[aborted])
		}
	}
	if strings.Contains(out, "throughput") || strings.Contains(out, "PASS") || !strings.Contains(out, "FAIL") {
		t.Errorf("a stalled transfer was given a throughput or a pass:\n%s", out)
	}
	if !strings.Contains(out, "received 0/800 bytes before the transfer was stopped") {
		t.Errorf("a stalled transfer does not say what arrived before it was stopped:\n%s", out)
	}
}

// And one that completes is left alone: no client interrupted while it was
// sending, no modem aborted, and the result is the checksum's. The stall
// limit is one it cannot reach: the harness counts it in whole seconds of the
// wall clock, and at one second a stub sender slow to exit on a loaded
// machine would have been cut as stalled.
func TestXferLinkLeavesATransferThatCompletesAlone(t *testing.T) {
	out, calls, err := xferLink(t, map[string]string{"completes": ""}, "STALL=600")
	if err != nil || !strings.Contains(out, "PASS") {
		t.Fatalf("a completed transfer: %v\n%s", err, out)
	}
	if strings.Contains(out, "STALLED") || issued(calls, "tx.invalid", "ABORT") >= 0 ||
		issued(calls, "rx.invalid", "ABORT") >= 0 || issued(calls, "tx.invalid", "modem_stop_connect") >= 0 {
		t.Errorf("a transfer that completed was treated as stalled:\n%s\n%s", out, strings.Join(calls, "\n"))
	}
	if !strings.Contains(out, "received 800/800 bytes in ") {
		t.Errorf("a completed transfer does not report its size and time:\n%s", out)
	}
}

// A precondition that fails stops the run before any modem is started, and
// stops nothing either: the modem found running there is somebody else's,
// often the station's own service, and a harness that refused to share the
// sound card with it and then interrupted it on the way out would have taken
// a working station off the air to report that it could not run.
func TestXferLinkRefusesABenchItCannotTrust(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup map[string]string
		env   []string
		want  string
	}{
		{"different builds at the two ends", map[string]string{"sha.tx.invalid": "fedcba9876543210\n"}, nil,
			"PRECONDITION FAILED: different builds: rx=0123456789abcdef"},
		{"a modem already running at the receiver", map[string]string{"running.rx.invalid": ""}, nil,
			"PRECONDITION FAILED: rx.invalid already has sterna running"},
		{"a modem already running at the sender", map[string]string{"running.tx.invalid": ""}, nil,
			"PRECONDITION FAILED: tx.invalid already has sterna running"},
		{"no checksum from one end", map[string]string{"sha.rx.invalid": ""}, nil,
			"PRECONDITION FAILED: could not checksum"},
	} {
		out, calls, err := xferLink(t, c.setup, c.env...)
		if err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v, want it refused with %q:\n%s", c.name, err, c.want, out)
		}
		for _, h := range []string{"rx.invalid", "tx.invalid"} {
			if issued(calls, h, " run -v ") >= 0 || issued(calls, h, "modem_stop") >= 0 {
				t.Errorf("%s: a modem was started or stopped at %s after the refusal:\n%s",
					c.name, h, strings.Join(calls, "\n"))
			}
		}
	}
}

// A callsign is pasted into a command line run on the far host, so one that
// could be read as a flag or carry shell syntax is refused before anything
// is asked of either station. The stall limit plays no part in a refusal; it
// is short so that a refusal that was lost is reported in seconds, where the
// default let each callsign run its whole harness to a two-minute stall.
func TestXferLinkRefusesACallsignThatIsNotOne(t *testing.T) {
	for _, bad := range []string{"TXCALL=-x", "RXCALL=N0CALL;reboot", "TXCALL=N0 CALL", "RXCALL=$(id)"} {
		out, calls, err := xferLink(t, nil, bad, "STALL=1")
		if err == nil || !strings.Contains(out, "is not a callsign") {
			t.Errorf("%s: %v, want it refused as not a callsign:\n%s", bad, err, out)
		}
		if len(calls) != 1 || calls[0] != "" {
			t.Errorf("%s: the stations were asked something before the refusal: %q", bad, calls)
		}
	}
}

// bench-link.sh holds the same line: it measures nothing on a bench it
// cannot trust, starts no receiver there, and stops no modem it did not
// start. Its callsign goes onto a command line at the far end too.
func TestBenchLinkRefusesABenchItCannotTrust(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup map[string]string
		env   []string
		want  string
	}{
		{"different builds at the two ends", map[string]string{"sha.tx.invalid": "fedcba9876543210\n"}, nil,
			"PRECONDITION FAILED: different builds: rx=0123456789abcdef"},
		{"a modem already running at the receiver", map[string]string{"running.rx.invalid": ""}, nil,
			"PRECONDITION FAILED: rx.invalid already has sterna running"},
		{"a modem already running at the sender", map[string]string{"running.tx.invalid": ""}, nil,
			"PRECONDITION FAILED: tx.invalid already has sterna running"},
		{"a callsign that would read as a flag", nil, []string{"TXCALL=-x"}, "is not a callsign"},
	} {
		out, calls, err := runHarness(t, "bench-link.sh", c.setup, c.env...)
		if err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v, want it refused with %q:\n%s", c.name, err, c.want, out)
		}
		for _, h := range []string{"rx.invalid", "tx.invalid"} {
			if issued(calls, h, " rx -waveform ") >= 0 || issued(calls, h, " tx -mycall ") >= 0 ||
				issued(calls, h, "modem_stop") >= 0 {
				t.Errorf("%s: something was started or stopped at %s after the refusal:\n%s",
					c.name, h, strings.Join(calls, "\n"))
			}
		}
	}
}

// Everything a run leaves on a station goes in a directory the station's
// mktemp made for that run. The names used to be fixed ones in /tmp, which
// another account there could have made first, as a file or a link, for the
// run to write through (security review 2026-12-28, L-27).
//
// The stand-in ssh answers mktemp with a directory named after the host, so
// the commands the harness goes on to issue show where each file went.
func TestXferLinkKeepsItsStationFilesInADirectoryMktempMade(t *testing.T) {
	out, calls, err := xferLink(t, map[string]string{"completes": ""}, "STALL=600")
	if err != nil || !strings.Contains(out, "PASS") {
		t.Fatalf("a completed transfer: %v\n%s", err, out)
	}
	for _, host := range []string{"rx.invalid", "tx.invalid"} {
		asked := issued(calls, host, "mktemp -d /tmp/sterna-xfer.XXXXXX")
		started := issued(calls, host, " run -v ")
		if asked < 0 || started < 0 || asked > started {
			t.Errorf("%s: mktemp was command %d and the modem's start command %d; want a directory "+
				"asked for before anything is written there", host, asked, started)
		}
	}
	// Each file the run names on a station, and the station whose directory
	// it has to be in.
	for _, f := range []struct{ host, flag, name string }{
		{"rx.invalid", "-record ", "xfer-rx-"},
		{"tx.invalid", "-record ", "xfer-tx-"},
		{"rx.invalid", "-recv ", "xfer-dst.bin"},
		{"tx.invalid", "-send ", "xfer-src.bin"},
		{"tx.invalid", "/dev/urandom > ", "xfer-src.bin"},
		{"rx.invalid", "sha256sum ", "xfer-dst.bin"},
		{"rx.invalid", "stat -c %s ", "xfer-dst.bin"},
	} {
		want := f.flag + "/tmp/sterna-stub." + f.host + "/" + f.name
		if issued(calls, f.host, want) < 0 {
			t.Errorf("%s: no command with %q; the file is not in the directory mktemp made:\n%s",
				f.host, want, strings.Join(calls, "\n"))
		}
	}
	// And nothing is left under a name of the harness's own choosing.
	for _, c := range calls {
		for _, fixed := range []string{"/tmp/xfer-", "/tmp/bench.wav"} {
			if strings.Contains(c, fixed) {
				t.Errorf("a command still names a fixed file under /tmp (%s): %s", fixed, c)
			}
		}
	}
}
