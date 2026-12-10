package arq

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Where a session's data opens, above a QAM16-3/4 ceiling (rater.begin), and
// how it climbs. Measured on the air 2026-11-14 at a QAM64-3/4 ceiling: one
// direction decoded 0 of 25 QAM64 frames, every session opened there, and each
// unanswered transmission cost 6-24 s from its keyup to its repeat (23-24 s
// for a group of four), one to three per transfer.

// stepLadder is a bare ModeStepper over ladderNames8 with a floor, for the
// rater on its own. floor stands in for -max-transmit, which takes the bottom
// rungs off the ladder a station can reach.
type stepLadder struct{ idx, floor, ceil int }

func (l *stepLadder) TxMode() string { return ladderNames8[l.idx] }
func (l *stepLadder) StepDown() bool {
	if l.idx <= l.floor {
		return false
	}
	l.idx--
	return true
}
func (l *stepLadder) StepUp() bool {
	if l.idx >= l.ceil {
		return false
	}
	l.idx++
	return true
}
func (l *stepLadder) abs() (int, bool) { return l.idx, true }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// openedAt is a rater over a ladder at ceiling, with begin already run.
func openedAt(t *testing.T, ceiling string) (*rater, *stepLadder) {
	t.Helper()
	l := &stepLadder{idx: rungIndex(ceiling), ceil: rungIndex(ceiling)}
	r := newRater(l)
	r.begin(quiet(), l.abs)
	return r, l
}

func TestBeginDoesNothingAtOrBelowTheOpeningRung(t *testing.T) {
	for _, ceiling := range []string{"QAM16-3/4", "QAM16-1/2", "QPSK-1/2"} {
		l := &stepLadder{idx: rungIndex(ceiling), ceil: rungIndex(ceiling)}
		r := newRater(l)
		l.StepDown() // where an earlier session left it
		r.need, r.clean, r.probing = 32, 5, true
		r.begin(quiet(), l.abs)
		if l.idx != rungIndex(ceiling)-1 || r.need != 32 || r.clean != 5 || !r.probing || r.opening {
			t.Errorf("at a %s ceiling begin moved something: rung %s need %d clean %d probing %v opening %v",
				ceiling, l.TxMode(), r.need, r.clean, r.probing, r.opening)
		}
	}
	// And with no absolute index there is no opening at all.
	l := &stepLadder{idx: rungIndex("QAM64-3/4"), ceil: rungIndex("QAM64-3/4")}
	r := newRater(l)
	r.begin(quiet(), nil)
	if l.TxMode() != "QAM64-3/4" || r.opening {
		t.Errorf("with no RungReporter begin moved the ladder to %s (opening %v)", l.TxMode(), r.opening)
	}
}

// A short -max-transmit takes the bottom rungs off the ladder a station can
// reach, at the higher ceiling only. Counted by position, the opening would
// then be QAM64-1/2 or above: the rung that drew the silences.
func TestTheOpeningRungIsAnAbsoluteRung(t *testing.T) {
	for _, c := range []struct {
		floor int
		want  string
	}{
		{0, "QAM16-3/4"},
		{2, "QAM16-3/4"},
		{5, "QAM64-1/2"}, // cannot reach QAM16-3/4: the most robust it can send
	} {
		l := &stepLadder{idx: rungIndex("QAM64-3/4"), floor: c.floor, ceil: rungIndex("QAM64-3/4")}
		r := newRater(l)
		r.begin(quiet(), l.abs)
		if l.TxMode() != c.want {
			t.Errorf("floor %s: opened at %s, want %s", ladderNames8[c.floor], l.TxMode(), c.want)
		}
	}
}

// One clean group earns the next rung while the session is young, and one
// clean group at that rung confirms it and climbs again, to the ceiling.
func TestACleanGroupEarnsTheNextRungWhileOpening(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	if l.TxMode() != "QAM16-3/4" || !r.opening {
		t.Fatalf("opened at %s (opening %v), want QAM16-3/4", l.TxMode(), r.opening)
	}
	r.observe(quiet(), 3, 3)
	if l.TxMode() != "QAM64-1/2" || !r.trial || r.climbedFrom() != "QAM16-3/4" {
		t.Fatalf("after a clean group: %s trial %v from %q; want QAM64-1/2 on trial from QAM16-3/4",
			l.TxMode(), r.trial, r.climbedFrom())
	}
	r.observe(quiet(), 3, 3)
	if l.TxMode() != "QAM64-3/4" || !r.trial || r.climbedFrom() != "QAM64-1/2" {
		t.Fatalf("after a second clean group: %s trial %v from %q; want QAM64-3/4 on trial from QAM64-1/2",
			l.TxMode(), r.trial, r.climbedFrom())
	}
	r.observe(quiet(), 3, 3)
	if l.TxMode() != "QAM64-3/4" || r.trial || r.probing || r.opening || r.need != rateProbeAfter {
		t.Errorf("confirmed at the ceiling: %s trial %v probing %v opening %v need %d",
			l.TxMode(), r.trial, r.probing, r.opening, r.need)
	}
	// The poll stays at or under the rung climbed from until the ceiling
	// earns its own.
	if r.climbedFrom() != "QAM64-1/2" {
		t.Errorf("from %q after the climb ended; the poll needs the rung it climbed from", r.climbedFrom())
	}
}

func TestOneFrameDoesNotJudgeAnOpeningProbe(t *testing.T) {
	for _, ok := range []int{0, 1} {
		r, l := openedAt(t, "QAM64-3/4")
		r.observe(quiet(), 3, 3)
		r.observe(quiet(), 1, ok)
		if l.TxMode() != "QAM64-1/2" || !r.trial {
			t.Errorf("one frame (%d confirmed) judged the probe: %s trial %v", ok, l.TxMode(), r.trial)
		}
	}
}

func TestAnOpeningProbeUnderHalfGoesBackWhereItCameFrom(t *testing.T) {
	for _, ok := range []int{0, 1} {
		r, l := openedAt(t, "QAM64-3/4")
		r.observe(quiet(), 3, 3)
		r.observe(quiet(), 3, ok)
		if l.TxMode() != "QAM16-3/4" || r.trial || r.probing || r.opening || r.climbedFrom() != "" ||
			r.need != 2*rateProbeAfter {
			t.Errorf("%d of 3: %s trial %v probing %v opening %v from %q need %d; want QAM16-3/4, "+
				"all cleared, need %d", ok, l.TxMode(), r.trial, r.probing, r.opening, r.climbedFrom(),
				r.need, 2*rateProbeAfter)
		}
	}
}

// alder->birch carried QAM64-3/4 at about 0.7-0.8 first-try on 2026-11-14 and
// still won: a rung carried in part is kept, and the ordinary step-down rule
// judges it from there.
func TestAnOpeningProbeCarriedInPartKeepsTheRung(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	r.observe(quiet(), 3, 3)
	r.observe(quiet(), 3, 2)
	if l.TxMode() != "QAM64-1/2" || r.trial || r.probing || r.opening || r.need != rateProbeAfter {
		t.Fatalf("2 of 3: %s trial %v probing %v opening %v need %d; want the rung kept, opening over",
			l.TxMode(), r.trial, r.probing, r.opening, r.need)
	}
	if r.climbedFrom() != "QAM16-3/4" {
		t.Errorf("from %q; the poll must stay under the kept rung until it earns its own", r.climbedFrom())
	}
	r.observe(quiet(), 3, 2) // 4 of 6
	r.observe(quiet(), 3, 2) // 6 of 9, under 0.85
	if l.TxMode() != "QAM16-3/4" || r.climbedFrom() != "" {
		t.Errorf("6 of 9 at the kept rung: %s from %q; want the step-down rule to take it to QAM16-3/4",
			l.TxMode(), r.climbedFrom())
	}
}

func TestASilenceDuringAnOpeningProbeRetreatsAtOnce(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	r.observe(quiet(), 3, 3)
	r.silence(quiet())
	if l.TxMode() != "QAM16-3/4" || r.trial || r.probing || r.opening || r.climbedFrom() != "" ||
		r.need != 2*rateProbeAfter {
		t.Errorf("a silent probe: %s trial %v probing %v opening %v from %q need %d; want one strike, "+
			"back to QAM16-3/4, need %d", l.TxMode(), r.trial, r.probing, r.opening, r.climbedFrom(),
			r.need, 2*rateProbeAfter)
	}
}

// The first loss ends the opening, and from then on the constants are the
// ordinary ones.
func TestAFirstTryLossEndsTheOpening(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	r.observe(quiet(), 3, 2)
	r.observe(quiet(), 3, 3)
	if l.TxMode() != "QAM16-3/4" || r.opening {
		t.Errorf("a clean group after a loss climbed to %s (opening %v)", l.TxMode(), r.opening)
	}
}

// Lone frames say little about a full group, so they never climb by the
// opening rule; sixteen of them earn an ordinary probe, which carries none of
// the opening with it.
func TestLoneFramesNeverStartAnOpeningProbe(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	for i := 0; i < rateProbeAfter-1; i++ {
		r.observe(quiet(), 1, 1)
	}
	if l.TxMode() != "QAM16-3/4" {
		t.Fatalf("%d lone frames climbed to %s", rateProbeAfter-1, l.TxMode())
	}
	r.observe(quiet(), 1, 1)
	if l.TxMode() != "QAM64-1/2" || !r.probing || r.trial || r.opening || r.climbedFrom() != "" {
		t.Fatalf("the ordinary probe: %s probing %v trial %v opening %v from %q",
			l.TxMode(), r.probing, r.trial, r.opening, r.climbedFrom())
	}
	r.observe(quiet(), 1, 0) // the any-loss verdict of an ordinary probe
	if l.TxMode() != "QAM16-3/4" || r.need != 2*rateProbeAfter {
		t.Fatalf("the failed ordinary probe: %s need %d", l.TxMode(), r.need)
	}
	r.observe(quiet(), 3, 3)
	if l.TxMode() != "QAM16-3/4" {
		t.Errorf("a clean group after the ordinary probe climbed to %s: the opening is over", l.TxMode())
	}
}

func TestALastDitchDropClearsTheClimb(t *testing.T) {
	r, _ := openedAt(t, "QAM64-3/4")
	r.observe(quiet(), 3, 3)
	r.dropped()
	if r.trial || r.probing || r.opening || r.climbedFrom() != "" {
		t.Errorf("after the drop: trial %v probing %v opening %v from %q", r.trial, r.probing, r.opening, r.climbedFrom())
	}
	// An ordinary probe keeps the flag it had before the opening existed.
	l := &stepLadder{idx: 4, ceil: 4}
	r = newRater(l)
	r.probing = true
	r.dropped()
	if !r.probing {
		t.Error("dropped() cleared an ordinary probe's flag, which changes the shipped ceiling")
	}
}

func TestSettleReturnsAnUnjudgedClimb(t *testing.T) {
	r, l := openedAt(t, "QAM64-3/4")
	r.observe(quiet(), 3, 3)
	r.settle()
	if l.TxMode() != "QAM16-3/4" || r.trial || r.probing || r.opening || r.climbedFrom() != "" {
		t.Errorf("settled at %s trial %v probing %v opening %v from %q; want QAM16-3/4, all cleared",
			l.TxMode(), r.trial, r.probing, r.opening, r.climbedFrom())
	}
}

// openTransfer moves sizes from a caller at ceiling to an answerer at the
// same ceiling, and returns the caller's transceiver and both stations.
func openTransfer(t *testing.T, ceiling string, window int, lose func(d dataTx) bool,
	sizes ...int) (*openEndpoint, *openEndpoint, *station, *station) {
	t.Helper()
	ea, eb, _ := newPair()
	e := newOpen(ea, ceiling, lose)
	far := newOpen(eb, ceiling, nil)
	caller, answerer := connectOpen(t, e, far, window)
	sendAll(t, caller, answerer, sizes...)
	return e, far, caller, answerer
}

// birch->alder on 2026-11-14: nothing at a QAM64 rung arrives. The opening
// probe's poll rides a rung already answered, so the probe comes back as an
// SREJ, never as silence, and there is one such probe in 8000 bytes.
func TestAPathThatCannotCarryQAM64CostsNoSilence(t *testing.T) {
	deadQAM64 := func(d dataTx) bool { return strings.HasPrefix(d.rung, "QAM64") }
	e, _, _, _ := openTransfer(t, "QAM64-3/4", 4, deadQAM64, 4096, 3904)
	txsWithQAM64 := map[int]bool{}
	for _, d := range e.data() {
		if strings.HasPrefix(d.rung, "QAM64") {
			txsWithQAM64[d.tx] = true
			if d.poll {
				t.Errorf("seq %d copy %d was a poll at %s, which this path cannot carry: a silence",
					d.seq, d.copy, d.rung)
			}
		}
	}
	if len(txsWithQAM64) > 1 {
		t.Errorf("%d transmissions carried QAM64 frames; one failed opening probe is the most "+
			"8000 bytes should pay\n%s", len(txsWithQAM64), traceOf(e.data()))
	}
	t.Log(traceOf(e.data()))
}

// alder->birch on 2026-11-14 carried QAM64-3/4. The ladder reaches the ceiling
// inside the first 4096-byte Send, and the second Send is cut at the
// ceiling's chunk: 4096 bytes at 448 is ten frames, 3904 at 704 is six.
func TestAPathThatCarriesQAM64ReachesTheCeilingInsideTheFirstSend(t *testing.T) {
	e, _, _, _ := openTransfer(t, "QAM64-3/4", 4, nil, 4096, 3904)
	trace := traceOf(e.data())
	want := "1:QAM16-3/4 2:QAM16-3/4 3:QAM16-3/4 4:QAM16-1/2p | " +
		"5:QAM64-1/2 6:QAM64-1/2 7:QAM64-1/2 8:QAM16-1/2p | " +
		"9:QAM64-3/4 10:QAM16-3/4p"
	if !strings.HasPrefix(trace, want) {
		t.Errorf("the first Send went\n %s\nwant it to begin\n %s", trace, want)
	}
	seqs := map[uint16]bool{}
	for _, d := range e.data() {
		seqs[d.seq] = true
	}
	if len(seqs) != 16 {
		t.Errorf("%d frames in all; want 10 + 6, the second Send cut at QAM64-3/4\n%s", len(seqs), trace)
	}
}

// The answering station opens too, so its acknowledgements go no higher than
// QAM16-3/4 until its own data climbs.
func TestTheAnsweringStationOpensAtTheOpeningRung(t *testing.T) {
	ea, eb, _ := newPair()
	e := newOpen(ea, "QAM64-3/4", nil)
	far := newOpen(eb, "QAM64-3/4", nil)
	connectOpen(t, e, far, 4)
	if got := far.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the answering station holds %s after accepting, want QAM16-3/4", got)
	}
}

// 2000 bytes is five 448-byte frames: one group climbs, the lone fifth frame
// cannot judge the climb, and the session ends with it unjudged. The ladder
// must not rest there, or the next CQ goes at a rung with no evidence.
func TestASessionEndingOnAnUnjudgedOpeningProbeRestsOnTheRungItLeft(t *testing.T) {
	e, _, caller, answerer := openTransfer(t, "QAM64-3/4", 4, nil, 2000)
	if got := e.data()[len(e.data())-1]; got.rung != "QAM16-3/4" {
		t.Errorf("the lone fifth frame went at %s; while the climb is unjudged it goes at the rung "+
			"climbed from\n%s", got.rung, traceOf(e.data()))
	}
	disconnectOpen(t, caller, answerer)
	if got := e.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the ladder rests at %s after the session; want QAM16-3/4", got)
	}
}

// With a window of two the poll of a group is lowered while the rung is
// unproven, so no group puts two frames at it and the opening never climbs.
func TestWindowTwoDoesNotClimbByTheGroup(t *testing.T) {
	e, _, _, _ := openTransfer(t, "QAM64-3/4", 2, nil, 2000)
	for _, d := range e.data() {
		if rungIndex(d.rung) > rungIndex("QAM16-3/4") {
			t.Fatalf("seq %d went at %s with a window of two\n%s", d.seq, d.rung, traceOf(e.data()))
		}
	}
}

// An unanswered CONNECT is still a silence against the rung data will open
// at, and it ends the opening.
func TestAnUnansweredConnectStillCountsAgainstTheOpeningRung(t *testing.T) {
	ea, eb, ch := newPair()
	e := newOpen(ea, "QAM64-3/4", nil)
	far := newOpen(eb, "QAM64-3/4", nil)
	// The first transmission is the identification and the CONNECT, two
	// frames on the channel.
	ch.drop(2)
	caller, answerer := connectOpen(t, e, far, 4)
	sendAll(t, caller, answerer, 2000)
	ds := e.data()
	if len(ds) == 0 || ds[0].tx != 3 {
		t.Fatalf("the data went in transmission %v; want 3, after two CONNECTs\n%s", ds, traceOf(ds))
	}
	if ds[0].rung != "QAM16-1/2" {
		t.Fatalf("data opened at %s after an unanswered CONNECT, want QAM16-1/2\n%s", ds[0].rung, traceOf(ds))
	}
	for _, d := range ds {
		if rungIndex(d.rung) > rungIndex("QAM16-1/2") {
			t.Errorf("seq %d went at %s: the opening climbed after a silence\n%s", d.seq, d.rung, traceOf(ds))
		}
	}
}

// Two sessions above the shipped ceiling: the second opens at QAM16-3/4 with
// nothing carried over, whatever the first ended on.
func TestEachSessionAboveTheShippedCeilingOpensAfresh(t *testing.T) {
	e, _, caller, answerer := openTransfer(t, "QAM64-3/4", 4, nil, 4096, 3904)
	disconnectOpen(t, caller, answerer)
	n := len(e.data())
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	sendAll(t, caller, answerer, 2000)
	if got := e.data()[n]; got.rung != "QAM16-3/4" {
		t.Errorf("the second session's data opened at %s, want QAM16-3/4\n%s", got.rung, traceOf(e.data()[n:]))
	}
}
