package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Every command must be reachable and described. The table makes drift
// structurally impossible, so these tests guard the table's own invariants
// rather than a second copy of the list.
func TestCommandTableIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range commands {
		switch {
		case c.name == "":
			t.Error("a command has no name")
		case c.summary == "":
			t.Errorf("%s has no summary, so it would appear blank in the help text", c.name)
		case c.run == nil:
			t.Errorf("%s is listed but has no implementation", c.name)
		case seen[c.name]:
			t.Errorf("%s is listed twice; the first would shadow the second", c.name)
		}
		seen[c.name] = true

		// A summary that starts with a capital or ends with a full stop reads
		// wrong in a column of one-line descriptions.
		if s := c.summary; s != strings.ToLower(s[:1])+s[1:] || strings.HasSuffix(s, ".") {
			t.Errorf("%s: summary should read as a lowercase phrase without a trailing stop: %q", c.name, s)
		}
	}
}

func TestUsageListsEveryCommand(t *testing.T) {
	text := usage()
	for _, c := range commands {
		if !strings.Contains(text, c.name) {
			t.Errorf("usage text omits %q", c.name)
		}
		if !strings.Contains(text, c.summary) {
			t.Errorf("usage text omits the summary for %q", c.name)
		}
	}
}

func TestLookup(t *testing.T) {
	for _, c := range commands {
		if got, ok := lookup(c.name); !ok || got.name != c.name {
			t.Errorf("lookup(%q) failed", c.name)
		}
	}
	if _, ok := lookup("no-such-command"); ok {
		t.Error("lookup accepted a command that does not exist")
	}
}

// The README teaches the commands to operators. A command that exists but is
// never mentioned there is one nobody will find; a command the README promises
// but that does not exist is worse, because the reader assumes they typed it
// wrong. Neither is caught by compiling.
func TestReadmeMentionsEveryCommand(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Skipf("README not readable: %v", err)
	}
	text := string(readme)
	// Commands whose absence from the README is a deliberate choice: they are
	// diagnostics for bringing hardware up, not part of normal operation.
	documentedElsewhere := map[string]bool{"tx": true, "rx": true, "devices": true}
	for _, c := range commands {
		if documentedElsewhere[c.name] {
			continue
		}
		if !strings.Contains(text, "sterna "+c.name) {
			t.Errorf("README never shows %q being run; either document it or mark it a diagnostic", c.name)
		}
	}
}

// Building the binary and running it is the only way to check that dispatch,
// flag parsing and exit codes actually behave. Skipped in short mode because it
// compiles the whole program.
func TestBinaryDispatch(t *testing.T) {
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

	t.Run("version succeeds and names the program", func(t *testing.T) {
		out, err := exec.Command(bin, "version").CombinedOutput()
		if err != nil {
			t.Fatalf("version: %v\n%s", err, out)
		}
		if !strings.HasPrefix(string(out), "sterna ") {
			t.Errorf("version output = %q, want it to start with the program name", out)
		}
	})

	t.Run("no arguments explains itself and fails", func(t *testing.T) {
		out, err := exec.Command(bin).CombinedOutput()
		if err == nil {
			t.Error("running with no command should exit non-zero")
		}
		if !strings.Contains(string(out), "usage:") {
			t.Errorf("expected usage text, got %q", out)
		}
	})

	t.Run("unknown command names the mistake", func(t *testing.T) {
		out, _ := exec.Command(bin, "nonsense").CombinedOutput()
		if !strings.Contains(string(out), "nonsense") {
			t.Errorf("the error should quote what was typed, got %q", out)
		}
	})

	t.Run("help is not an error", func(t *testing.T) {
		for _, flag := range []string{"-h", "--help", "help"} {
			out, err := exec.Command(bin, flag).CombinedOutput()
			if err != nil {
				t.Errorf("%s exited non-zero: %v", flag, err)
			}
			if !strings.Contains(string(out), "usage:") {
				t.Errorf("%s printed no usage text", flag)
			}
		}
	})

	// selftest is the one command that needs no hardware and no network, so it
	// is the one that can be run end to end here.
	t.Run("selftest round-trips the waveform", func(t *testing.T) {
		out, err := exec.Command(bin, "selftest").CombinedOutput()
		if err != nil {
			t.Fatalf("selftest: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "ok") {
			t.Errorf("selftest did not report success: %s", out)
		}
	})

	t.Run("every command accepts -h", func(t *testing.T) {
		for _, c := range commands {
			if c.name == "version" {
				continue // takes no flags
			}
			out, err := exec.Command(bin, c.name, "-h").CombinedOutput()
			// Go's flag package exits 0 for -h on ExitOnError sets.
			if err != nil && !strings.Contains(string(out), "Usage of") && !strings.Contains(string(out), "-") {
				t.Errorf("%s -h failed without printing flags: %v\n%s", c.name, err, out)
			}
		}
	})
}
