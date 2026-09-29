package arq

import (
	"math"
	"testing"
)

// Once a group's frames can go at different rungs, each frame's outcome has to
// be credited to the rung it went at. The ladder's counters describe the
// current rung and nothing else; a poll answered one rung down counted there
// would let a rung the path cannot carry earn the clean run that probes above
// it.

func ladder8At(mode string) *fakeStepper {
	i := rungIndex(mode)
	return &fakeStepper{ladder: ladderNames8, idx: i, ceil: rungIndex(rungTop)}
}

func TestAPollAnsweredOneRungDownIsNotASuccessOfTheRungAbove(t *testing.T) {
	st := ladder8At(rungTop)
	r := newRater(st)
	r.observeGroup(quietLog(), rungTop, map[string]tally{
		rungTop:  {sent: 3, ok: 1},
		rungDown: {sent: 1, ok: 1},
	})

	if r.sent != 3 || r.ok != 1 || r.clean != 0 {
		t.Errorf("the ladder counted sent=%d ok=%d clean=%d; want 3, 1, 0 — the "+
			"lowered poll is not a frame of the current rung", r.sent, r.ok, r.clean)
	}
	if s := r.seen[rungDown]; s.groups != 1 || s.prob != 1 {
		t.Errorf("the rung below recorded %+v; want the poll's success in its own record", s)
	}
	if s := r.seen[rungTop]; s.groups != 1 || math.Abs(s.prob-1.0/3) > 1e-9 {
		t.Errorf("the current rung recorded %+v; want one group at 1 of 3", s)
	}
	if r.earned[rungTop] != 0 || r.earned[rungDown] != 1 {
		t.Errorf("earned runs are %v; want the loss to end the current rung's and the "+
			"poll to start the lower one's", r.earned)
	}
}

// Frames that never went at the current rung never move the ladder, however
// clean they are: no probe is earned from below.
func TestFramesBelowTheCurrentRungNeverMoveTheLadder(t *testing.T) {
	st := ladder8At(rungDown) // under a QAM16-3/4 ceiling, so a probe is possible
	r := newRater(st)
	for i := 0; i < 20; i++ {
		r.observeGroup(quietLog(), rungDown, map[string]tally{"QPSK-3/4": {sent: 4, ok: 4}})
	}
	if st.ups != 0 || st.downs != 0 {
		t.Errorf("80 clean frames one rung down moved the ladder %d up, %d down", st.ups, st.downs)
	}
	if r.sent != 0 || r.clean != 0 {
		t.Errorf("the current rung's counters read sent=%d clean=%d from frames it never carried",
			r.sent, r.clean)
	}
	if _, ok := r.seen[rungDown]; ok {
		t.Error("the current rung has a record made of another rung's frames")
	}
}

// The reply to a group can arrive after the ladder has moved — an answering
// side's step runs inside the wait. The frames are credited to the rung they
// went at, and the counters of the rung now current are left alone.
func TestAGroupCreditedAfterTheLadderMovedLeavesTheNewRungAlone(t *testing.T) {
	st := ladder8At(rungDown)
	r := newRater(st)
	r.observeGroup(quietLog(), rungTop, map[string]tally{rungTop: {sent: 4, ok: 4}})

	if r.sent != 0 || r.clean != 0 {
		t.Errorf("a group sent at %s was counted on %s: sent=%d clean=%d",
			rungTop, rungDown, r.sent, r.clean)
	}
	if s := r.seen[rungTop]; s.groups != 1 || s.prob != 1 {
		t.Errorf("the rung the group went at recorded %+v; want its clean group", s)
	}
}

// A probe that fails under a lowered poll is seen through the reply, as a
// measured failure, not as a silence: back down, and the next probe must earn
// twice the run.
func TestAProbeThatFailsUnderALoweredPollBacksOffByDoubling(t *testing.T) {
	st := ladder8At(rungDown)
	r := newRater(st)
	for i := 0; i < 4; i++ {
		r.observe(quietLog(), 4, 4)
	}
	if st.TxMode() != rungTop || !r.probing {
		t.Fatalf("16 clean frames left the ladder at %s, probing=%v", st.TxMode(), r.probing)
	}
	r.observeGroup(quietLog(), rungTop, map[string]tally{
		rungTop:  {sent: 3, ok: 2},
		rungDown: {sent: 1, ok: 1},
	})
	if st.TxMode() != rungDown || r.probing || r.need != 2*rateProbeAfter {
		t.Errorf("after a failed probe: mode %s, probing=%v, need=%d; want %s, false, %d",
			st.TxMode(), r.probing, r.need, rungDown, 2*rateProbeAfter)
	}
}

// The run is consecutive confirmed frames: one loss at the rung ends it, so
// does a silence after a poll at it, and so does the end of the session.
func TestARungEarnsItsPollsOnlyWithAnUnbrokenRun(t *testing.T) {
	st := ladder8At(rungTop)
	r := newRater(st)
	clean := map[string]tally{rungTop: {sent: 3, ok: 3}}
	build := func() {
		for i := 0; i < 3; i++ {
			r.observeGroup(quietLog(), rungTop, clean)
		}
	}

	r.observeGroup(quietLog(), rungTop, clean)
	r.observeGroup(quietLog(), rungTop, clean)
	if r.proven(rungTop) {
		t.Fatalf("proven after %d frames; the run is %d", r.earned[rungTop], pollAtRungAfter)
	}
	r.observeGroup(quietLog(), rungTop, clean)
	if !r.proven(rungTop) {
		t.Fatalf("not proven after %d clean frames", r.earned[rungTop])
	}

	r.observeGroup(quietLog(), rungTop, map[string]tally{rungTop: {sent: 3, ok: 2}})
	if r.proven(rungTop) || r.earned[rungTop] != 0 {
		t.Errorf("a first-try loss left the run at %d", r.earned[rungTop])
	}

	build()
	r.spoil(rungTop)
	if r.proven(rungTop) {
		t.Error("a poll at the rung that drew no reply left it proven")
	}

	build()
	r.forget()
	if r.proven(rungTop) {
		t.Error("the run outlived the session; it describes one peer")
	}
}
