package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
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
	// is the one that can be run end to end here. It has to cover the waveform
	// run transmits by default, not only the bring-up one: it tried fsk1200
	// alone, and a green selftest said nothing about the station's waveform.
	t.Run("selftest round-trips both waveforms", func(t *testing.T) {
		out, err := exec.Command(bin, "selftest").CombinedOutput()
		if err != nil {
			t.Fatalf("selftest: %v\n%s", err, out)
		}
		if n := strings.Count(string(out), "decode:    ok"); n != 2 {
			t.Errorf("selftest reported %d successful decodes, want 2:\n%s", n, out)
		}
		for _, want := range []string{"fsk1200", defaultOFDMProfile.Name()} {
			if !strings.Contains(string(out), want) {
				t.Errorf("selftest never names %s:\n%s", want, out)
			}
		}
	})

	// The default bench's help names must be one -profile accepts: it named
	// "narrow", which is refused as an unknown profile.
	t.Run("bench names a default profile it accepts", func(t *testing.T) {
		out, _ := exec.Command(bin, "bench", "-h").CombinedOutput()
		if want := "(default: " + defaultOFDMProfile.Name() + ","; !strings.Contains(string(out), want) {
			t.Errorf("bench -h does not say %q:\n%s", want, out)
		}
	})

	// And says what the command is for: `devices -h` printed "Usage of
	// devices:" and nothing else.
	t.Run("every command accepts -h and says what it is for", func(t *testing.T) {
		for _, c := range commands {
			out, err := exec.Command(bin, c.name, "-h").CombinedOutput()
			// Go's flag package exits 0 for -h on ExitOnError sets.
			if err != nil {
				t.Errorf("%s -h failed: %v\n%s", c.name, err, out)
			}
			if !strings.Contains(string(out), "usage: sterna "+c.name) || !strings.Contains(string(out), c.summary) {
				t.Errorf("%s -h does not give its usage line and summary:\n%s", c.name, out)
			}
		}
	})
}

// The link layer's payload cap must leave room for the frame header, or every
// send fails with "payload too large" — and it fails silently from the
// operator's side, as a transfer that simply never progresses. Found on
// hardware after the cap was changed from a hardcoded 128 to the waveform's
// own maximum, which is off by exactly the header.
func TestPayloadCapLeavesRoomForTheHeader(t *testing.T) {
	for _, m := range []phy.Modem{fsk.New(), mustOFDM(t, "QPSK-1/2"), mustOFDM(t, "QAM256-3/4")} {
		room := m.MaxPayload() - dataFrameOverhead()
		if room < 1 {
			t.Errorf("%s: cap %d leaves no room", m.Name(), room)
			continue
		}
		f := &wire.Frame{Type: wire.TypeData, Version: wire.Version, Session: 1,
			Payload: make([]byte, room)}
		b, err := f.Encode()
		if err != nil {
			t.Fatalf("%s: %v", m.Name(), err)
		}
		if len(b) > m.MaxPayload() {
			t.Errorf("%s: a full frame is %d bytes but the waveform carries %d",
				m.Name(), len(b), m.MaxPayload())
		}
	}
}

func mustOFDM(t *testing.T, mode string) phy.Modem {
	t.Helper()
	w, err := ofdm.NewWaveform(mode)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The profile flag has to reach the waveform, and it has to default to narrow.
// DataPort is not a preference: it is the only carrier range that fits a
// microphone path and a 12.5 kHz channel, so an operator who has not chosen
// must get it.
func TestProfileFlagReachesTheWaveform(t *testing.T) {
	build := func(profile string) (phy.Modem, error) {
		r := &radioFlags{waveform: "ofdm", ofdmMode: "QPSK-1/2", ofdmProfile: profile}
		return r.buildModem()
	}
	for _, tc := range []struct {
		flag string
		want string
	}{
		{ofdm.DataPort.Name(), "NARROW"},
		{"dataport-wide", "WIDE"},
		{"DATAPORT-WIDE", "WIDE"}, // the operator should not have to match the case
	} {
		m, err := build(tc.flag)
		if err != nil {
			t.Fatalf("-profile %s: %v", tc.flag, err)
		}
		bw, ok := m.(interface{ Bandwidth() string })
		if !ok {
			t.Fatalf("-profile %s: the OFDM waveform no longer reports a bandwidth, "+
				"so the TNC layer will advertise narrow whatever is on the air", tc.flag)
		}
		if got := bw.Bandwidth(); got != tc.want {
			t.Errorf("-profile %s advertises %q, want %q", tc.flag, got, tc.want)
		}
	}

	// The default, taken from the flag registration rather than restated here.
	var rf radioFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	rf.register(fs)
	rf.waveform = "ofdm"
	m, err := rf.buildModem()
	if err != nil {
		t.Fatal(err)
	}
	if bw := m.(interface{ Bandwidth() string }).Bandwidth(); bw != "NARROW" {
		t.Errorf("the default profile advertises %q; narrow must be the default everywhere", bw)
	}

	// And an unknown one is refused rather than quietly widened or narrowed.
	if _, err := build("6khz"); err == nil {
		t.Error("an unknown profile name was accepted")
	}
}
