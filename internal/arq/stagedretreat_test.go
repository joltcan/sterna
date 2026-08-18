package arq

import (
	"log/slog"
	"testing"
)

// A group that draws silence retreats to the best rung this session has
// measured, instead of visiting every rung in between. The prior-art review
// recommended Minstrel's shape — jump to the best-probability rate, do not
// walk — and the per-rung statistics that make it possible now exist. Every
// attempt during a failing group costs airtime at exactly the moment the
// link can least afford it, and the rungs between the ceiling and the
// known-good one are the ones the session has evidence against.
//
// The cold-start case is pinned just as hard as the jump: with no usable
// statistics the behaviour must be the old one-rung walk, byte for byte,
// because discovery is how the statistics get made in the first place.
func TestSilenceRetreatsToTheMeasuredRungNotThroughEveryRungBetween(t *testing.T) {
	st := &fakeStepper{
		ladder: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM64-3/4"},
		idx:    4, ceil: 4,
	}
	r := newRater(st)
	log := quietLog()

	// The session has measured QPSK-3/4 as solid and QAM16-1/2 as hopeless —
	// the shape a session has after its first descent and recovery.
	r.note("QPSK-3/4", 8, 8)
	r.note("QAM16-1/2", 4, 0)

	// Enumeration is a one-time cost and moves the ladder up and down while
	// counting nothing that matters; warm it first so the assertion below
	// measures the retreat itself.
	r.ladderNames()
	d0, u0 := st.downs, st.ups

	descend(r, log)
	if got := st.TxMode(); got != "QPSK-3/4" {
		t.Fatalf("a silent group from QAM64-3/4 retreated to %s; the session "+
			"holds proof that QPSK-3/4 works and QAM16-1/2 does not, so the "+
			"retreat should land on QPSK-3/4 in one move", got)
	}
	if st.downs-d0 != 2 || st.ups-u0 != 0 {
		t.Errorf("the retreat cost %d down and %d up steps for a two-rung "+
			"descent; the rungs between are not transmitted at, and the walk "+
			"should be exactly the distance", st.downs-d0, st.ups-u0)
	}
}

// With nothing measured, the old behaviour survives untouched: one rung per
// silence. Discovery is not an optimisation target.
func TestColdStartStillWalksOneRungAtATime(t *testing.T) {
	st := testLadder() // QAM16-1/2 ceiling, nothing in seen
	r := newRater(st)
	log := quietLog()

	descend(r, log)
	if st.TxMode() != "QPSK-3/4" || st.downs != 1 {
		t.Fatalf("first descent of a cold session moved to %s in %d steps; "+
			"want exactly one rung down", st.TxMode(), st.downs)
	}
	descend(r, log)
	if st.TxMode() != "QPSK-1/2" || st.downs != 2 {
		t.Fatalf("second descent moved to %s (downs=%d); want the walk to "+
			"continue one rung at a time", st.TxMode(), st.downs)
	}
}

func TestAHalfWorkingRungIsNotARetreatTarget(t *testing.T) {
	st := &fakeStepper{
		ladder: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM64-3/4"},
		idx:    4, ceil: 4,
	}
	r := newRater(st)
	log := quietLog()

	r.note("QPSK-3/4", 8, 5) // 62 %: under the crossover, not a safe harbour

	descend(r, log)
	if got := st.TxMode(); got != "QAM16-1/2" {
		t.Fatalf("a silent group retreated to %s past a 62%%-reliable rung; "+
			"want the one-rung walk (to QAM16-1/2), because 62%% is not a "+
			"harbour", got)
	}
}

// The retreat only ever goes down. A rung above the current one may have a
// perfect record, but a group that just drew silence has no business climbing
// toward it — that is the probe path's job, on a healthy link, with fresh
// evidence.
func TestTheRetreatNeverClimbs(t *testing.T) {
	st := &fakeStepper{
		ladder: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM64-3/4"},
		idx:    1, ceil: 4, // sitting low
	}
	r := newRater(st)
	log := quietLog()

	r.note("QAM16-1/2", 8, 8) // a perfect record, above us

	descend(r, log)
	if got := st.TxMode(); got != "BPSK-1/2" {
		t.Fatalf("a silent group at QPSK-1/2 moved to %s; silence must never "+
			"move the ladder upward, however good the record above looks", got)
	}
}

// The enumeration that makes jumps possible restores the rung it walked from,
// because it runs on the live transmit ladder.
func TestLadderEnumerationLeavesTheRungAlone(t *testing.T) {
	st := &fakeStepper{
		ladder: []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2"},
		idx:    1, ceil: 2,
	}
	r := newRater(st)

	names := r.ladderNames()
	if len(names) != 3 || names[0] != "BPSK-1/2" || names[2] != "QAM16-1/2" {
		t.Fatalf("ladder enumerated as %v", names)
	}
	if st.TxMode() != "QPSK-1/2" {
		t.Fatalf("enumeration moved the rung to %s", st.TxMode())
	}
}

// A single unanswered transmission must not move the ladder off a rung that
// has been carrying data.
//
// This is the bug a live Winlink session exposed on 2026-08-18. B2F is a
// turn-taking protocol: it sends 13-, 25-, 76-byte frames with an
// application turnaround between them, and an ack that misses its window
// there is a statement about the traffic, not the channel. Descending on one
// miss took that session from QAM16-3/4 to BPSK-1/2 in four steps, whereupon
// it completed at 1.00 first-try success on every rung it touched — on a path
// benchmarked at 210 B/s minutes earlier. 802.11's ARF and AARF require two
// consecutive failures for precisely this reason.
func TestOneUnansweredTransmissionDoesNotMoveAProvenRung(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	start := st.TxMode()
	r.note(start, 12, 12) // this rung has been carrying data

	r.silence(log)
	if st.TxMode() != start || st.downs != 0 {
		t.Fatalf("a single missed ack moved a proven rung %s -> %s (%d downs); "+
			"one miss against a rung that works is the traffic, not the path",
			start, st.TxMode(), st.downs)
	}
	r.silence(log)
	if st.TxMode() == start {
		t.Errorf("two consecutive misses left the ladder at %s; the second "+
			"miss is the one that means something", st.TxMode())
	}
}

// The patience is earned, not free. A rung with no record — a session's first
// transmissions, or a rung the channel has never accepted — moves on the
// first silence, because there is nothing to defend and hesitating is what
// kills a link that genuinely cannot reach the far end. A 3 dB link in the
// simulator proved this the hard way: with unconditional patience the
// answerer stepped down too slowly for its own acknowledgements to survive,
// and the sender gave up.
func TestAnUnprovenRungGetsNoPatience(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	start := st.TxMode() // nothing noted: no record at all
	r.silence(log)
	if st.TxMode() == start {
		t.Errorf("an unproven rung held at %s after a missed ack; a rung that "+
			"has never worked has earned no benefit of the doubt", start)
	}
}

// A rung whose record is bad gets no patience either — a 20%%-reliable rung is
// not something to defend.
func TestAFailingRungGetsNoPatience(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	start := st.TxMode()
	r.note(start, 10, 2) // 20%: measured, and measured bad

	r.silence(log)
	if st.TxMode() == start {
		t.Errorf("a 20%%-reliable rung held at %s after a missed ack", start)
	}
}

// Any reply clears the run, so isolated misses spread across a long session
// never accumulate into a descent the channel did not ask for.
func TestAReplyClearsTheRunOfSilence(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	start := st.TxMode()
	r.note(start, 12, 12) // proven, so it has two strikes to spend

	r.silence(log)       // one miss
	r.observe(log, 4, 4) // the far end answers
	r.silence(log)       // an isolated miss much later
	if st.TxMode() != start {
		t.Errorf("ladder moved to %s after two misses separated by a good "+
			"group; only consecutive silence counts", st.TxMode())
	}
}

// descend performs one full descent event: the consecutive unanswered
// transmissions it takes to convince rate control the path has actually
// changed. Tests that mean "the channel went away" say descend; tests that
// mean "one ack missed its window" say silence once.
func descend(r *rater, log *slog.Logger) {
	before := r.st.TxMode()
	for i := 0; i < silenceBeforeStepDown; i++ {
		r.silence(log)
		if r.st.TxMode() != before {
			return // one descent is what the caller asked for
		}
	}
}
