package arq

import (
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

	r.silence(log)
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

	r.silence(log)
	if st.TxMode() != "QPSK-3/4" || st.downs != 1 {
		t.Fatalf("first silence of a cold session moved to %s in %d steps; "+
			"want exactly one rung down", st.TxMode(), st.downs)
	}
	r.silence(log)
	if st.TxMode() != "QPSK-1/2" || st.downs != 2 {
		t.Fatalf("second silence moved to %s (downs=%d); want the walk to "+
			"continue one rung at a time", st.TxMode(), st.downs)
	}
}

// A rung that only half-works is not a retreat target. The retreat happens
// when the link is already failing, and trading a known problem for a
// suspected one is how a session dies at a plausible-looking rung.
func TestAHalfWorkingRungIsNotARetreatTarget(t *testing.T) {
	st := &fakeStepper{
		ladder: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM64-3/4"},
		idx:    4, ceil: 4,
	}
	r := newRater(st)
	log := quietLog()

	r.note("QPSK-3/4", 8, 5) // 62 %: under the crossover, not a safe harbour

	r.silence(log)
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

	r.silence(log)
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
