package link

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Measuring rate control, rather than asserting that it exists.
//
// internal/arq's own tests drive the rater directly and prove its state
// machine: it steps down under the crossover, probes up after a clean run,
// backs off. What they cannot show is whether walking the ladder actually
// moves more bytes than standing still, because that depends on airtime,
// turnaround, retries and the channel, none of which a unit test has.
//
// This file runs whole sessions over the simulated channel at a chosen SNR
// and reports goodput, which is the only number that settles the question.
// The sweep is opt-in (STERNA_ADAPT_SWEEP=1) because each transfer runs in
// real time and a full grid takes minutes; what runs by default is the one
// behavioural claim worth guarding, that a clean channel is climbed.

// transferResult is one measured transfer.
type transferResult struct {
	snrDB     float64
	adapt     bool
	startMode string
	finalMode string
	bytes     int
	elapsed   time.Duration
	completed bool
	failure   string // why it did not complete, never discarded
	// overruns counts capture chunks the cable dropped because a consumer
	// stalled. Any at all and the measurement is void rather than bad: a
	// dropped chunk is a hole punched in the received audio, and a hole is
	// indistinguishable from a station that stopped transmitting.
	overruns int
	// lateTicks counts mixer ticks the harness processed a full tick or more
	// behind the wall clock. It is the other face of starvation: overruns are
	// a stalled consumer losing audio, late ticks are the medium itself
	// unable to keep real time, and only the first was ever checked.
	lateTicks int
	// stall is how much later than asked this test's own polling loop woke,
	// summed across the run. It is the third and broadest face of starvation,
	// and the only one that catches what the other two missed: the cable can
	// be flawless — every chunk delivered, not one late tick — while the
	// station goroutines are descheduled long enough for the ARQ's wall-clock
	// deadlines to expire on frames that did arrive. Nothing is lost, so
	// nothing is counted, and the link gets blamed for the scheduler. A
	// process that cannot wake when it asks to cannot measure a protocol
	// whose correctness is defined in seconds.
	stall time.Duration
	// gaveUp is the error the sender stopped on, if it stopped. A transfer
	// that ends because the ARQ declared the link lost is a different animal
	// from one that merely ran out of deadline, and the difference was
	// invisible until this was recorded.
	gaveUp error
	// walkedDown says the caller's transmit mode was seen below the rung its
	// data opened at, at any poll of the run, and answererWalkedDown says the
	// same of the answering station. That rung is the ceiling up to
	// QAM16-3/4 and QAM16-3/4 above it (arq's rater.begin), so a ceiling the
	// channel cannot carry is still walked down from, not merely opened
	// under. They are for the tests whose claim is that a
	// ceiling the channel cannot carry is walked down from. Judged over the
	// run rather than from finalMode, because rate control probes back up: a
	// session that descended, climbed to test the rung above and was found
	// there at the instant the transfer ended has still walked down, and
	// reading only the last mode would call that run vacuous.
	walkedDown, answererWalkedDown bool
	// openMode is the rung the caller's data opened at, which walkedDown is
	// measured from.
	openMode string
}

func (r transferResult) goodput() float64 {
	if !r.completed || r.elapsed <= 0 {
		return 0
	}
	return float64(r.bytes) * 8 / r.elapsed.Seconds()
}

func (r transferResult) String() string {
	mode := r.finalMode
	if r.adapt && r.finalMode != r.startMode {
		mode = fmt.Sprintf("%s->%s", r.startMode, r.finalMode)
	}
	if !r.completed {
		return fmt.Sprintf("%5.1f dB  %-6s %-22s      FAILED after %v — %s "+
			"[overruns=%d lateTicks=%d stall=%v]",
			r.snrDB, adaptLabel(r.adapt), mode, r.elapsed.Round(time.Second), r.failure,
			r.overruns, r.lateTicks, r.stall.Round(time.Millisecond))
	}
	return fmt.Sprintf("%5.1f dB  %-6s %-22s %6.0f bit/s  in %v",
		r.snrDB, adaptLabel(r.adapt), mode, r.goodput(), r.elapsed.Round(time.Second))
}

// voidIfStarved skips rather than fails when the harness lost audio to CPU
// contention.
//
// These tests drive a real-time simulation, so under whole-package load the
// capture side can starve and the cable drops chunks — "capture chunk
// dropped, consumer stalled" in the log, and a dropped chunk is a hole
// punched in the received audio. That is a fact about the machine, not about
// the protocol, and reporting it as a protocol failure is how a suite teaches
// people to re-run it until it passes.
//
// **Read the correction below before citing this guard as an explanation for
// anything.** Two of its four checks were added on the strength of a
// diagnosis that turned out to be wrong. The answerer test's "241 s, a
// quarter delivered" was not a starved machine at all: the sender had given
// up after about nineteen seconds and the harness discarded its error, then
// waited out the remaining deadline with nothing transmitting. The 241 s was
// the deadline, not work. Every symptom that looked like slowness was the
// harness reporting a dead session as a slow one.
//
// The checks are kept because the thing they detect is real — a stalled
// consumer does lose audio, and a mixer behind the wall clock does stretch
// every timing the link depends on. But no failure has yet been shown to be
// caused by starvation, so a skip from this guard is a statement that the run
// is *inadmissible*, never an explanation of why the link failed.
func voidIfStarved(t *testing.T, r transferResult) {
	t.Helper()
	if r.completed {
		return
	}
	// The first three questions are free, because the run already answered
	// them. The fourth costs three demodulations, so it is asked last and
	// only of a run that has already failed.
	cost := time.Duration(0)
	if r.finalMode != "" {
		cost = measureRealtime(t, r.finalMode, 0).decodeCost()
	}
	if why := starvationReason(r, cost); why != "" {
		t.Skipf("%s: %s", why, r)
	}
}

// starvationReason names the evidence that a failed run measured the machine
// rather than the link, or returns empty when the failure stands.
//
// Split out from voidIfStarved and given the decode cost rather than
// measuring it, so that every branch can be tested at a chosen value. The
// alternative — loading the machine until something breaks — does not work,
// and the attempt is what exposed the misdiagnosis recorded above: three runs
// under 3x CPU load passed in 21 to 24 seconds, while the whole package on an
// idle machine failed in 19.
func starvationReason(r transferResult, decode time.Duration) string {
	switch {
	case r.overruns > 0:
		return fmt.Sprintf("the harness dropped %d capture chunks under load, so "+
			"this run measured the machine rather than the link", r.overruns)

	case r.lateTicks > lateTickBudget:
		return fmt.Sprintf("the harness ran %d mixer ticks behind the wall clock, "+
			"so its own timing was not real time and this run measured the machine",
			r.lateTicks)

	case r.elapsed > 0 && r.stall > time.Duration(float64(r.elapsed)*stallShare):
		return fmt.Sprintf("this test's own wakeups ran %v late across %v, so the "+
			"machine was not giving the stations the CPU they needed to meet their "+
			"deadlines and this run measured the scheduler",
			r.stall.Round(time.Millisecond), r.elapsed.Round(time.Second))

	// Last, and the one no counter of losses can reach: a machine that keeps
	// perfect time and merely computes slowly loses nothing, so nothing is
	// counted, and yet a decode that takes longer than the burst it decodes
	// pushes every acknowledgement past a deadline sized for a machine that
	// keeps up.
	//
	// This is the check added on the strength of the wrong diagnosis, and it
	// has never fired on a real failure. It is kept because the mechanism is
	// sound and the measurement is one the harness already knows how to make;
	// it is asked at the moment of failure rather than taken from the figure
	// requireRealtime cached before the run, since load arrives partway
	// through. Treat it as belt and braces, not as an explanation.
	case decode > 0 && decode > decodeBudget():
		return fmt.Sprintf("this machine now needs %v to demodulate one %s burst, "+
			"past the %v a station may spend, so by the end of this run it could "+
			"not answer inside the deadlines the link is built around and the "+
			"failure is its own",
			decode.Round(time.Millisecond), r.finalMode, decodeBudget())
	}
	return ""
}

func decodeBudget() time.Duration {
	_, budget := realtimeBudget()
	return budget
}

// lateTickBudget is how far behind real time the harness may fall before a
// failed run is treated as a measurement of the machine. A tick is 100 ms, so
// this is ten seconds of accumulated lateness across a run of minutes:
// generous enough that ordinary scheduling jitter never voids a genuine
// failure, small enough that the 10x slowdown seen under a parallel tree run
// cannot masquerade as a link result.
const lateTickBudget = 100

// stallShare is the fraction of a run that may be spent waking up late before
// the run is treated as a measurement of the scheduler.
//
// Calibrated rather than guessed. The polling loop asks for 50 ms and Go's
// timers overshoot by a fraction of a millisecond on an idle machine, which
// is well under 2 % across a run of minutes. A quarter therefore never trips
// on ordinary jitter, while the failure this exists for — a 24-second test
// taking 241 under a parallel tree run — cannot hide beneath it: to stretch
// tenfold, most of the run has to be spent not running.
const stallShare = 0.25

func adaptLabel(on bool) string {
	if on {
		return "adapt"
	}
	return "fixed"
}

// transfer runs one file transfer end to end and times it. A transfer that
// does not finish inside the deadline is reported as a failure rather than
// failing the test: at a low enough SNR with a high enough fixed mode that is
// the correct and interesting outcome, and it is precisely what rate control
// exists to avoid.
func transfer(t *testing.T, snrDB float64, adapt bool, startMode string, payload int, deadline time.Duration) transferResult {
	t.Helper()
	return transferAsym(t, snrDB, adapt, startMode, startMode, payload, deadline)
}

// transferAsym gives the two stations different ceilings. The answering
// station's transmit mode is not something the caller can influence, so a
// mismatch here is the only way to see whose ceiling a failure belongs to.
// msgSize is how much host data goes in one Send. A chat line is far smaller
// and a file transfer arrives in socket-sized reads; either way a session is
// many messages, not one.
const msgSize = 256

func transferAsym(t *testing.T, snrDB float64, adapt bool, modeA, modeB string, payload int, deadline time.Duration) transferResult {
	t.Helper()
	return transferTunedAsym(t, snrDB, adapt, modeA, modeB, payload, deadline, nil)
}

// transferTuned reaches the waveform, for comparisons that need one station
// configured differently from the default.
func transferTuned(t *testing.T, snrDB float64, adapt bool, mode string, payload int,
	deadline time.Duration, tuneModem func(*ofdm.Waveform)) transferResult {
	t.Helper()
	return transferTunedAsym(t, snrDB, adapt, mode, mode, payload, deadline, tuneModem)
}

func transferTunedAsym(t *testing.T, snrDB float64, adapt bool, modeA, modeB string,
	payload int, deadline time.Duration, tuneModem func(*ofdm.Waveform)) transferResult {
	t.Helper()
	return transferOver(t, func(cfg *Config) {
		cfg.AtoB.SNRdB = snrDB
		cfg.BtoA.SNRdB = snrDB
	}, snrDB, adapt, modeA, modeB, payload, deadline, tuneModem)
}

func transferOver(t *testing.T, wires func(*Config), snrDB float64, adapt bool,
	modeA, modeB string, payload int, deadline time.Duration,
	tuneModem func(*ofdm.Waveform)) transferResult {
	t.Helper()

	c := benchCable(t, wires)
	ctx := testCtx(t)

	tune := func(_ *radio.Config, a *arq.Config, w *ofdm.Waveform) {
		a.Adapt = adapt
		if tuneModem != nil {
			tuneModem(w)
		}
	}
	a := newStation(t, "TESTA", modeA, c.A(), tune, false)
	b := newStation(t, "TESTB", modeB, c.B(), tune, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	res := transferResult{snrDB: snrDB, adapt: adapt, startMode: modeA, bytes: payload}

	// Where a walk-down is measured from: the rung each station's data opens
	// at before anything has been heard, the ceiling or QAM16-3/4 if that is
	// lower (arq's openingRungIndex, unexported, hence the copy). Taken before
	// Connect so a CONNECT that goes unanswered and steps the ladder down
	// still counts, as it did when this compared the mode with the ceiling,
	// and by index, because above QAM16-3/4 the ladder also climbs from there
	// and a climb is not a walk-down.
	const openingRung = 4
	ceilA, _ := a.radio.TxRungIndex()
	ceilB, _ := b.radio.TxRungIndex()
	openA, openB := min(ceilA, openingRung), min(ceilB, openingRung)
	res.openMode = ofdm.Modes[openA].Name

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		res.finalMode = a.radio.TxMode()
		res.failure = "connect: " + err.Error()
		return res
	}

	// Sent as a series of messages rather than one, because that is what a
	// station does: a chat line, or a socket-sized read of a file. It also
	// matters for what is being measured — chunk size is decided once per
	// Send, so a single enormous message is cut before rate control has
	// learned anything and can never show the effect of frames that follow
	// the ladder.
	data := payloadOf(payload, 'X')
	started := time.Now()
	// The sender's verdict, and the reason this is not simply thrown into a
	// goroutine and forgotten. It used to be: the loop returned on error and
	// said nothing, so a session the ARQ had already declared lost read as
	// "delivered 256 of 1024 bytes before the deadline" — which describes a
	// slow link and hides a dead one. Worse, the poll below then waited out
	// the full deadline with nothing transmitting, so every such failure cost
	// four minutes and reported the wrong thing at the end of them.
	sendErr := make(chan error, 1)
	go func() {
		for off := 0; off < len(data); off += msgSize {
			end := min(off+msgSize, len(data))
			if err := a.sess.Send(data[off:end]); err != nil {
				sendErr <- fmt.Errorf("the sender gave up %d bytes in: %w", off, err)
				return
			}
		}
		sendErr <- nil
	}()

	// The poll doubles as the starvation meter: it asks for a fixed nap and
	// records how much longer it actually got. Free, and it watches the same
	// scheduler the stations are waiting on.
	const pollEvery = 50 * time.Millisecond
	var gaveUp error
	for time.Since(started) < deadline {
		// radio.TxRungIndex takes the ladder lock; the waveform's own accessor
		// would race the station that is stepping it.
		if i, ok := a.radio.TxRungIndex(); ok && i < openA {
			res.walkedDown = true
		}
		if i, ok := b.radio.TxRungIndex(); ok && i < openB {
			res.answererWalkedDown = true
		}
		if len(b.events.received()) >= payload {
			res.completed = true
			break
		}
		if gaveUp != nil {
			// Nothing is being transmitted any more, so waiting out the rest
			// of the deadline can only make the report later, never truer.
			break
		}
		select {
		case err := <-sendErr:
			if err != nil {
				gaveUp = err
				continue // one more look: the last frames may still be landing
			}
		default:
		}
		before := time.Now()
		time.Sleep(pollEvery)
		if late := time.Since(before) - pollEvery; late > 0 {
			res.stall += late
		}
	}
	res.elapsed = time.Since(started)
	res.gaveUp = gaveUp
	res.finalMode = a.radio.TxMode()
	res.lateTicks = c.Stats().LateTicks
	for _, n := range c.Stats().Overruns {
		res.overruns += n
	}
	if !res.completed {
		res.failure = fmt.Sprintf("delivered %d of %d bytes", len(b.events.received()), payload)
		if res.gaveUp != nil {
			res.failure += " — " + res.gaveUp.Error()
		} else {
			res.failure += " before the deadline"
		}
	}
	return res
}

// The configured mode is a ceiling, never a floor: StepUp refuses to pass the
// mode the waveform was built with (ofdm.go, "the operator's -mode is a
// ceiling, not a suggestion"). Rate control therefore only ever descends from
// it and climbs back toward it, which makes the operator's choice of ceiling
// the thing that sets the link's best case. Written down as a test because
// the first version of this file assumed the opposite, started a session at
// BPSK-1/2 expecting it to find its own level, and measured 460 bit/s on a
// pristine 25 dB channel while concluding the controller was broken.
func TestConfiguredModeIsACeilingRateControlCannotExceed(t *testing.T) {
	requireRealtime(t, "BPSK-1/2", 0)

	res := transfer(t, 25, true, "BPSK-1/2", 1024, 120*time.Second)
	t.Log(res)

	if res.finalMode != "BPSK-1/2" {
		t.Errorf("rate control reached %s from a BPSK-1/2 ceiling on a 25 dB channel; "+
			"the ceiling is what keeps a station inside the mode its operator chose",
			res.finalMode)
	}
}

// The value rate control actually delivers: a ceiling too high for the
// channel must not kill the session. Set QAM16-3/4 against a channel that
// cannot carry it and the transfer still has to complete, having walked down
// to something that works.
//
// The SNR is what makes it a test of that. It ran at SNRdB 0, which
// channel.Config reads as "add no noise": a noiseless wire that carries
// QAM16-3/4 outright, so it passed every time having walked nowhere: five runs
// in a row ended on the ceiling, and the only sign was a note in the log. At
// -3 dB it walked down to QPSK-1/2 or QPSK-3/4 in seven runs of seven
// (measured 2026-11-04, 400 to 640 bit/s). A run that does not walk down is
// therefore a fault, in the channel or the controller, not a pass.
func TestAdaptFallsBackAndStillDelivers(t *testing.T) {
	requireRealtime(t, "QAM16-3/4", 0)

	res := transfer(t, -3, true, "QAM16-3/4", 2048, 180*time.Second)
	t.Log(res)
	voidIfStarved(t, res)

	if !res.completed {
		t.Fatalf("rate control failed to deliver 2048 bytes from a QAM16-3/4 ceiling "+
			"on a -3 dB channel: %s — falling back is the entire point of the feature", res)
	}
	requireWalkedDown(t, res)
}

// requireWalkedDown fails a run that was meant to force a walk-down and did
// not, instead of letting it pass having exercised nothing.
//
// It used to be a note in the log, and then a skip, and both let the
// assertion lapse unseen: the two tests named for falling back from a ceiling
// ran for weeks without once falling back, reporting PASS and SKIP that a
// reviewer learned to ignore. Only a completed run reaches it, and a completed
// run cannot have been voided by the machine: starvation costs frames, it does
// not carry a ceiling. So reaching it with the ceiling intact means the
// channel carried a ceiling these tests are built to be unable to carry.
func requireWalkedDown(t *testing.T, res transferResult) {
	t.Helper()
	if !res.walkedDown {
		t.Fatalf("the caller never went below %s, the rung its data opened at under a %s "+
			"ceiling, so the walk-down this test exists to check never happened: %s. "+
			"The channel must be one that rung cannot carry — lower its SNR",
			res.openMode, res.startMode, res)
	}
}

// Establishment has to survive a ceiling the channel cannot carry, because it
// is the one exchange where guessing wrong is fatal rather than merely slow:
// no session, no rate control, no later rung to find.
//
// This took three attempts and the first two are the reason the third is what
// it is. The rate controller was consulted only while sending data, so all
// five calls went out at the ceiling; making an unanswered call step down
// helped and did not fix it. The answering station was still replying at its
// own ceiling, having no failure of its own to observe; giving it one helped
// and did not fix it either. Both ends were then descending one rung per
// attempt inside a single shared budget of five, which from index 6 does not
// reach the bottom. So the search was removed rather than tuned: the handshake
// goes out at the bottom rung and data resumes at the ceiling. (Since
// 2026-12-10, at QAM16-3/4 when the ceiling is above it; see arq's
// rater.begin.)
//
// The channel is chosen to be one the ceiling cannot carry by a wide margin,
// not one that happens to defeat it on a good day. The first version ran at
// -3 dB, which is a cliff for the bottom rungs too: throughput varied fivefold
// between runs and it failed about one run in three for reasons that had
// nothing to do with what it was testing. The second added a 300-3000 Hz
// passband at 15 dB, on the belief that group delay kills the high modes the
// way it does on a real microphone path. It does not here: these stations run
// the dataport profile, whose carriers sit at 375-2672 Hz inside that band, and
// QAM64-3/4 was carried outright, at about 2000 bit/s, in every run measured
// (2026-11-04) while the test skipped as void. At 1 dB the ceiling is far
// out of reach and the bottom rungs are not near their own cliff, so the
// walk-down is the only way to finish.
//
// Since 2026-12-10 data under a QAM64-3/4 ceiling opens at QAM16-3/4 (arq's
// rater.begin), so the walk-down this checks is from there, and it rests on
// 1 dB being out of QAM16-3/4's reach as well. Measured that day on the same
// transfer (TestTheAnswererStepsDownSoItsAcknowledgementsArrive's, at 1 dB):
// the caller went below QAM16-3/4 in five runs of five.
func TestConnectWalksDownFromATooHighCeiling(t *testing.T) {
	requireRealtime(t, "QAM64-3/4", 0)

	res := transfer(t, 1, true, "QAM64-3/4", 1024, 180*time.Second)
	t.Log(res)
	voidIfStarved(t, res)

	if !res.completed {
		t.Fatalf("a QAM64-3/4 ceiling could not open a session, or carry a transfer, "+
			"on a 1 dB channel that its lower rungs carry: %s", res)
	}
	// A void run is a failure, not a skip: the claim is that a ceiling the
	// channel cannot carry still opens a session and walks down, and a run
	// that never met a rung the channel cannot carry has not tested it.
	requireWalkedDown(t, res)
}

// The sweep. Opt-in, and it prints rather than asserts: the point is the
// table, and a threshold baked in here would only encode today's numbers.
func TestAdaptGoodputSweep(t *testing.T) {
	if os.Getenv("STERNA_ADAPT_SWEEP") == "" {
		t.Skip("set STERNA_ADAPT_SWEEP=1 to run the goodput sweep (minutes, real time)")
	}
	requireRealtime(t, "QAM16-3/4", 0)

	const payload = 2048
	// Chosen low because the channel's SNR is measured full-band while the
	// signal occupies a fraction of it: the narrow profile's in-band gap is
	// +10.1 dB, so the demodulator sees roughly 10 dB more than the nominal
	// figure. These four bracket the interesting region, where the ladder has
	// to work for a living. Zero is not on the list on purpose: SNRdB 0 is
	// channel.Config's "add no noise", so a "0 dB" run is a noiseless wire that
	// carries every mode outright, not a channel at 0 dB.
	snrs := []float64{-15, -9, -3, 3}
	// The ceiling under test, and the fixed modes it is judged against. The
	// question is whether one adaptive setting beats having to guess the
	// right fixed mode for a channel you cannot see.
	const ceiling = "QAM64-3/4"
	fixed := []string{"QPSK-1/2", "QPSK-3/4", "QAM16-3/4", "QAM64-3/4"}

	var out []string
	for _, snr := range snrs {
		r := transfer(t, snr, true, ceiling, payload, 240*time.Second)
		t.Log(r)
		out = append(out, r.String())
		for _, m := range fixed {
			r := transfer(t, snr, false, m, payload, 240*time.Second)
			t.Log(r)
			out = append(out, r.String())
		}
	}
	t.Log("\n--- goodput sweep ---\n" + joinLines(out))
}

func joinLines(s []string) string {
	out := ""
	for _, l := range s {
		out += l + "\n"
	}
	return out
}

// This began as a diagnostic: holding the caller high and moving only the
// answering station separated whose ceiling a failed call belonged to, and the
// answer was decisive — at -3 dB, caller and answerer both at QAM64-3/4 could
// not connect at all, while moving only the answerer to QPSK-1/2 carried the
// same transfer at 1519 bit/s.
//
// That asymmetry is gone, so what this guards now is the property rather than
// the fault: a call must open whatever ceiling the answering station happens
// to be configured with, because the caller cannot see it and cannot influence
// it. Run at 3 dB rather than the -3 dB the diagnosis used — that point sits on
// the cliff where a run either flies or dies, which is what you want when
// isolating a cause and the last thing you want in a regression test.
//
// It ran at "0 dB" for a long time, which is not 0 dB: SNRdB zero is
// channel.Config's "add no noise". On a noiseless wire a QAM64-3/4 ceiling is
// carried outright, so the call never had a ceiling it could not carry to open
// against, which was the property being claimed.
func TestACallOpensWhateverTheAnswerersCeiling(t *testing.T) {
	requireRealtime(t, "QAM64-3/4", 0)

	for _, answerer := range []string{"QAM64-3/4", "QPSK-1/2", "BPSK-1/2"} {
		res := transferAsym(t, 3, true, "QAM64-3/4", answerer, 512, 150*time.Second)
		t.Logf("answerer %-10s %s", answerer, res)
		voidIfStarved(t, res)
		if !res.completed {
			t.Errorf("a call from a QAM64-3/4 ceiling to a station answering at %s "+
				"failed: %s", answerer, res)
		}
	}
}

// The data-phase half of the same problem, and the one the answering
// station's own step-down is meant to fix.
//
// Baseline at 3 dB with both ends at a QAM64-3/4 ceiling: the caller walked
// its ladder down correctly and the transfer still died after 62 seconds with
// "no acknowledgement for frame 1, link lost". Nothing was wrong with the
// caller's mode by then — what was unheard were the acknowledgements coming
// back, sent at a ceiling the answering station had no reason to leave.
func TestTheAnswererStepsDownSoItsAcknowledgementsArrive(t *testing.T) {
	requireRealtime(t, "QAM64-3/4", 0)

	// 1024 bytes and a generous deadline. This runs in real time against a
	// simulated cable, so under whole-package load the capture side can stall
	// — "capture chunk dropped, consumer stalled" in the log — and a stalled
	// chunk is a hole in the audio that costs retries. Seen once at 2048
	// bytes: 256 delivered in 150 s, where the same test alone finishes in 20.
	// Shortening it keeps the claim and takes the machine out of it.
	//
	// 1 dB, not the 3 dB it ran at until 2026-12-10. Data above a QAM16-3/4
	// ceiling now opens at QAM16-3/4 at both ends (arq's rater.begin), which
	// 3 dB carries: the transfer finished in 10 s at 842 bit/s and neither
	// station walked anywhere, so the run tested nothing. At 1 dB the opening
	// rung is out of reach too. Measured 2026-12-10, five runs per build
	// alternating: both stations walked down in every run, on b0e0543 (470-526
	// bit/s, 16-17 s) and with the opening (834-947 bit/s, 9-10 s).
	res := transfer(t, 1, true, "QAM64-3/4", 1024, 240*time.Second)
	t.Log(res)
	voidIfStarved(t, res)

	if !res.completed {
		t.Fatalf("still losing the acknowledgements: %s", res)
	}
	// The claim is about a rung the channel cannot carry. The caller left
	// QAM64-3/4 at 3 dB in five runs of five (2026-11-04) and left the rung it
	// opened at at 1 dB in ten of ten (2026-12-10), so a run that did not is
	// a fault, not a pass.
	requireWalkedDown(t, res)
	// And the claim in the name: the answering station left the rung it
	// opened at too. Delivery alone cannot show it, because the same transfer
	// can complete through retries with the acknowledgements still going out
	// at that rung. Measured 2026-11-04, the answering station left QAM64-3/4
	// in three runs of three at 3 dB; 2026-12-10, it left the rung it opened
	// at in ten of ten at 1 dB.
	if !res.answererWalkedDown {
		t.Errorf("the answering station never left the rung it opened at, so its "+
			"acknowledgements were sent at a mode the channel cannot carry and "+
			"arrived by luck: %s", res)
	}
}

// Which ceiling should a station ship with?
//
// The ceiling is not free in either direction and the trade is not obvious.
// Too low and the ladder's upper rungs are unreachable however good the
// channel — the shipped default of QPSK-1/2 caps a narrow link at 1.5 kbit/s.
// Too high and every session pays to walk down from it: the handshake goes out
// at the bottom rung, data resumes at the ceiling, and each rung it has to
// descend costs a failed group and its retries before rate control learns.
// Measured at -3 dB, a QAM64-3/4 ceiling moved 419 bit/s where a pinned
// QPSK-1/2 moved 920 — the ladder arrived at the right rung having spent more
// than it saved. (Measured before 2026-12-10, when data above a QAM16-3/4
// ceiling began opening at QAM16-3/4 and climbing; a sweep now measures that.)
//
// So the default is chosen by measurement, over the SNRs a station actually
// meets rather than the ones that make a point.
func TestWhichCeilingShouldBeTheDefault(t *testing.T) {
	if os.Getenv("STERNA_CEILING_SWEEP") == "" {
		t.Skip("set STERNA_CEILING_SWEEP=1 to choose the default ceiling by measurement")
	}
	requireRealtime(t, "QAM64-3/4", 0)

	const payload = 2048
	// No zero: SNRdB 0 means no noise at all, not a channel at 0 dB.
	snrs := []float64{-3, 1, 3, 9, 15}
	ceilings := []string{"QPSK-1/2", "QPSK-3/4", "QAM16-3/4", "QAM64-3/4"}

	totals := map[string]float64{}
	failures := map[string]int{}
	var out []string
	for _, snr := range snrs {
		for _, ceil := range ceilings {
			r := transferAsym(t, snr, true, ceil, ceil, payload, 240*time.Second)
			t.Logf("ceiling %-10s %s", ceil, r)
			out = append(out, fmt.Sprintf("ceiling %-10s %s", ceil, r))
			totals[ceil] += r.goodput()
			if !r.completed {
				failures[ceil]++
			}
		}
	}
	t.Log("\n--- ceiling sweep ---\n" + joinLines(out))
	for _, c := range ceilings {
		t.Logf("%-10s mean %6.0f bit/s over %d points, %d failed",
			c, totals[c]/float64(len(snrs)), len(snrs), failures[c])
	}
}

// Frames that follow the ladder, measured against frames that do not, on one
// harness and in one run.
//
// The A/B needs no build flag: setting the block count explicitly is exactly
// what tells the waveform an operator has chosen a frame size, so its
// preference stops moving and the session goes back to cutting every frame for
// the rung it started at. That is the old behaviour, reproduced through a
// supported path rather than a special case.
func TestFramesFollowingTheLadderBeatFixedSizing(t *testing.T) {
	if os.Getenv("STERNA_ADAPT_SWEEP") == "" {
		t.Skip("set STERNA_ADAPT_SWEEP=1 to re-measure frame sizing")
	}
	requireRealtime(t, "QAM64-3/4", 0)

	const runs = 3
	for _, snr := range []float64{-3, 3} {
		var follow, fixed float64
		for i := 0; i < runs; i++ {
			a := transfer(t, snr, true, "QAM64-3/4", 2048, 240*time.Second)
			t.Logf("follows the ladder: %s", a)
			follow += a.goodput()

			b := transferTuned(t, snr, true, "QAM64-3/4", 2048, 240*time.Second,
				func(w *ofdm.Waveform) { w.SetPayloadBlocks(31) })
			t.Logf("fixed at 31 blocks: %s", b)
			fixed += b.goodput()
		}
		t.Logf("=== %.0f dB: following the ladder %.0f bit/s, fixed %.0f bit/s over %d runs each",
			snr, follow/runs, fixed/runs, runs)
	}
}
