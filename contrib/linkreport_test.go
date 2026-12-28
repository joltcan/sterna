package contrib

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// linkReport runs link-report.sh over a sender's and a receiver's modem log
// and returns what it printed.
func linkReport(t *testing.T, tx, rx string) string {
	t.Helper()
	needBash(t)
	dir := t.TempDir()
	for name, text := range map[string]string{"tx-modem.log": tx, "rx-modem.log": rx} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil { //nolint:gosec // a fixture
			t.Fatal(err)
		}
	}
	out, err := exec.Command("bash", "link-report.sh", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("link-report.sh: %v\n%s", err, out)
	}
	return string(out)
}

// logLines repeats a modem log line n times.
func logLines(n int, line string) string { return strings.Repeat(line+"\n", n) }

const (
	sentTwo  = `time=2026-01-01T00:00:00.000Z level=DEBUG msg=transmitting frames=2`
	sentOne  = `time=2026-01-01T00:00:00.000Z level=DEBUG msg=transmitting frames=1`
	received = `time=2026-01-01T00:00:00.000Z level=DEBUG msg="frame received" type=DATA`
)

func quality(snr, blocks string) string {
	return `time=2026-01-01T00:00:00.000Z level=DEBUG msg="frame quality" blocks=` + blocks + ` snr="` + snr + ` dB in-band"`
}

// link-report.sh is what tells a run whose path failed from one whose
// receiver did, which is the question every bad transfer starts with, and it
// was never run by a test nor even parsed by one. These are its three
// answers and its silence, each from logs whose counts are known: eight
// frames sent one way and two decoded, with what did decode strong, weak, or
// absent.
func TestLinkReportNamesWhichEndLostTheFrames(t *testing.T) {
	// The reply direction is healthy throughout: four sent, four decoded.
	replies := logLines(4, sentOne)
	for _, c := range []struct {
		name        string
		rx          string // what the receiving station logged of the eight frames sent to it
		want, never []string
	}{
		{"strong frames, few of them: the receiver",
			logLines(2, received) + quality("15.0", "4/4") + "\n" + quality("13.5", "4/4") + "\n",
			[]string{"sent   8  decoded   2 (25%)  payload-failed  0  SNR best 15.0 median 13.5", "RECEIVER:", "VERDICT:"},
			[]string{"PATH:", "UNKNOWN:", "UNCLEAR:"}},
		{"weak frames: the path",
			logLines(2, received) + quality("5.5", "4/4") + "\n" + quality("7.0", "2/4") + "\n",
			[]string{"sent   8  decoded   2 (25%)  payload-failed  1  SNR best 7.0 median 5.5", "PATH:", "VERDICT:"},
			[]string{"RECEIVER:", "UNKNOWN:", "UNCLEAR:"}},
		{"nothing decoded at all: the logs cannot say",
			"",
			[]string{"sent   8  decoded   0 (0%)  payload-failed  0  SNR best none median none", "UNKNOWN:", "VERDICT:"},
			[]string{"RECEIVER:", "PATH:", "UNCLEAR:"}},
		{"a direction that delivered: no verdict",
			logLines(7, received) + logLines(7, quality("15.0", "4/4")),
			[]string{"sent   8  decoded   7 (87%)"},
			[]string{"RECEIVER:", "PATH:", "UNKNOWN:", "UNCLEAR:", "VERDICT:"}},
	} {
		out := linkReport(t, logLines(4, sentTwo)+logLines(4, received), c.rx+replies)
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: the report does not say %q:\n%s", c.name, w, out)
			}
		}
		for _, n := range c.never {
			if strings.Contains(out, n) {
				t.Errorf("%s: the report says %q:\n%s", c.name, n, out)
			}
		}
		if !strings.Contains(out, "receiver -> sender (reply) sent   4  decoded   4 (100%)") {
			t.Errorf("%s: the healthy reply direction is not reported as four of four:\n%s", c.name, out)
		}
	}
}
