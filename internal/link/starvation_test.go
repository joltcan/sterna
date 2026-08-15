package link

import (
	"strings"
	"testing"
	"time"
)

// What the starvation guard must get right, in both directions.
//
// It exists because a real-time simulation run under a parallel tree can fail
// for reasons that have nothing to do with the protocol, and a suite that
// reports those as protocol failures teaches people to re-run it until it
// passes. But a guard that voids too eagerly is worse than none at all: it
// turns every genuine regression into a skip, silently, and the suite goes on
// looking green. So the case that matters most here is the last one — a
// failure on a healthy machine must survive.
//
// Tested through the pure decision rather than by loading the machine,
// because starvation cannot be reproduced on demand: the same 3x CPU load
// that broke the answerer test at 241 s let it pass at 21 s on the next
// attempt.
func TestTheStarvationGuardVoidsOnlyWhatTheMachineCaused(t *testing.T) {
	// A run that failed on a machine doing nothing else: quiet counters,
	// punctual wakeups, and a modem well inside its decode budget.
	healthy := transferResult{
		snrDB: 3, adapt: true, startMode: "QAM64-3/4", finalMode: "QPSK-1/2",
		bytes: 1024, elapsed: 240 * time.Second, failure: "delivered 256 of 1024 bytes",
	}
	fast := decodeBudget() / 4

	for _, c := range []struct {
		name   string
		mutate func(*transferResult)
		decode time.Duration
		want   string // a distinctive word from the expected reason, "" for none
	}{
		{"a clean failure is the link's own", nil, fast, ""},
		{"one dropped chunk is enough",
			func(r *transferResult) { r.overruns = 1 }, fast, "capture chunks"},
		{"late mixer ticks over budget",
			func(r *transferResult) { r.lateTicks = lateTickBudget + 1 }, fast, "mixer ticks"},
		{"late ticks exactly at budget are tolerated",
			func(r *transferResult) { r.lateTicks = lateTickBudget }, fast, ""},
		{"wakeups late for a quarter of the run",
			func(r *transferResult) { r.stall = 61 * time.Second }, fast, "wakeups"},
		{"ordinary scheduling jitter is not starvation",
			func(r *transferResult) { r.stall = 5 * time.Second }, fast, ""},
		{"a modem that can no longer keep up",
			nil, decodeBudget() + time.Millisecond, "demodulate"},
		{"a modem exactly at its budget still counts",
			nil, decodeBudget(), ""},
		{"an unmeasured decode never voids", nil, 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := healthy
			if c.mutate != nil {
				c.mutate(&r)
			}
			got := starvationReason(r, c.decode)
			switch {
			case c.want == "" && got != "":
				t.Errorf("voided a failure the machine did not cause: %s", got)
			case c.want != "" && !strings.Contains(got, c.want):
				t.Errorf("reason was %q, which does not mention %q", got, c.want)
			}
		})
	}
}

// A completed run is never voided, whatever the counters say. Starvation
// makes a transfer slow, and slow is not wrong: if all the bytes arrived
// byte-exact, the link did its job and the measurement stands. Only the
// verdicts drawn from timing — goodput, deadlines — are suspect, and those
// are the caller's to judge.
func TestAStarvedRunThatFinishedIsStillAResult(t *testing.T) {
	r := transferResult{
		completed: true, bytes: 1024, elapsed: 240 * time.Second,
		finalMode: "QPSK-1/2", overruns: 9, lateTicks: 10 * lateTickBudget,
		stall: 200 * time.Second,
	}
	voidIfStarved(t, r) // must not skip, and must not measure the machine
}
