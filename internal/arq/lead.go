package arq

import "time"

// LeadStretcher is an optional Transceiver capability: the carrier a station
// holds between keying and modulation, which the session lengthens when the
// far station keeps missing replies it had every chance to decode.
//
// Why the reply path needs this at all: a half-duplex radio cannot hear for a
// moment after its own transmission, and every reply in this protocol follows
// the far station's own transmission. If our preamble arrives inside that gap
// it is not received, however strong it is, so the frame is lost outright
// rather than degraded. Measured 2026-09-25 on the bench pair: one radio could
// not hear for a median 0.65 s after the end of its own audio (0.60-0.70 s
// over 18 keyups), while its peer's replies began 0.55-0.84 s after it. Most
// of that gap is the radio's carrier still on the air (0.50-0.55 s past its
// audio, in both ends' captures; the modem had already unkeyed), then about
// 0.15 s for its receiver. The tail reads as FM quieting at the far end, below
// the squelch floor, so carrier sense cannot see it either. Only the replies
// that began more than about 120 ms after the radio could hear again were
// decoded; the rest vanished, so the caller retried its call and then its data
// until the budget ran out, on a link with 24 dB of SNR in the direction the
// replies were unheard from.
//
// The rate controller cannot fix that and reads it as a bad channel: it
// stepped the acknowledgements all the way down to BPSK-1/2 and they still did
// not arrive, because the rung was never the problem. Holding carrier longer
// before the preamble is what moves it past the gap. A 900 ms lead made the
// same pair pass in both directions.
//
// The owner of the carrier bounds it: SetLeadTime clamps to the operator's
// configured delay below and to a hard cap above, and returns what took effect.
type LeadStretcher interface {
	LeadTime() time.Duration
	SetLeadTime(d time.Duration) time.Duration
}

// RungReporter is an optional Transceiver capability: where on its ladder a
// reply goes out, and where the far station's last frame arrived, as indices
// counted up from the most robust rung (0). A lost reply lengthens the lead
// only when its rung cannot be the explanation, and this is how the session
// knows which rung that was. ok is false where there is no ladder to report.
type RungReporter interface {
	TxRungIndex() (int, bool)
	AckRungIndex() (int, bool)
	RxRungIndex() (int, bool)
}

const (
	// leadStep is how much one piece of evidence lengthens the lead. Two steps
	// take the shipped 500 ms to 900 ms, which cleared the slowest radio
	// measured; small enough that a call's attempts (Retries+1, six at the
	// default) converge well before they are spent.
	leadStep = 200 * time.Millisecond

	// lostAcksBeforeStretch is how many acknowledgements in a row must go
	// unheard before the lead lengthens. More than one, because the data path
	// has evidence to spare — every group asks for a reply — and a floor-rung
	// link with a little noise loses the odd acknowledgement to the channel,
	// which a longer lead does nothing for. A repeated call is taken on one
	// piece: a caller has Retries+1 attempts in all, six at the default, and
	// waiting for a second would spend two of them per step.
	lostAcksBeforeStretch = 2

	// callingRungIndex is where atTheCallingRung puts a handshake: one rung
	// above the floor, the most robust *frame* on the ladder. A reply at or
	// below it that goes unheard was not lost to its rung.
	callingRungIndex = 1

	// leadProbeAfter is the run of heard replies at a lengthened lead that
	// earns an attempt at one step shorter, and leadProbeCap bounds its
	// doubling after a failed attempt — mirroring rateProbeAfter and
	// rateProbeCap, for the same reason: a lead learned on a bad moment should
	// not cost every later keyup for the rest of the process, and a lead that
	// is genuinely needed should not be given up on a coin toss.
	leadProbeAfter = 16
	leadProbeCap   = 128
	// leadProbeJudge is how many replies at the shorter lead must be heard
	// before it is kept. One is not enough: the measured replies started
	// anywhere in a 300 ms spread, so a lead just short of the gap still lands
	// some of them.
	leadProbeJudge = 4
)

// leadEvidence is one session's record of whether its replies are heard,
// guarded by Session.mu and cleared as each session begins.
type leadEvidence struct {
	lostAcks int // polled frames in a row that repeated one we had already answered
	heard    int // polls in a row that were not repeats, at the current lead
	// probeAfter is the heard run that earns a probe; probeFrom is the lead a
	// probe shortened from, nonzero while that probe is being judged.
	probeAfter int
	probeFrom  time.Duration
	// replySpan is how long our most recent reply took, from the frame that
	// asked for it to our unkeying. A reply that takes a large share of the
	// far station's wait may have arrived after it gave up, and its repeat is
	// then about lateness, not about its receiver.
	replySpan time.Duration
}

// beginLead sets the lead for a session with peer to what that peer was
// learned to need, or to the configured delay if nothing was learned, and
// clears the evidence the last session gathered. Called as a session starts,
// in either direction, so a second call to the same station does not have to
// rediscover its turnaround on its retry budget.
func (s *Session) beginLead(peer string) {
	s.mu.Lock()
	s.lead = leadEvidence{probeAfter: leadProbeAfter}
	d := s.leadFor.recall(callKey(peer))
	s.mu.Unlock()
	if ls, ok := s.tx.(LeadStretcher); ok {
		ls.SetLeadTime(d) // zero restores the configured delay
	}
}

// restoreLead returns the lead to the configured delay. A lengthened lead is a
// property of one peer's radio; general calls, beacons and other stations
// should not pay for it.
func (s *Session) restoreLead() {
	if ls, ok := s.tx.(LeadStretcher); ok {
		ls.SetLeadTime(0)
	}
}

// replied records how long a reply took, from the moment the frame that asked
// for it was handled to the moment ours was off the air.
func (s *Session) replied(since time.Time) {
	s.mu.Lock()
	// Never zero, which repeatIsEvidence takes for no reply yet: the clock on
	// Windows can read the same twice across a reply that took no time. One
	// over a radio always takes some; a test's need not.
	s.lead.replySpan = max(time.Since(since), 1)
	s.mu.Unlock()
}

// repeatIsEvidence reports whether a frame repeating one we already answered
// says anything about the far station's receiver. It does not when the session
// is routed — a relay's own turnaround and its repeat of a frame we also heard
// directly both look like repeats — or when our reply took so long that the
// far station may already have stopped waiting for it: half the configured
// acknowledgement timeout, the least any conforming sender waits.
func (s *Session) repeatIsEvidence() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.path.Hops) > 0 {
		return false
	}
	span := s.lead.replySpan
	return span > 0 && span <= s.cfg.AckTimeout/2
}

// robustReply reports whether our reply went out at a rung that cannot
// explain it going unheard. ack selects the acknowledgement's rung, which
// AtRxCappedRung caps at the far station's; otherwise it is a handshake answer.
//
// With a rate controller, the rate steps first: a noisy channel is the common
// reason for an unheard reply, and lengthening the lead would only slow a link
// the rate can fix. Once the reply is at the calling rung or below, the rung is
// no longer the likely reason. With the rate pinned, the rung cannot step, and
// a reply no more fragile than the frame it answered — which just crossed the
// same channel the other way — was not lost to its rung either.
func (s *Session) robustReply(ack bool) bool {
	rr, ok := s.tx.(RungReporter)
	if !ok {
		return true // no ladder: the rung is not a variable
	}
	if !ack && s.rate != nil {
		return true // atTheCallingRung sent it
	}
	idx, ok := rr.TxRungIndex()
	if ack {
		idx, ok = rr.AckRungIndex()
	}
	if !ok || idx <= callingRungIndex {
		return true
	}
	if s.rate != nil {
		return false
	}
	rx, ok := rr.RxRungIndex()
	return ok && idx <= rx
}

// repeatedCall is the evidence a caller gives by repeating the call we
// answered: the answer was not heard. routed says the repeat came by a relay,
// which may be the relay's copy of a call we also heard directly.
func (s *Session) repeatedCall(routed bool) {
	if routed || !s.repeatIsEvidence() {
		s.log.Debug("a repeated call, but our answer may have been late or it came by a relay; lead unchanged")
		return
	}
	if !s.robustReply(false) {
		return
	}
	s.stretchLead("the caller repeated its call after our answer had finished, at a rung it can hear")
}

// polled records the outcome of the reply before this one, which a polled
// data frame reveals: a repeat of a frame we already hold means the far
// station did not hear what we sent after it last time. It lengthens the lead
// on a run of those, and while the lead is lengthened, it probes shorter again
// after a long enough run of heard ones.
func (s *Session) polled(repeat bool) {
	ls, ok := s.tx.(LeadStretcher)
	if !ok {
		return
	}
	evidence := repeat && s.repeatIsEvidence()
	s.mu.Lock()
	e := &s.lead
	if !repeat {
		e.lostAcks = 0
		e.heard++
		if e.probeFrom != 0 {
			if e.heard < leadProbeJudge {
				s.mu.Unlock()
				return
			}
			// The shorter lead held; it becomes the one to probe from.
			e.probeFrom, e.probeAfter, e.heard = 0, leadProbeAfter, 0
			s.mu.Unlock()
			s.rememberLead(ls.LeadTime())
			s.log.Info("the far station hears our replies at the shorter lead; keeping it",
				"peer", callKey(s.Peer()), "lead", ls.LeadTime())
			return
		}
		due := e.heard >= e.probeAfter
		s.mu.Unlock()
		if due {
			s.probeShorterLead(ls)
		}
		return
	}
	e.heard = 0
	if from := e.probeFrom; from != 0 {
		// The first unheard reply at the shorter lead ends the probe, without
		// waiting for a second: going back costs 200 ms a keyup, staying
		// costs replies.
		e.probeFrom = 0
		e.probeAfter = min(e.probeAfter*2, leadProbeCap)
		e.lostAcks = 0
		next := e.probeAfter
		s.mu.Unlock()
		ls.SetLeadTime(from)
		s.rememberLead(from)
		s.log.Info("a reply at the shorter lead went unheard; going back",
			"peer", callKey(s.Peer()), "lead", from, "next_probe_after", next)
		return
	}
	if !evidence {
		e.lostAcks = 0
		s.mu.Unlock()
		return
	}
	e.lostAcks++
	if e.lostAcks < lostAcksBeforeStretch {
		s.mu.Unlock()
		return
	}
	e.lostAcks = 0
	s.mu.Unlock()
	if !s.robustReply(true) {
		return
	}
	s.stretchLead("our acknowledgements, at a rung the far station can hear, keep going unheard")
}

// stretchLead lengthens the lead by one step because the far station has shown
// it did not hear a reply that went out at a robust rung, and remembers the
// result for this peer. why names the evidence for the log.
func (s *Session) stretchLead(why string) {
	ls, ok := s.tx.(LeadStretcher)
	if !ok {
		return
	}
	peer := callKey(s.Peer())
	from := ls.LeadTime()
	to := ls.SetLeadTime(from + leadStep)
	s.mu.Lock()
	s.lead.heard = 0
	s.mu.Unlock()
	if to <= from {
		s.log.Info("lead-in already at its limit; the far station still is not hearing our replies",
			"peer", peer, "lead", from, "evidence", why)
		return
	}
	s.rememberLead(to)
	s.log.Warn("the far station is missing replies that went out at a robust rung; its receiver is "+
		"probably still recovering from its own transmission when our preamble arrives. Holding carrier "+
		"longer before modulating",
		"peer", peer, "from", from, "to", to, "evidence", why)
}

// probeShorterLead tries one step less, after a long run of heard replies. The
// first unheard reply at it reverts the step (polled); leadProbeJudge heard
// ones keep it.
func (s *Session) probeShorterLead(ls LeadStretcher) {
	from := ls.LeadTime()
	to := ls.SetLeadTime(from - leadStep)
	if to >= from {
		return // already at the configured delay: nothing to give back
	}
	s.mu.Lock()
	s.lead.probeFrom, s.lead.heard = from, 0
	s.mu.Unlock()
	s.log.Info("replies have been heard for a while; trying a shorter lead",
		"peer", callKey(s.Peer()), "from", from, "to", to)
}

// rememberLead records d as what this session's peer needs, until the process
// ends or leadCap other stations have been learned since. A probe that walks
// back to the configured delay records that too, which applies as the
// configured delay would.
func (s *Session) rememberLead(d time.Duration) {
	peer := callKey(s.Peer())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leadFor.learn(peer, d)
}

// leadCap bounds how many stations' leads are remembered. An entry is made by
// a caller that repeats its call after it was answered, under whatever
// callsign it gives, so without a bound any station on frequency could make
// this one allocate for as long as it kept transmitting (L-6 of the
// 2026-12-28 security review). It is heardCap, for heardCap's reason: more
// stations than a channel can carry conversations with. What is lost with an
// entry is a head start: the lead is learned again from that station's next
// missed reply.
const leadCap = heardCap

// leadMemory is the lead learned for each station, most recently used first.
// A station is used when it is learned from and when a session with it
// begins, so one that is worked regularly is not the one evicted.
type leadMemory []learnedLead

type learnedLead struct {
	peer string // callKey
	lead time.Duration
}

// recall returns what peer was learned to need, zero when nothing was.
func (m leadMemory) recall(peer string) time.Duration {
	for i, e := range m {
		if e.peer == peer {
			copy(m[1:i+1], m[:i])
			m[0] = e
			return e.lead
		}
	}
	return 0
}

// learn records what peer needs, forgetting the station used longest ago when
// there is no room.
func (m *leadMemory) learn(peer string, d time.Duration) {
	for _, e := range *m {
		if e.peer == peer {
			m.recall(peer)
			(*m)[0].lead = d
			return
		}
	}
	if len(*m) < leadCap {
		*m = append(*m, learnedLead{})
	}
	copy((*m)[1:], *m)
	(*m)[0] = learnedLead{peer: peer, lead: d}
}
