package arq

import (
	"bytes"
	"io"
	"log/slog"
	"testing"
	"time"
)

// fakeStepper is a mode ladder the tests can read: how far down it was
// pushed, how often, and where it sits now.
type fakeStepper struct {
	ladder     []string
	idx, ceil  int
	downs, ups int
}

func (f *fakeStepper) TxMode() string { return f.ladder[f.idx] }
func (f *fakeStepper) StepDown() bool {
	if f.idx == 0 {
		return false
	}
	f.idx--
	f.downs++
	return true
}
func (f *fakeStepper) StepUp() bool {
	if f.idx >= f.ceil {
		return false
	}
	f.idx++
	f.ups++
	return true
}

func testLadder() *fakeStepper {
	return &fakeStepper{ladder: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2"}, idx: 3, ceil: 3}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The measured crossover: under ~85% first-try success the rung below wins.
// 5 of 8 is 62%, well under, and must cost exactly one rung — not one per
// group while the statistics refill.
func TestRaterStepsDownUnderTheCrossover(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	r.observe(log, 4, 4)
	if st.downs != 0 {
		t.Fatal("stepped down on a clean group")
	}
	r.observe(log, 4, 1)
	if st.downs != 1 {
		t.Fatalf("5/8 first-try success cost %d steps; want exactly 1", st.downs)
	}
	if st.TxMode() != "QPSK-3/4" {
		t.Fatalf("mode is %s after one step from QAM16-1/2", st.TxMode())
	}
	// The counters must reset with the step: two more clean groups are not
	// judged against the old failures.
	r.observe(log, 4, 4)
	r.observe(log, 4, 4)
	if st.downs != 1 {
		t.Fatal("old statistics leaked past a step and caused another")
	}
}

// A clean run earns a probe upward; a probe that fails backs off
// exponentially so a channel sitting just under a boundary is not hammered.
func TestProbeUpAndBackoff(t *testing.T) {
	st := testLadder()
	st.idx = 1 // sitting at QPSK-1/2 under a QAM16-1/2 ceiling
	r := newRater(st)
	log := quietLog()

	for i := 0; i < 4; i++ {
		r.observe(log, 4, 4)
	}
	if st.ups != 1 || st.TxMode() != "QPSK-3/4" {
		t.Fatalf("16 clean frames earned %d probes at %s; want 1 probe to QPSK-3/4",
			st.ups, st.TxMode())
	}

	// The probe fails: back down, and the next probe needs a longer run.
	r.observe(log, 4, 2)
	if st.TxMode() != "QPSK-1/2" {
		t.Fatalf("failed probe left the mode at %s", st.TxMode())
	}
	for i := 0; i < 4; i++ {
		r.observe(log, 4, 4)
	}
	if st.ups != 1 {
		t.Fatal("re-probed after 16 clean frames when the backoff demanded 32")
	}
	for i := 0; i < 4; i++ {
		r.observe(log, 4, 4)
	}
	if st.ups != 2 {
		t.Fatalf("32 clean frames after a failed probe earned %d probes; want the second", st.ups)
	}

	// This probe holds: after a real sample the rung is the new normal and
	// the backoff resets.
	for i := 0; i < 2; i++ {
		r.observe(log, 4, 4)
	}
	if r.probing || r.need != rateProbeAfter {
		t.Fatalf("confirmed probe left probing=%v need=%d", r.probing, r.need)
	}
}

// A transmission that draws no reply steps down immediately, once per silent
// attempt, so the retries walk the ladder instead of burning out on a rung
// the far end cannot demodulate at all — the failure the first mode sweep
// measured for every rate-3/4 mode.
//
// The walk goes all the way down, including onto the bottom rung. Stopping it
// one above was tried, on good evidence, and refuted by measurement — the
// reasoning and the numbers are in docs/DEAD-ENDS.md.
func TestSilenceWalksTheLadder(t *testing.T) {
	st := testLadder()
	r := newRater(st)
	log := quietLog()

	for i := 0; i < 5; i++ {
		descend(r, log)
	}
	if st.TxMode() != "BPSK-1/2" {
		t.Fatalf("five descents from QAM16-1/2 left the mode at %s", st.TxMode())
	}
	if st.downs != 3 {
		t.Fatalf("%d steps for a 3-rung descent; silence at the floor must be a no-op", st.downs)
	}
}

// steppingEndpoint gives a station both frame counting and a mode ladder.
type steppingEndpoint struct {
	*countingEndpoint
	*fakeStepper
}

// newStationAdapt is newStationWindow with rate control switched on.
func newStationAdapt(t *testing.T, call string, tx Transceiver, listen bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 4
	cfg.Window = 4
	cfg.Adapt = true
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
}

// Losses on the air must reach the ladder: a transfer that loses frames
// below the crossover has to arrive intact AND leave the modem on a lower
// rung than it started.
func TestAdaptationStepsDownOnRealLosses(t *testing.T) {
	ea, eb, _ := newPair()
	st := testLadder()
	ce := &countingEndpoint{endpoint: ea,
		dropSeqs: map[uint16]bool{1: true, 3: true, 5: true, 7: true}}
	caller := newStationAdapt(t, "N0CALL", &steppingEndpoint{ce, st}, false)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("0123456789abcdef"), 12*128/16)
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 5*time.Second)
		got = append(got, ev.Data...)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d bytes, not what was sent", len(got))
	}
	if st.downs == 0 {
		t.Error("half the first window was lost and the ladder never moved; " +
			"adaptation is not connected to what the link measures")
	}
}

// The knob has to be able to fail: the same losses with Adapt off must move
// nothing, or the test above passes because stepping is wired to something
// other than the configuration.
func TestNoAdaptationWithoutTheFlag(t *testing.T) {
	ea, eb, _ := newPair()
	st := testLadder()
	ce := &countingEndpoint{endpoint: ea,
		dropSeqs: map[uint16]bool{1: true, 3: true, 5: true, 7: true}}
	caller := newStationWindow(t, "N0CALL", &steppingEndpoint{ce, st}, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("0123456789abcdef"), 12*128/16)
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 5*time.Second)
		got = append(got, ev.Data...)
	}
	if st.downs != 0 || st.ups != 0 {
		t.Errorf("the ladder moved (%d down, %d up) with adaptation disabled",
			st.downs, st.ups)
	}
}

// A step down caused by silence must be cheap to undo; one caused by a rung
// actually failing must not be.
//
// They are different evidence. A quality step-down happened because first-try
// success fell below the crossover over a real sample: the rung was measured
// and found wanting. A silence step-down happened because one transmission
// drew no reply, which is equally consistent with our own acknowledgement
// being the frame that went missing — and `silence` says so, offering "the
// clean run brings the mode back" as the compensation.
//
// That compensation could not operate on the traffic sterna exists to carry.
// Measured over real RF on 2026-09-04: a 5500-byte Winlink message with a
// 5 KB attachment is about 19 frames at QAM16-1/2. It stepped down once on
// silence, then ran 1.00/4 — flawless — and never reached the 16 clean frames
// needed to climb back, finishing at 96 B/s where the same radios had done
// 195 B/s one rung up minutes earlier. A clean run longer than the transfer
// is not a compensation.
func TestSilenceIsCheaperToUndoThanAMeasuredFailure(t *testing.T) {
	// Silence: the rung was never judged, so rateMinSample clean frames earn
	// the probe back.
	st := testLadder()
	r := newRater(st)
	log := quietLog()
	start := st.TxMode()
	descend(r, log)
	if st.TxMode() == start {
		t.Fatalf("silence did not step down from %s", start)
	}
	for i := 0; i < rateMinSample/4; i++ {
		r.observe(log, 4, 4)
	}
	if st.TxMode() != start {
		t.Errorf("after %d clean frames the mode is %s, want %s back: a silence "+
			"step-down said nothing about the rung and must be cheap to undo",
			rateMinSample, st.TxMode(), start)
	}

	// A measured failure: the full clean run, because this rung really was
	// found wanting and probing it again is a bet against evidence.
	st2 := testLadder()
	r2 := newRater(st2)
	start2 := st2.TxMode()
	r2.observe(log, 4, 4)
	r2.observe(log, 4, 1) // 5 of 8 first-try: under the crossover
	if st2.TxMode() == start2 {
		t.Fatal("a measured failure did not step down")
	}
	stepped := st2.TxMode()
	for i := 0; i < rateMinSample/4; i++ {
		r2.observe(log, 4, 4)
	}
	if st2.TxMode() != stepped {
		t.Errorf("a measured failure was undone after only %d clean frames "+
			"(mode %s); it must earn the full run of %d",
			rateMinSample, st2.TxMode(), rateProbeAfter)
	}
}
