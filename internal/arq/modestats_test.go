package arq

import (
	"math"
	"reflect"
	"testing"
)

// The ladder's memory, which it has never had: the counters driving the
// controller are cleared on every step, so a rung that failed badly a moment
// ago is re-probed as though it never had. Minstrel's retry chain — the shape
// the prior-art review recommends — is built on a per-rate success
// probability, so this is the groundwork for it.
//
// Nothing chooses a rung from this table yet. What these tests fix is what it
// must *mean*, because a statistic that is subtly wrong is worse than none:
// the controller would act on it confidently.
func TestTheLadderRemembersWhatEachRungDid(t *testing.T) {
	t.Run("a rung never tried is distinguishable from one that failed", func(t *testing.T) {
		r := newRater(testLadder())
		r.note("QPSK-1/2", 4, 0) // tried, hopeless

		rec := r.record()
		if s, ok := rec["QPSK-1/2"]; !ok || s.groups == 0 {
			t.Fatal("a rung that was tried and failed has no record of being tried")
		} else if s.prob != 0 {
			t.Errorf("four of four lost reads as prob %v", s.prob)
		}
		if _, ok := rec["QAM64-3/4"]; ok {
			t.Error("a rung that was never transmitted at has a record; a " +
				"controller cannot then tell 'unmeasured' from 'measured bad', " +
				"and will avoid a rung it has simply not tried yet")
		}
	})

	t.Run("the estimate follows the path without chasing one bad group", func(t *testing.T) {
		r := newRater(testLadder())
		for i := 0; i < 20; i++ {
			r.note("QAM16-1/2", 4, 4) // a long clean run
		}
		clean := r.record()["QAM16-1/2"].prob
		if clean < 0.99 {
			t.Fatalf("twenty clean groups left the estimate at %v", clean)
		}

		// One bad group must dent it, not erase it: at Minstrel's weight a
		// single total loss takes a quarter off.
		r.note("QAM16-1/2", 4, 0)
		afterOne := r.record()["QAM16-1/2"].prob
		if afterOne > clean*0.8 || afterOne < clean*0.7 {
			t.Errorf("one lost group moved a settled estimate from %v to %v; "+
				"expected about a quarter off", clean, afterOne)
		}

		// A run of them must carry it down, or the controller can never
		// follow a path that has genuinely got worse.
		for i := 0; i < 20; i++ {
			r.note("QAM16-1/2", 4, 0)
		}
		if got := r.record()["QAM16-1/2"].prob; got > 0.01 {
			t.Errorf("twenty-one lost groups left the estimate at %v", got)
		}
	})

	t.Run("the outcome is credited to the rung it was measured at", func(t *testing.T) {
		// observe both folds in the statistic and may step the ladder. Doing
		// those in the wrong order attributes the result to the rung the
		// controller just moved to, which is the one rung it says nothing
		// about.
		st := testLadder() // starts at QAM16-1/2
		r := newRater(st)
		log := quietLog()

		start := st.TxMode()
		for i := 0; i < 4; i++ {
			r.observe(log, 4, 0) // total loss: this will step down
		}
		if st.TxMode() == start {
			t.Fatal("four failed groups did not move the ladder, so this proves nothing")
		}
		rec := r.record()
		if s, ok := rec[start]; !ok {
			t.Errorf("the failures were measured at %s and it has no record", start)
		} else if s.prob != 0 {
			t.Errorf("%s lost every frame and reads as prob %v", start, s.prob)
		}
	})

	t.Run("what was learnt on one path does not follow us to another", func(t *testing.T) {
		r := newRater(testLadder())
		r.note("QPSK-1/2", 4, 4)
		if len(r.record()) == 0 {
			t.Fatal("nothing was recorded to forget")
		}
		r.forget()
		if n := len(r.record()); n != 0 {
			t.Errorf("%d rungs survived the session; the next peer would be "+
				"judged on somebody else's radio", n)
		}
	})
}

// The session's parting line about the rungs has to have the same shape every
// time. Ranging a map gives a different order on every call, which would make
// two sessions impossible to compare by eye and the log unreadable exactly
// when somebody is grepping it under pressure.
func TestTheRungReportIsOrderedTheSameWayEveryTime(t *testing.T) {
	rungs := map[string]modeStat{
		"QAM64-3/4": {prob: 0.10, groups: 2},
		"BPSK-1/2":  {prob: 1.00, groups: 9},
		"QPSK-1/2":  {prob: 0.75, groups: 4},
	}
	want := []any{
		"BPSK-1/2", "1.00/9",
		"QAM64-3/4", "0.10/2",
		"QPSK-1/2", "0.75/4",
	}
	for i := 0; i < 20; i++ { // map order varies per range, so repeat
		got := rungFields(rungs)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("attempt %d rendered %v, want %v", i, got, want)
		}
	}
}

// The estimate is a probability, and a caller may reasonably assume that.
func TestTheRungEstimateStaysAProbability(t *testing.T) {
	r := newRater(testLadder())
	for _, c := range []struct{ sent, ok int }{{4, 4}, {4, 0}, {1, 1}, {8, 3}, {4, 4}} {
		r.note("QPSK-3/4", c.sent, c.ok)
		p := r.record()["QPSK-3/4"].prob
		if p < 0 || p > 1 || math.IsNaN(p) {
			t.Fatalf("after %d of %d the estimate is %v", c.ok, c.sent, p)
		}
	}
	// Nonsense in must not corrupt what is there.
	before := r.record()["QPSK-3/4"]
	r.note("QPSK-3/4", 0, 0)
	r.note("", 4, 4)
	if after := r.record()["QPSK-3/4"]; after != before {
		t.Errorf("an empty observation changed the record from %+v to %+v", before, after)
	}
}
