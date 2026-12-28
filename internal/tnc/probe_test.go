package tnc

import (
	"bufio"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/phy"
)

// probeResult builds the event the link layer emits after a completed probe.
// Everything in it is either a range-checked number or a token from a closed
// set — which is the property the tests below are about.
func probeResult(peer string) arq.Event {
	return arq.Event{
		Kind: arq.EventProbeResult,
		Peer: peer,
		Probe: &arq.ProbeResult{
			M: probe.Measurement{
				CarLo: 8, CarHi: 57, ModeBits: 1,
				SNRdB: 21.4, Blocks: phy.BlockStatus{},
			},
			V:       path.VerdictGroupDelay,
			Profile: "dataport",
			Suggest: "anyradio",
		},
	}
}

// The result line, in the shape §9.2 specifies: verb-prefixed so a client that
// does not know the word drops it instead of desynchronising, and the SNR is
// the wideband figure because that is what SN means everywhere else in this
// dialect.
func TestProbeResultIsRenderedAsTokens(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	// One command first, so the server has stored this connection before an
	// unsolicited line is written to it: a notification rendered before the
	// client is registered is dropped, and the test would then be reading the
	// periodic BUFFER line instead.
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	sess.emit(probeResult("SM0XYZ"))
	// 21.4 in-band minus the 50-carrier profile's 10.10 dB gap.
	expect(t, r, "PROBE RESULT SM0XYZ DATAPORT BPSK-1/2 11.3 GROUPDELAY ANYRADIO")
	// DONE comes from the same goroutine as RESULT so the two cannot cross: a
	// client reading DONE as its terminator would otherwise be able to see it
	// first and drop the result.
	expect(t, r, "PROBE DONE SM0XYZ")
}

// A profile this station has no name for is reported as absent rather than
// named from the air, and the line keeps its field count so a client splitting
// on whitespace does not read the verdict as the mode.
func TestAnUnknownProfileIsReportedAsAbsent(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	ev := probeResult("SM0XYZ")
	ev.Probe.Profile, ev.Probe.Suggest = "", ""
	sess.emit(ev)
	line := readLine(t, r)
	if got := len(strings.Fields(line)); got != 8 {
		t.Fatalf("%q has %d fields; a hole would re-split the line at the client", line, got)
	}
	if !strings.Contains(line, " - ") || !strings.HasSuffix(line, "-") {
		t.Fatalf("%q; an unnameable profile must be reported as -", line)
	}
}

// The rule this whole path exists for. What reaches this socket is written to
// it raw, and a probe result is assembled from octets an unauthenticated
// stranger transmitted. Every token on the line must therefore come from a
// closed set: this test spells the sets out, so a future field that echoes
// something from the air fails here rather than at a client's parser.
func TestNothingOnTheProbeLineCameOffTheAir(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	// A hostile far station: every string it could hope to influence is set to
	// something that would break a line-delimited protocol if it were echoed.
	ev := probeResult("SM0XYZ")
	ev.Probe.M.ModeBits, ev.Probe.M.Rate34 = 6, true
	sess.emit(ev)

	line := readLine(t, r)
	fields := strings.Fields(line)
	if len(fields) != 8 {
		t.Fatalf("%q has %d fields, want 8", line, len(fields))
	}
	modes := map[string]bool{
		"BPSK-1/2": true, "QPSK-1/2": true, "QPSK-3/4": true,
		"QAM16-1/2": true, "QAM16-3/4": true, "QAM64-1/2": true,
		"QAM64-3/4": true, "QAM256-3/4": true, "-": true,
	}
	if !modes[fields[4]] {
		t.Errorf("mode field %q is not one of the compiled-in mode names", fields[4])
	}
	verdicts := map[string]bool{
		"NONE": true, "ROLLOFF": true, "GROUPDELAY": true,
		"DISTORTION": true, "WEAK": true,
	}
	if !verdicts[fields[6]] {
		t.Errorf("verdict field %q is not one of the compiled-in verdicts", fields[6])
	}
	profiles := map[string]bool{"DATAPORT": true, "ANYRADIO": true, "DATAPORT-WIDE": true, "-": true}
	if !profiles[fields[3]] || !profiles[fields[7]] {
		t.Errorf("profile fields %q and %q are not names from this station's own catalogue",
			fields[3], fields[7])
	}
	expect(t, r, "PROBE DONE SM0XYZ")
}

// PROBE transmits, so it answers OK immediately and delivers later — the
// CONNECT and CQFRAME shape, since the dialect has no request/response with a
// deferred structured answer.
func TestProbeAnswersImmediatelyAndAsksTheLinkLayer(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBE sm0xyz")
	expect(t, r, "OK")
	expect(t, r, "PROBE PENDING SM0XYZ")
	waitFor(t, func() bool {
		probes, _, _ := sess.probeSnapshot()
		return len(probes) == 1 && probes[0] == "SM0XYZ"
	}, "the link layer to be asked to probe SM0XYZ")
}

// An unanswered probe is reported as unanswered, and the doc says plainly that
// this is indistinguishable from the far station running another profile or
// being over its own budget.
func TestAnUnansweredProbeIsReportedAsFailed(t *testing.T) {
	sess := newFakeSession()
	sess.probeErr = errNoAnswer{}
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBE W1AW")
	expect(t, r, "OK")
	expect(t, r, "PROBE PENDING W1AW")
	expect(t, r, "PROBE FAILED W1AW NOANSWER")
}

type errNoAnswer struct{}

func (errNoAnswer) Error() string { return "nobody answered" }

// A probe is a transmission by this station, so the monitor interlock refuses
// it on the same terms as a call — and nothing reaches the link layer.
func TestProbeIsRefusedInMonitorMode(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBE W1AW")
	expect(t, r, "WRONG")
	if probes, _, _ := sess.probeSnapshot(); len(probes) != 0 {
		t.Fatalf("a monitor-only station asked the link layer to probe %v", probes)
	}
}

// R1 at the socket, and the callsign hygiene the dialect needs: a probe names
// one station, and a token with whitespace or control characters in it never
// reaches the air.
func TestProbeRefusesWhatIsNotOneStation(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	for _, bad := range []string{"PROBE", "PROBE CQ", "PROBE ALL", "PROBE W1AW EXTRA"} {
		send(t, c, bad)
		expect(t, r, "WRONG")
	}
	if probes, _, _ := sess.probeSnapshot(); len(probes) != 0 {
		t.Fatalf("refused commands still reached the link layer: %v", probes)
	}
}

// PROBERESPOND ON authorises unattended transmission to anyone who learns the
// callsign, so unlike LISTEN it takes the exact word. A typo must not be what
// keys a transmitter.
func TestProbeRespondRequiresTheExactWord(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBERESPOND ON")
	expect(t, r, "OK")
	send(t, c, "PROBERESPOND OFF")
	expect(t, r, "OK")
	for _, bad := range []string{"PROBERESPOND", "PROBERESPOND YES", "PROBERESPOND 1", "PROBERESPOND ONN"} {
		send(t, c, bad)
		expect(t, r, "WRONG")
	}
	_, states, _ := sess.probeSnapshot()
	if len(states) != 2 || !states[0] || states[1] {
		t.Fatalf("answering was set to %v; want exactly one ON and one OFF", states)
	}
}

// A monitor-only station cannot answer probes, because answering is
// transmitting.
func TestProbeRespondOnIsRefusedInMonitorMode(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBERESPOND ON")
	expect(t, r, "WRONG")
	if _, states, _ := sess.probeSnapshot(); len(states) != 0 {
		t.Fatalf("a monitor-only station changed its answering state to %v", states)
	}
}

// The budget is refused rather than clamped outside what the limiter enforces:
// a client told OK after asking for one answer per second would believe a limit
// that is not in force.
func TestProbeBudgetIsValidated(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PROBEBUDGET 120")
	expect(t, r, "OK")
	for _, bad := range []string{"PROBEBUDGET", "PROBEBUDGET soon", "PROBEBUDGET 1", "PROBEBUDGET -60", "PROBEBUDGET 999999"} {
		send(t, c, bad)
		expect(t, r, "WRONG")
	}
	_, _, budgets := sess.probeSnapshot()
	if len(budgets) != 1 || budgets[0] != 2*time.Minute {
		t.Fatalf("budgets set: %v; want exactly one of 2m", budgets)
	}
}

// A figure too large to be a Duration is refused, not wrapped. Multiplied by
// a second before the range check, 18446744084 became 10.29 s and 10 + 2^55
// became exactly the 10 s floor: a client asking for "practically never" was
// told OK and given the most permissive interval there is.
func TestProbeBudgetDoesNotWrap(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	for _, huge := range []string{"86401", "9223372037", "18446744084", "36028797018963978"} {
		send(t, c, "PROBEBUDGET "+huge)
		expect(t, r, "WRONG")
	}
	// The ends of the range still answer OK.
	send(t, c, "PROBEBUDGET 10")
	expect(t, r, "OK")
	send(t, c, "PROBEBUDGET 86400")
	expect(t, r, "OK")
	if _, _, budgets := sess.probeSnapshot(); len(budgets) != 2 ||
		budgets[0] != probe.MinBudget || budgets[1] != probe.MaxBudget {
		t.Fatalf("budgets set: %v; want exactly the two ends of the range", budgets)
	}
}

// Probe answering lasts as long as the client that switched it on. hostGone
// already gave back listening and the callsign; it did not give back this,
// so a client that sent PROBERESPOND ON and PROBEBUDGET 10 and then crashed
// left the station answering anyone, unattended, at the 10 s floor, until it
// was restarted. ON is the operator's authorisation to transmit that way, and
// a client that has gone cannot be the one still giving it.
func TestProbeAnsweringRevertsWhenTheClientGoes(t *testing.T) {
	for _, operator := range []struct {
		answer bool
		budget time.Duration
	}{
		{false, 0}, // the defaults: off, and probe.DefaultBudget
		{true, 5 * time.Minute},
	} {
		sess := newFakeSession()
		port := startServer(t, sess, func(cfg *Config) {
			cfg.AnswerProbes, cfg.ProbeBudget = operator.answer, operator.budget
		}, nil)
		c, r := dialCmd(t, port)
		send(t, c, "PROBERESPOND ON")
		expect(t, r, "OK")
		send(t, c, "PROBEBUDGET 10")
		expect(t, r, "OK")
		c.Close()

		wantBudget := operator.budget
		if wantBudget == 0 {
			wantBudget = probe.DefaultBudget
		}
		waitFor(t, func() bool {
			_, answering, budgets := sess.probeSnapshot()
			return len(answering) == 2 && len(budgets) == 2
		}, "the probe settings to be restored")
		_, answering, budgets := sess.probeSnapshot()
		if answering[1] != operator.answer || budgets[1] != wantBudget {
			t.Errorf("operator chose answering=%v budget=%s; after the client left: answering=%v budget=%s",
				operator.answer, wantBudget, answering[1], budgets[1])
		}
	}
}

// The budget alone is a client's change too. The test above always sends
// PROBERESPOND first, which marks the settings as the client's by itself, so
// a client that only lowered the budget on a station whose operator had
// answering on left its 10 s floor in force after it had gone.
func TestAProbeBudgetAloneRevertsWhenTheClientGoes(t *testing.T) {
	sess := newFakeSession()
	port := startServer(t, sess, func(cfg *Config) {
		cfg.AnswerProbes, cfg.ProbeBudget = true, 5*time.Minute
	}, nil)
	c, r := dialCmd(t, port)
	send(t, c, "PROBEBUDGET 10")
	expect(t, r, "OK")
	c.Close()

	waitFor(t, func() bool {
		_, _, budgets := sess.probeSnapshot()
		return len(budgets) == 2
	}, "the probe budget to be restored")
	if _, answering, budgets := sess.probeSnapshot(); budgets[1] != 5*time.Minute ||
		len(answering) != 1 || !answering[0] {
		t.Errorf("operator chose answering=true budget=5m; after the client left: answering=%v budgets=%v",
			answering, budgets)
	}
}

// A client that never touched probe answering leaves it alone when it goes:
// there is nothing of its to give back.
func TestProbeAnsweringIsLeftAloneByAClientThatNeverChangedIt(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "LISTEN ON")
	expect(t, r, "OK")
	c.Close()
	waitFor(t, func() bool {
		listens, _, _ := sess.snapshot()
		return len(listens) == 2
	}, "hostGone to run")
	if _, answering, budgets := sess.probeSnapshot(); len(answering) != 0 || len(budgets) != 0 {
		t.Errorf("hostGone changed probe answering it had no reason to: %v %v", answering, budgets)
	}
}

func readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\r')
	if err != nil {
		t.Fatalf("reading a reply: %v", err)
	}
	return strings.TrimSuffix(line, "\r")
}

// waitFor polls rather than sleeping for a guess.
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A client's callsign lasts as long as the client. Listening was already
// released when a command client vanished; the identity was not, so the next
// client to say LISTEN ON without setting MYCALL would have the station
// answering under a previous client's callsign — one the operator never
// configured, on a field that is a licence obligation.
//
// Found on the bench the expensive way: a Winlink client set its own callsign
// on a station configured as TESTQS, and long after that client was gone the
// station was still answering to the client's callsign while calls to TESTQS
// went unheard. An hour of "the link is broken" that was nothing of the kind.
func TestTheStationTakesItsOwnNameBackWhenTheClientGoes(t *testing.T) {
	sess := newFakeSession()
	port := startWithMyCall(t, sess, "TESTQS")

	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SMZ12MC")
	expect(t, r, "OK")
	if got := sess.callsign(); got != "SMZ12MC" {
		t.Fatalf("after MYCALL the station answers as %q, want the client's callsign", got)
	}

	// The client goes away without tidying up, which is the normal case.
	c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for sess.callsign() != "TESTQS" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := sess.callsign(); got != "TESTQS" {
		t.Fatalf("the station still answers as %q after its client vanished; "+
			"identity belongs to the operator's configuration, not to whoever "+
			"connected last", got)
	}
}
