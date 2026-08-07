package arq

import "log/slog"

// Retry-driven rate control.
//
// The measured crossover between adjacent code rates sits at roughly 85-90%
// first-try frame success (see sterna-fec-arq-programme.md): above it the
// faster mode wins by 20-25%, below it the more robust mode wins by up to an
// order of magnitude. First-try success is exactly what the session already
// learns from each group's first acknowledgement, so the controller needs no
// channel estimator at all. It observes the thing it is trying to optimise
// rather than a proxy for it, and it keeps working where the estimator runs
// out: the phy measures SNR over the 43 ms of reference symbols at the head
// of a burst, so a path that fades within the frame is invisible to it.
//
// The ACK stays a measurement, never a command (the EGPRS-grounded decision
// of research part VII): the *transmitting* station observes its own
// outcomes and picks its own transmit mode. No coordination is needed — every
// frame's header names its own mode, so the far receiver follows along
// frame by frame, and a retransmission may go out a rung lower than the
// transmission it repeats.

// ModeStepper is an optional Transceiver capability: a modem with an ordered
// ladder of modes that can be stepped between transmissions. TxMode reports
// "" when there is no ladder, which disables the controller even when the
// capability's methods exist.
type ModeStepper interface {
	TxMode() string
	StepDown() bool
	StepUp() bool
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
	rateProbeAfter = 16
	// rateProbeCap bounds the exponential backoff of failed probes, so a
	// long session on a stable channel still re-probes occasionally rather
	// than never.
	rateProbeCap = 128
)

// rater walks the mode ladder on retry statistics alone.
type rater struct {
	st      ModeStepper
	sent    int  // first-try frames observed at the current rung
	ok      int  // of those, confirmed by the group's first reply
	clean   int  // consecutive first-try successes
	need    int  // clean run required before the next upward probe
	probing bool // the current rung is an upward probe on trial
}

func newRater(st ModeStepper) *rater {
	return &rater{st: st, need: rateProbeAfter}
}

// observe folds in one group's first-attempt outcome: sent frames went out,
// ok of them were confirmed by the first reply.
func (r *rater) observe(log *slog.Logger, sent, ok int) {
	r.sent += sent
	r.ok += ok
	if ok == sent {
		r.clean += sent
	} else {
		r.clean = 0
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
		r.reset()
		return
	}

	if r.clean >= r.need && r.st.StepUp() {
		r.probing = true
		log.Info("rate control: probing up", "mode", r.st.TxMode(),
			"after_clean", r.clean)
		r.reset()
	}
}

// silence is a transmission that drew no reply at all. That is the failure
// that kills sessions — a mode the far end cannot demodulate loses every
// retry and the link is declared dead having never moved a byte, which is
// exactly what the first mode sweep measured for every rate-3/4 mode. Each
// silent attempt steps down once, so the retries walk the ladder instead of
// burning themselves out on a dead rung. Stepping down when the real cause
// was our own missed acknowledgement costs airtime on the next group and
// nothing else; the clean run brings the mode back.
func (r *rater) silence(log *slog.Logger) {
	if r.st.StepDown() {
		log.Info("rate control: no reply, stepping down", "mode", r.st.TxMode())
	}
	r.probing = false
	r.reset()
}

func (r *rater) reset() {
	r.sent, r.ok, r.clean = 0, 0, 0
}
