package arq

import "log/slog"

// Retry-driven rate control.
//
// The measured crossover between adjacent code rates sits at roughly 85-90%
// first-try frame success (measured in the maintainer's out-of-tree research
// notes): above it the faster mode wins by 20-25%, below it the more robust
// mode wins by up to an order of magnitude. First-try success is exactly what
// the session already learns from each group's first acknowledgement, so the
// controller needs no channel estimator at all. It observes the thing it is
// trying to optimise rather than a proxy for it, and it keeps working where
// the estimator runs out: the phy measures SNR over the 43 ms of reference
// symbols at the head of a burst, so a path that fades within the frame is
// invisible to it.
//
// The ACK stays a measurement, never a command (the EGPRS-grounded decision
// of Part VII of the maintainer's out-of-tree research report): the
// *transmitting* station observes its own outcomes and picks its own transmit
// mode. No coordination is needed — every frame's header names its own mode,
// so the far receiver follows along frame by frame, and a retransmission may
// go out a rung lower than the transmission it repeats.

// ModeStepper is an optional Transceiver capability: a modem with an ordered
// ladder of modes that can be stepped between transmissions. TxMode reports
// "" when there is no ladder, which disables the controller even when the
// capability's methods exist.
type ModeStepper interface {
	TxMode() string
	StepDown() bool
	StepUp() bool
}

// AckRungCapper is an optional Transceiver capability: run a send with the
// transmit rung held no higher than the rung the far station's data most
// recently decoded at. The session wraps its one acknowledgement send in it.
//
// Why the ack path needs its own rung control at all: everything in the rater
// above observes the fate of frames THIS station sent as bulk data, and a
// station that is only receiving sends none, so its rater never moves and its
// acknowledgements go out at the operator's ceiling. On a marginal link that
// is the rung least likely to reach the caller, and the caller's retry budget
// is spent before the rater's own stale-frame step-down can fire. Capping the
// ack to the rung we could actually decode the caller at is the forward
// evidence used for the reverse frame — imperfect, but it is the evidence in
// hand, and it turns a measured 26% acknowledgement into a near-certain one.
//
// The ordering knowledge stays with the modem that owns the ladder; a modem
// without the capability leaves the ack at the current rung, which is the
// behaviour before this existed.
type AckRungCapper interface {
	AtRxCappedRung(fn func() error) error
}

const (
	// rateStepDownBelow is the first-try success rate under which the next
	// rung down earns its keep. From measurement, not theory: the goodput
	// surfaces cross between 83% and 93% across every payload size tested.
	rateStepDownBelow = 0.85
	// rateMinSample is how many first-try frames the controller wants before
	// it trusts a ratio. Eight frames resolve 85% from 100% while still
	// reacting within two or three groups at the default window.
	rateMinSample = 8
	// rateProbeAfter is the clean run that earns an attempt at the next rung
	// up, and the value the requirement returns to after a probe succeeds.
	// While a session is opening below its ceiling one clean group earns it
	// instead (rateOpenGroup).
	rateProbeAfter = 16
	// rateOpenGroup is how many frames at the current rung one group's first
	// transmission must put on the air, all confirmed by its reply, to earn
	// the next rung while the session is opening (see begin). Two, because
	// the shipped window is four and the poll goes one rung down until the
	// rung has earned it, which leaves three at the rung; a lone frame earns
	// nothing, or a run of short stop-and-wait replies would climb on frames
	// that say little about a full one.
	//
	// Why a group and not today's sixteen frames: 2000 bytes is about five
	// 448-byte frames and 8000 bytes about eighteen, so a session opening
	// below its ceiling with the ordinary cadence would end before it had
	// earned one probe, and the opening would cost every transfer the ceiling
	// it was configured for.
	rateOpenGroup = 2
	// rateOpenJudge is how many frames at a rung reached by the opening climb
	// decide it. One lost frame is not a verdict on a rung that the far end
	// may decode most of the time, and two is the fewest that can say "under
	// half".
	rateOpenJudge = 2
	// rateProbeAfterSilence is the clean run that earns a probe when the step
	// down was caused by silence rather than by a rung failing.
	//
	// The two are not the same evidence and must not cost the same to undo. A
	// quality step-down happened because first-try success fell below
	// rateStepDownBelow over a real sample: the rung was measured and found
	// wanting. A silence step-down happened because one transmission drew no
	// reply at all, which is equally consistent with our own acknowledgement
	// being the frame that was lost -- the comment on `silence` says exactly
	// that, and offers "the clean run brings the mode back" as the
	// compensation.
	//
	// On a typical Winlink message that compensation cannot operate. Measured
	// 2026-09-04 over real RF: a 5500-byte message with a 5 KB attachment is
	// about 19 frames at QAM16-1/2. It stepped down once on silence, then ran
	// 1.00/4 -- flawless -- and never accumulated the 16 clean frames needed
	// to climb back, finishing at 96 B/s where the same radios had just done
	// 195 B/s at the rung above. The clean run cannot bring the mode back
	// inside a transfer shorter than the clean run.
	//
	// rateMinSample is the number this controller already treats as "enough
	// to judge a rung", so it is the honest floor: enough evidence to probe,
	// and no more than the design already demands elsewhere.
	rateProbeAfterSilence = rateMinSample
	// rateProbeCap bounds the exponential backoff of failed probes, so a
	// long session on a stable channel still re-probes occasionally rather
	// than never.
	rateProbeCap = 128
	// staleBeforeStepDown is how many already-delivered frames must arrive
	// before an answering station concludes that its own transmissions are
	// not getting through.
	//
	// One is not evidence: a sender's retry can cross our acknowledgement in
	// flight, and treating that as a failure would step a healthy link down
	// for nothing. Two in a row without an intervening new frame is, because
	// the second means our reply and the retry that followed it both went
	// unheard.
	staleBeforeStepDown = 2
	// pollAtRungAfter is the clean run a rung must earn with this peer before
	// a group's polled frame goes out at it; until then the poll goes one rung
	// down (Session.groupRungs). rateMinSample, because that is the number
	// this controller already treats as enough to judge a rung — and it is
	// the run that confirms a probe, so for a rung that arrives with no run
	// of its own a probe's trial and its poll protection end together. (A
	// run survives a step down and back up — see earned — so a rung that
	// returns with part of one carries its polls sooner than its probe is
	// confirmed.)
	pollAtRungAfter = rateMinSample
)

// Why an answering station needs its own failure signal at all.
//
// Everything above observes outcomes of frames *we* sent as bulk data. A
// station that is only receiving never sends any, so its rater never observes
// anything and it transmits its acknowledgements at the ceiling its operator
// configured, forever, however deaf that leaves the far end. Measured on the
// simulated channel: with both stations at a QAM64-3/4 ceiling a call at -3 dB
// failed outright, and moving only the *answering* station to QPSK-1/2 carried
// the same transfer at 1519 bit/s. The caller's own ladder walking down could
// not fix it, because what was unheard was the answer.
//
// The signal it needs is already in the receive path and already understood
// there: a data frame we have delivered before, or a repeated CONNECT for a
// session we are already in, means the far end never heard our reply. Both
// sites named that cause in a comment long before anything acted on it. So an
// answering station steps its own ladder down on repetition, which keeps rate
// control exactly what the note at the top of this file says it is -- each
// station observing its own outcomes, never being commanded by the other.

// Where a session's data opens, and why it is QAM16-3/4 and not the bottom.
//
// The two directions do not cost the same: a rung too high is only found by a
// group that fails, and a group whose poll dies draws no reply and costs its
// whole timeout, while a rung too low costs the rate difference over a few
// frames. Measured on the air 2026-11-14 at a QAM64-3/4 ceiling: one direction
// decoded 0 of 25 QAM64 frames, every session opened there, and each
// unanswered transmission cost 6-24 s from its keyup to its repeat (23-24 s
// for a group of four), one to three of them per transfer. The poll one
// rung down (groupRungs) did not save it, because that rung was QAM64-1/2 and
// dead too. So above a QAM16-3/4 ceiling a session opens at QAM16-3/4 and
// climbs by the group while it is young (begin, climb).
//
// Not at the bottom. Slow start from the bottom was tried in August and taken
// out (docs/DEAD-ENDS.md): frames did not follow the ladder then, so 2048
// bytes became two enormous BPSK-1/2 frames, and even now that chunks follow
// the rung (PayloadHint) a Send is cut once at the rung current when it
// arrives, so a bottom start cuts the first 4096 bytes into the smallest
// chunks the ladder has. QAM16-3/4 is the shipped -mode: the rung every
// default station already opens at, with its poll one rung down, and so a rung
// no station can be worse off opening at than it is today. At or below that
// ceiling nothing here changes anything — see begin.

// rater walks the mode ladder on retry statistics alone.
type rater struct {
	st      ModeStepper
	sent    int  // first-try frames observed at the current rung
	ok      int  // of those, confirmed by the group's first reply
	clean   int  // consecutive first-try successes
	need    int  // clean run required before the next upward probe
	probing bool // the current rung is an upward probe on trial
	quiet   int  // consecutive unanswered transmissions; see silence
	// opening is set by begin when a session opens below its ceiling, and
	// lasts until the session's first first-try loss, first silence, first
	// ordinary probe, or the ceiling: while it lasts one clean group climbs.
	opening bool
	// trial is a rung the opening climb has stepped up to and not yet judged
	// (rateOpenJudge). It implies probing; an ordinary probe never sets it.
	trial bool
	// from is the rung the last opening climb stepped up from: where a trial
	// that fails goes back to, and the rung the poll stays at, or under, until
	// the rung above has earned its own (groupRungs). Empty whenever no
	// opening climb is in effect, which is always at or below a QAM16-3/4
	// ceiling, and then every rule here is the one that was here before.
	from string
	// names is the ladder bottom-first, enumerated once. See ladderNames.
	names []string
	// seen is what each rung has done for us on this path, which the counters
	// above deliberately forget: they are cleared on every step, so a rung
	// that failed badly a moment ago is re-probed as though it never had.
	//
	// Groundwork rather than decoration. Minstrel's retry chain — the shape
	// this project's prior-art review recommends adopting — is built on
	// exactly this: a success probability per rate, from which it picks the
	// best-throughput rate, the next best, and the best-probability rate,
	// instead of walking the ladder one rung at a time. Only a silent group's
	// retreat (bestBelow) chooses a rung from this table so far.
	//
	// Bounded by the ladder, so eight entries at most.
	seen map[string]modeStat
	// earned is, per rung, the run of consecutive frames that went out at
	// that rung in a group's first transmission and were confirmed by that
	// transmission's reply. A frame the reply reported missing ends the run,
	// and so does a transmission whose polled frame went at the rung and drew
	// no reply at all (spoil). It describes this peer and is forgotten with
	// seen. A rung whose run has reached pollAtRungAfter carries its own polls.
	//
	// Not the ladder's clean counter, which it resembles: that one is reset on
	// every step and counts only the current rung, where this has to survive
	// a step down and back up, and has to count the frames that went one rung
	// under the current one — those are how the rung below earns its run
	// while the current one is being tried.
	earned map[string]int
}

// tally is how many frames of one group's first transmission went at one
// rung, and how many of them its reply confirmed.
type tally struct{ sent, ok int }

// modeStat is one rung's recent record on the current path.
type modeStat struct {
	// prob is an exponentially weighted first-try frame success rate. The
	// weight is Minstrel's: a quarter to the new sample, three quarters to
	// history, which is slow enough not to chase one bad group and fast
	// enough to follow a path that has genuinely changed.
	prob float64
	// groups counts what has been folded in, so "never tried" stays
	// distinguishable from "tried and hopeless". A rate controller that
	// cannot tell those apart will avoid a rung it has never measured.
	groups int
}

// modeStatWeight is the share of a new observation in the running estimate.
// Minstrel uses 25 % per 100 ms window; a group here plays the part of a
// window.
const modeStatWeight = 0.25

func newRater(st ModeStepper) *rater {
	return &rater{st: st, need: rateProbeAfter, seen: map[string]modeStat{}, earned: map[string]int{}}
}

// note folds one group's first-try outcome into the current rung's record.
func (r *rater) note(mode string, sent, ok int) {
	if mode == "" || sent <= 0 {
		return
	}
	s := r.seen[mode]
	sample := float64(ok) / float64(sent)
	if s.groups == 0 {
		s.prob = sample // nothing to average against yet
	} else {
		s.prob = modeStatWeight*sample + (1-modeStatWeight)*s.prob
	}
	s.groups++
	r.seen[mode] = s
}

// forget drops what was learnt about the rungs.
//
// Called when a session ends, because the table describes a *path* and the
// next session is very likely a different one. Carrying one peer's numbers
// into a conversation with another would be worse than having none: the
// controller would act confidently on a measurement of somebody else's
// radio. Per-peer tables are the right answer eventually and belong with the
// heard-list and path-sounding work, which already keys on callsign.
//
// begin calls it too, as a session opens below a ceiling above QAM16-3/4.
func (r *rater) forget() {
	clear(r.seen)
	clear(r.earned)
}

// openingRungIndex is where a session's data opens when the ceiling is above
// it: QAM16-3/4, counted from the most robust rung as RungReporter counts
// (0 = BPSK-1/2). An absolute index and not a position on the ladder this
// station can reach, because a short -max-transmit takes the bottom rungs off
// that ladder, and a position would then name a higher rung — QAM64-1/2, the
// rung that drew the silences this exists to avoid. Why this rung is in the
// note above rater.
const openingRungIndex = 4

// begin is called as a session starts — by the calling station before its
// first CONNECT, by the answering station once its accepting CONNACK has gone
// — and puts data on the opening rung when the ceiling is above it.
//
// abs reports the absolute index of the current transmit rung (RungReporter).
// Without it, or at a ceiling at or below the opening rung, begin does
// nothing at all: the session opens where the last one ended, with the
// counters it left, exactly as before begin existed. That is deliberate. The
// shipped ceiling is QAM16-3/4, and a reset between sessions there is a
// behaviour change for every station with no measurement behind it yet.
//
// Above it the session's record starts empty — the last session's rung and
// counters described somebody else's radio. On the calling station the
// handshake that follows borrows the calling rung and gives back this one
// (atTheCallingRung); on the answering station the CONNACK has already gone.
//
// Where -max-transmit has taken every rung up to the opening one off the
// ladder, the session opens at the most robust rung that is left.
func (r *rater) begin(log *slog.Logger, abs func() (int, bool)) {
	if abs == nil {
		return
	}
	at, ok := abs()
	if !ok {
		return
	}
	names := r.ladderNames()
	cur, pos := r.st.TxMode(), -1
	for i, n := range names {
		if n == cur {
			pos = i
		}
	}
	if pos < 0 {
		return
	}
	bottom := at - pos // the absolute index of the lowest rung this station can reach
	if bottom+len(names)-1 <= openingRungIndex {
		return // the ceiling is at or below the opening rung
	}
	r.forget()
	r.reset()
	r.need = rateProbeAfter
	r.probing, r.trial, r.from = false, false, ""
	r.quiet = 0
	// A ladder whose reachable bottom is above the opening rung opens at that
	// bottom: as robust as this station can transmit.
	target := names[max(0, openingRungIndex-bottom)]
	if !r.jumpTo(target) {
		r.opening = false
		log.Warn("rate control: could not reach the opening rung", "mode", r.st.TxMode(), "want", target)
		return
	}
	// Nothing to climb on a ladder -max-transmit has cut to its ceiling.
	r.opening = target != names[len(names)-1]
	log.Info("rate control: session opens", "mode", target, "ceiling", names[len(names)-1])
}

// heldRung is where the ladder stood and what the controller was counting as
// a call began (hold), for a call that opens no session to give back.
//
// As it began means after begin: at a ceiling of QAM16-3/4 or under that is
// the rung and the counters the station held before the call, and above it
// the opening rung with the record cleared, which is where the call's first
// CONNECT went out from and where the next call would start anyway.
type heldRung struct {
	mode                  string
	sent, ok, clean, need int
	quiet                 int
	probing, opening      bool
	trial                 bool
	from                  string
	taken                 bool
}

// hold notes the rung and the counters as a call begins, after begin.
func (r *rater) hold() heldRung {
	return heldRung{mode: r.st.TxMode(), sent: r.sent, ok: r.ok, clean: r.clean, need: r.need,
		quiet: r.quiet, probing: r.probing, opening: r.opening, trial: r.trial, from: r.from, taken: true}
}

// giveBack undoes what a call's unanswered CONNECTs did to the ladder, when
// the call has ended with no session.
//
// Each unanswered CONNECT is a silence (see silence), and four of them walk a
// QAM16-3/4 ceiling to the bottom. That is right while the call may still be
// answered: the session then opens low, on a path that has just lost
// CONNECTs. A call nobody answered left the ladder there, and at a ceiling of
// QAM16-3/4 or under nothing else moves it between sessions (begin), so the
// next session, with whatever station, opened at BPSK-1/2 and had to climb.
// Nobody answering is most often nobody there, which says nothing about the
// path to the next station called; a lengthened lead is given back the same
// way, for the same reason (restoreLead).
//
// Measured 2026-12-27 (internal/link, TestCallRungAB: two stations at the
// shipped defaults in the link simulator, a call to a station that is there
// made after one to a station that is not, 20 an arm, both arms with every
// CONNECT at the calling rung, which a call's fifth and sixth are not: that
// change was reverted, 2026-12-28, and the second call's first attempt, the
// one that connects on a clean path, goes at the calling rung either way). A clean path, then 1024 bytes: left at the bottom, data
// opened at BPSK-1/2 and took a median 26.1 s (25.6 to 27.5); given back, it
// opened at QAM16-3/4 and took 3.8 s (3.7 to 4.3), as from a station just
// started. Mains hum at +1 dB, where a call takes one to six attempts, then
// 256 bytes: 19 and 17 of 20 calls connected, 16 of 19 and 15 of 17 sessions
// delivered the bytes, in a median 53.1 s (8.6 to 148.1) and 23.6 s (3.3 to
// 33.1). Hum at +2 dB, where few calls connect: 9 and 7 of 20, 5 of 9 and 2
// of 7 delivered.
//
// The record of rungs (seen, earned) is not touched: a silence never writes
// it.
func (r *rater) giveBack(log *slog.Logger, h heldRung) {
	if !h.taken {
		return
	}
	if from := r.st.TxMode(); from != h.mode && r.jumpTo(h.mode) {
		log.Info("rate control: the call opened no session, back to the rung it began at",
			"mode", h.mode, "from", from)
	}
	r.sent, r.ok, r.clean, r.need, r.quiet = h.sent, h.ok, h.clean, h.need, h.quiet
	r.probing, r.opening, r.trial, r.from = h.probing, h.opening, h.trial, h.from
}

// climb steps up one rung during the opening and puts it on trial. A refusal
// is the ceiling, and ends the opening.
func (r *rater) climb(log *slog.Logger) {
	prev := r.st.TxMode()
	if !r.st.StepUp() {
		r.opening = false
		return
	}
	r.from = prev
	r.probing, r.trial = true, true
	r.reset()
	log.Info("rate control: opening, probing up", "mode", r.st.TxMode(), "from", prev)
}

// retreat ends an opening trial that failed, on its frames or by silence:
// back to the rung it left, and the next probe has to earn twice the run, as
// an ordinary probe that fails does. Not the one-rung StepDown an ordinary
// probe takes, because the ladder may have been carried up past the rung by
// nothing at all, and the rung it left is the one this session has evidence
// for.
func (r *rater) retreat(log *slog.Logger, why string) {
	back := r.from
	if r.jumpTo(back) {
		log.Info("rate control: opening probe failed, going back", "mode", back, "why", why)
	}
	r.need = min(r.need*2, rateProbeCap)
	r.probing, r.trial, r.opening, r.from = false, false, false, ""
	r.reset()
}

// climbedFrom is the rung the opening climb last stepped up from, or "".
func (r *rater) climbedFrom() string { return r.from }

// onOpeningTrial reports a rung reached by the opening climb not yet judged.
func (r *rater) onOpeningTrial() bool { return r.trial }

// dropped is a group's last attempt taking the ladder to the calling rung
// (dropToCallingRung): whatever the opening was doing is over. probing is
// cleared only for an opening trial, so an ordinary probe keeps the flag it
// had before this existed.
func (r *rater) dropped() {
	r.reset()
	if r.trial {
		r.probing = false
	}
	r.trial, r.opening, r.from = false, false, ""
}

// settle runs as a session ends. A rung the opening climb reached and never
// judged has no evidence behind it, and the ladder rests where the session
// left it — the rung a CQ or a relayed frame goes at until the next session
// begins — so it goes back to the rung it was climbed from. Otherwise nothing
// moves, as before.
func (r *rater) settle() {
	if r.trial {
		r.jumpTo(r.from)
		r.probing = false
		r.reset()
	}
	r.trial, r.opening, r.from = false, false, ""
}

// proven reports whether a rung has earned its own polls with this peer.
func (r *rater) proven(mode string) bool {
	return r.earned[mode] >= pollAtRungAfter
}

// spoil ends a rung's clean run because a transmission whose polled frame went
// at that rung drew no reply. The silence cannot say whether the poll or our
// peer's answer was lost, so it is taken against the poll's rung — the rung
// the next poll must then not be trusted to.
func (r *rater) spoil(mode string) {
	if mode != "" {
		r.earned[mode] = 0
	}
}

// observeGroup folds in one group's first reply, with each frame credited to
// the rung it actually went at. byRung is keyed by that rung; cur is the
// transmit rung the group went out on, the only rung the ladder's counters
// describe.
//
// Why it has to split rather than call observe with the group's totals: a
// poll answered one rung down says nothing about the rung above it. Counted
// there, it would let a rung the path cannot carry earn the clean run that
// probes above it, and a lowered repeat that got through would hide the
// failure of the copy before it. So the frames at the current rung move the
// ladder exactly as observe always has; every other rung is credited in its
// own record and nowhere else — which also gives a later silence a measured
// rung to retreat to (bestBelow).
func (r *rater) observeGroup(log *slog.Logger, cur string, byRung map[string]tally) {
	for mode, t := range byRung {
		if t.sent <= 0 {
			continue
		}
		if t.ok > 0 {
			r.quiet = 0 // the far end answered: whatever silence was running is over
		}
		if t.ok == t.sent {
			r.earned[mode] += t.sent
		} else {
			r.earned[mode] = 0
		}
		if mode != cur {
			r.note(mode, t.sent, t.ok)
		}
	}
	at := byRung[cur]
	if at.sent <= 0 {
		return // nothing went at the current rung, so nothing is learnt about it
	}
	if cur != r.st.TxMode() {
		// The ladder moved while the reply was awaited: an answering-side
		// step (dispatch, on a link carrying traffic both ways) runs inside
		// the wait. Credit the rung the frames went at, and leave the
		// counters of the rung now current alone — they describe a rung this
		// group never touched.
		r.note(cur, at.sent, at.ok)
		return
	}
	r.observe(log, at.sent, at.ok)
}

// record reports what each rung has done on this path, for diagnostics.
func (r *rater) record() map[string]modeStat {
	out := make(map[string]modeStat, len(r.seen))
	for k, v := range r.seen {
		out[k] = v
	}
	return out
}

// observe folds in one group's first-attempt outcome: sent frames went out,
// ok of them were confirmed by the first reply.
func (r *rater) observe(log *slog.Logger, sent, ok int) {
	if ok > 0 {
		// The far end answered, so whatever run of silence was accumulating
		// was not the path going away. Only *consecutive* misses count.
		r.quiet = 0
	}
	// Before anything moves the ladder, credit the rung this outcome was
	// actually measured at — after a step it would be attributed to the wrong
	// one, which is the bug this ordering exists to avoid.
	r.note(r.st.TxMode(), sent, ok)

	r.sent += sent
	r.ok += ok
	if ok == sent {
		r.clean += sent
	} else {
		r.clean = 0
		// Ahead of every branch below, each of which returns: the first loss
		// ends the opening however it is judged.
		r.opening = false
	}

	if r.trial {
		// A rung the opening climb reached, judged on every frame sent at it
		// since the step. Not on today's any-loss rule: alder->birch carried
		// QAM64-3/4 at about 0.7-0.8 first-try on 2026-11-14 and still won, so
		// a rung the path mostly carries is kept and the step-down rule below
		// judges it from here.
		switch {
		case r.sent < rateOpenJudge:
			return
		case 2*r.ok < r.sent:
			r.retreat(log, "under half confirmed")
			return
		case r.ok == r.sent:
			r.probing, r.trial = false, false
			r.need = rateProbeAfter
			log.Info("rate control: probe confirmed", "mode", r.st.TxMode())
			if r.opening {
				r.climb(log)
			}
			return
		default:
			// Carried in part. Keep it, and the counters, so the step-down
			// rule judges the rung on what it has done; from stays, so the
			// poll does not ride a rung that has not earned it.
			r.probing, r.trial, r.opening = false, false, false
			r.need = rateProbeAfter
			log.Info("rate control: probe carried in part, keeping the rung", "mode", r.st.TxMode(),
				"first_try_ok", r.ok, "of", r.sent)
			return
		}
	}

	if r.probing {
		if ok < sent {
			// The rung above was tried and the channel said no. Back down
			// and double the clean run the next attempt has to earn, so a
			// channel sitting just under a boundary is not probed at every
			// opportunity forever.
			if r.st.StepDown() {
				log.Info("rate control: probe failed, stepping back down",
					"mode", r.st.TxMode(), "first_try_ok", ok, "of", sent)
			}
			r.probing = false // or the confirm branch fires on the wrong rung
			r.need = min(r.need*2, rateProbeCap)
			r.reset()
			return
		}
		if r.clean >= rateMinSample {
			// The probe held for a real sample: this rung is the new normal.
			r.probing = false
			r.need = rateProbeAfter
			log.Info("rate control: probe confirmed", "mode", r.st.TxMode())
		}
		return
	}

	if r.sent >= rateMinSample && float64(r.ok) < rateStepDownBelow*float64(r.sent) {
		if r.st.StepDown() {
			log.Info("rate control: stepping down",
				"mode", r.st.TxMode(), "first_try_ok", r.ok, "of", r.sent)
		}
		r.opening, r.from = false, ""
		r.reset()
		return
	}

	if r.opening && sent >= rateOpenGroup && ok == sent {
		// This group's own frames at the rung, not the run: a run of lone
		// frames adds up without any of them saying what a full group does.
		r.climb(log)
		return
	}

	if r.clean >= r.need && r.st.StepUp() {
		r.probing = true
		// An ordinary probe carries nothing of the opening: its poll, its
		// lone frames and its verdict are the rules that were here before.
		r.opening, r.from = false, ""
		log.Info("rate control: probing up", "mode", r.st.TxMode(),
			"after_clean", r.clean)
		r.reset()
	}
}

// silence is a transmission that drew no reply at all. That is the failure
// that kills sessions — a mode the far end cannot demodulate loses every
// retry and the link is declared dead having never moved a byte, which is
// exactly what the first mode sweep measured for every rate-3/4 mode. On a
// cold session, or on a rung with no record of working and no measured rung
// below it, each silent attempt steps down once, so the retries walk the
// ladder instead of burning themselves out on a dead rung. Otherwise it is
// not one step a silence: a rung that has been carrying its groups is given a
// second consecutive miss before the ladder moves (strikesAllowed), and a
// session that has measured a good rung below goes straight to it, over the
// rungs between (bestBelow). Stepping down when the real cause was our own
// missed acknowledgement costs airtime on the next group and nothing else;
// the clean run brings the mode back.
//
// The walk is bounded by the group's retry budget rather than by a count of
// steps, and a group whose budget runs out gets one final attempt whether or
// not the walk has reached the bottom: at the calling rung from above it, and
// otherwise at the rung already held, the calling rung or the bottom, because
// dropToCallingRung never leaves the ladder higher than it found it. See
// sendChunks, which is where the two halves meet. A session with no rater
// (Adapt off, or a modem with no mode ladder) runs none of this: its groups
// get the same budget and the same final attempt, all at the one mode it
// has.
//
// It walks all the way to the bottom rung, and an attempt to stop it one above
// was tried and refuted — see docs/DEAD-ENDS.md. The reasoning was good: the
// handshake deliberately avoids the bottom, the eval grid has BPSK-1/2
// dominated at every SNR it measures, and on the air a bring-up test decoded 6
// of 6 at QPSK-1/2 where BPSK-1/2 managed 1 of 18. The measurement disagreed
// anyway. Blocking the descent took the session test from 18 passes in 20 to
// 10, so whatever the grid says about a frame in isolation, having that rung
// available is worth something to a struggling exchange.
func (r *rater) silence(log *slog.Logger) {
	// One unanswered transmission is not evidence about the channel.
	// Interactive traffic — Winlink's B2F handshake, a chat client, any
	// turn-taking protocol — sends tiny frames with an application-level
	// turnaround between them, and an ack that misses its window there says
	// nothing about whether the rung is carryable. Descending on a single
	// miss cost a real Winlink session four rungs on 2026-08-18: it fell from
	// QAM16-3/4 to BPSK-1/2 and then completed at 1.00 first-try success on
	// every rung it used, on a path measured minutes earlier at 210 B/s. The
	// channel was never the problem; the traffic shape was.
	//
	// 802.11's ARF and AARF both require two consecutive failures before
	// falling back, for this exact reason. So do we.
	//
	// Except on a rung the opening climb has just reached: it has no record to
	// defend, and the rung it left was answered a group ago. One strike.
	r.opening = false
	if r.trial {
		r.quiet = 0
		r.retreat(log, "no reply")
		return
	}
	r.quiet++
	if r.quiet < r.strikesAllowed() {
		log.Debug("rate control: unanswered, holding the rung",
			"mode", r.st.TxMode(), "consecutive", r.quiet)
		return
	}
	r.quiet = 0

	from := r.st.TxMode()
	if target, ok := r.bestBelow(from); ok {
		// The session has already measured a rung below this one that works.
		// Go straight to it rather than spending a retry on every rung in
		// between — a group that has just drawn silence is paying for each
		// attempt in airtime and in the peer's patience, and the rungs
		// between here and the known-good one are exactly the ones this
		// session has evidence against or no evidence for. This is the
		// staged retreat the prior-art review recommended (Minstrel's chain
		// jumps to its best-probability rate; it does not visit every rate
		// on the way), scoped to what this session has itself measured.
		//
		// With no usable statistics — the start of a session, or a path
		// where nothing has worked yet — this falls through to the one-rung
		// walk below, which is the discovery behaviour and stays exactly as
		// it was.
		if r.jumpTo(target) {
			log.Info("rate control: no reply, retreating to the measured rung",
				"from", from, "mode", target)
			r.probing = false
			r.from = ""
			r.reset()
			return
		}
	}
	if r.st.StepDown() {
		log.Info("rate control: no reply, stepping down", "mode", r.st.TxMode())
	}
	r.probing = false
	r.from = ""
	// Silence said nothing about this rung, so make it cheap to undo. A
	// quality step-down keeps the full clean run, and a probe that then fails
	// still doubles its way back up to rateProbeCap, so a channel genuinely
	// sitting under a boundary is not probed forever.
	r.need = rateProbeAfterSilence
	r.reset()
}

// retreatProb is how reliable a rung's record must be before a silent group
// retreats straight to it. Deliberately strict: a retreat target is chosen
// precisely when the link is failing, and jumping to a rung that itself only
// half-works trades a known problem for a suspected one. Below it, the
// one-rung walk resumes and discovery does its own work.
const retreatProb = 0.85

// silenceBeforeStepDown is how many *consecutive* unanswered transmissions it
// takes to move the ladder down off a rung that has been working. Any reply
// at all resets the count, so this bounds how much a turn-taking protocol can
// be mistaken for a failing path.
const silenceBeforeStepDown = 2

// provenEnough is the record a rung needs before one missed ack is treated as
// noise rather than news.
const provenEnough = 0.5

// strikesAllowed decides how much doubt the current rung has earned.
//
// A rung that has carried groups in this session gets two consecutive misses
// before the ladder moves: it has demonstrated the channel can hold it, so a
// single unanswered frame is more likely to be the traffic pattern than the
// path (see silence). A rung with no record — the opening of a session, or
// one the channel has never accepted — gets one, because there is nothing to
// defend and hesitating there is what kills a link that genuinely cannot
// reach the far end. That asymmetry is the whole point: patience where it is
// earned, speed where it is not.
func (r *rater) strikesAllowed() int {
	if s, ok := r.seen[r.st.TxMode()]; ok && s.groups > 0 && s.prob >= provenEnough {
		return silenceBeforeStepDown
	}
	return 1
}

// bestBelow picks the highest rung strictly below the current one whose
// measured first-try success clears retreatProb. Highest, because the ladder
// is ordered by throughput and the point of measuring was to keep as much of
// it as the path allows.
func (r *rater) bestBelow(from string) (string, bool) {
	// Nothing measured means nothing to retreat to — and, as importantly, no
	// reason to walk the ladder enumerating names. A cold session makes
	// exactly the same StepDown calls the pre-statistics code made, which is
	// a guarantee the cold-start test pins.
	if len(r.seen) == 0 {
		return "", false
	}
	names := r.ladderNames()
	fromIdx := -1
	for i, n := range names {
		if n == from {
			fromIdx = i
			break
		}
	}
	if fromIdx <= 0 {
		return "", false
	}
	for i := fromIdx - 1; i >= 0; i-- {
		if s, ok := r.seen[names[i]]; ok && s.groups > 0 && s.prob >= retreatProb {
			return names[i], true
		}
	}
	return "", false
}

// ladderNames enumerates the ladder bottom-first by walking it, restoring the
// rung it started on. Cached after the first call: the ladder is fixed at
// construction, and walking it costs StepDown/StepUp calls the transmit path
// should not repeat per retry.
func (r *rater) ladderNames() []string {
	if r.names != nil {
		return r.names
	}
	start := r.st.TxMode()
	for r.st.StepDown() {
	}
	names := []string{r.st.TxMode()}
	for r.st.StepUp() {
		names = append(names, r.st.TxMode())
	}
	// StepUp stops at the ceiling; come back down to where we started.
	for r.st.TxMode() != start {
		if !r.st.StepDown() {
			break
		}
	}
	r.names = names
	return names
}

// jumpTo walks the ladder to the named rung, in either direction. False if
// the name is not on the ladder, in which case the rung is left where the
// walk gave up — callers treat that as "no jump" and fall back to stepping.
func (r *rater) jumpTo(target string) bool {
	onLadder := false
	for _, n := range r.ladderNames() {
		if n == target {
			onLadder = true
			break
		}
	}
	if !onLadder {
		return false
	}
	for r.st.TxMode() != target {
		ti, ci := -1, -1
		for i, n := range r.ladderNames() {
			if n == target {
				ti = i
			}
			if n == r.st.TxMode() {
				ci = i
			}
		}
		if ti < ci {
			if !r.st.StepDown() {
				return false
			}
		} else {
			if !r.st.StepUp() {
				return false
			}
		}
	}
	return true
}

func (r *rater) reset() {
	r.sent, r.ok, r.clean = 0, 0, 0
}
