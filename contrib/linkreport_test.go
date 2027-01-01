package contrib

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
//
// Then each line the verdict is drawn on, from a case on either side of it.
// The script's comment says where the lines are and what they were
// calibrated on (30% delivered, 9 and 12 dB with a gap between, and three
// frames before anything is said); cases well inside each answer, which was
// all there was, let every one of the lines move a long way unseen.
func TestLinkReportNamesWhichEndLostTheFrames(t *testing.T) {
	// The reply direction is healthy throughout: four sent, four decoded.
	replies := logLines(4, sentOne)
	answers := []string{"RECEIVER:", "PATH:", "UNKNOWN:", "UNCLEAR:"}
	// two of eight decoded, the better of them at this SNR
	twoOfEightAt := func(best string) string {
		return logLines(2, received) + quality("5.5", "4/4") + "\n" + quality(best, "4/4") + "\n"
	}
	for _, c := range []struct {
		name string
		sent string   // the sending station's keyups; empty for eight frames in four
		rx   string   // what the receiving station logged of the frames sent to it
		want []string // the lines the report must hold; of answers and VERDICT, only those named here
	}{
		{"strong frames, few of them: the receiver", "",
			logLines(2, received) + quality("15.0", "4/4") + "\n" + quality("13.5", "4/4") + "\n",
			[]string{"sent   8  decoded   2 (25%)  payload-failed  0  SNR best 15.0 median 13.5", "RECEIVER:", "VERDICT:"}},
		{"weak frames: the path", "",
			logLines(2, received) + quality("5.5", "4/4") + "\n" + quality("7.0", "2/4") + "\n",
			[]string{"sent   8  decoded   2 (25%)  payload-failed  1  SNR best 7.0 median 5.5", "PATH:", "VERDICT:"}},
		{"nothing decoded at all: the logs cannot say", "",
			"",
			[]string{"sent   8  decoded   0 (0%)  payload-failed  0  SNR best none median none", "UNKNOWN:", "VERDICT:"}},
		{"a direction that delivered: no verdict", "",
			logLines(7, received) + logLines(7, quality("15.0", "4/4")),
			[]string{"sent   8  decoded   7 (87%)"}},

		// Under 30% delivered is a degraded direction; 30% is not.
		{"29 of 100 decoded", logLines(50, sentTwo),
			logLines(29, received) + logLines(29, quality("15.0", "4/4")),
			[]string{"sent 100  decoded  29 (29%)", "RECEIVER:", "VERDICT:"}},
		{"30 of 100 decoded", logLines(50, sentTwo),
			logLines(30, received) + logLines(30, quality("15.0", "4/4")),
			[]string{"sent 100  decoded  30 (30%)"}},

		// A best frame under 9 dB is the path, one of 12 dB or more the
		// receiver, and between them the report says it cannot tell.
		{"best frame 8.9 dB", "", twoOfEightAt("8.9"), []string{"SNR best 8.9 ", "PATH:", "VERDICT:"}},
		{"best frame 9.0 dB", "", twoOfEightAt("9.0"), []string{"SNR best 9.0 ", "UNCLEAR:", "VERDICT:"}},
		{"best frame 11.9 dB", "", twoOfEightAt("11.9"), []string{"SNR best 11.9 ", "UNCLEAR:", "VERDICT:"}},
		{"best frame 12.0 dB", "", twoOfEightAt("12.0"), []string{"SNR best 12.0 ", "RECEIVER:", "VERDICT:"}},

		// Two frames are too few to call a direction on; three are not.
		{"two frames sent, none decoded", logLines(1, sentTwo), "",
			[]string{"sent   2  decoded   0 (0%)"}},
		{"three frames sent, none decoded", logLines(3, sentOne), "",
			[]string{"sent   3  decoded   0 (0%)", "UNKNOWN:", "VERDICT:"}},
	} {
		sent := c.sent
		if sent == "" {
			sent = logLines(4, sentTwo)
		}
		out := linkReport(t, sent+logLines(4, received), c.rx+replies)
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: the report does not say %q:\n%s", c.name, w, out)
			}
		}
		for _, n := range append(answers, "VERDICT:") {
			if !slices.Contains(c.want, n) && strings.Contains(out, n) {
				t.Errorf("%s: the report says %q:\n%s", c.name, n, out)
			}
		}
		if !strings.Contains(out, "receiver -> sender (reply) sent   4  decoded   4 (100%)") {
			t.Errorf("%s: the healthy reply direction is not reported as four of four:\n%s", c.name, out)
		}
	}
}
