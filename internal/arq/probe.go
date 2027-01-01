package arq

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/wire"
)

// The probe exchange: PING out, PONG back, and a measurement of the caller's
// own transmitter that no passive receiver can make of itself.
//
// Four rules from the design, and each one is load-bearing:
//
// R1 — a probe is always addressed to a named station, never CQ or ALL. That
// is what lets forMe stay exactly as it was: the broadcast exemption covers
// TypeID, TypeBeacon and TypeCQ only, and the invariant that makes the
// exemption defensible is that an accepted broadcast "opens no session, changes
// no state and causes no transmission". A broadcast probe would break that by
// construction, and it is refused where it stands with no code change.
//
// R2 — the response goes to the PING's Src, at this station's own profile and
// mode, and there is no redirect field: nothing in the payload names a
// destination, a size or a count, and nothing ever will.
//
// That is narrower than it sounds and the difference is worth stating, because
// the payload is not the whole frame. The answer's destination is the PING's
// Src, the protocol authenticates nothing, and a caller therefore addresses
// this station's transmission by choosing what it claims to be — a forged Src
// makes this station key up towards a third party who never asked. Its length
// moves with the same field: at dataport-wide/BPSK-1/2 the answer runs 682 ms
// to a one-octet callsign and 965 ms to a 63-octet one, +41% of duty, picked
// by the caller.
//
// Four things bound it, and they are the reason this is a cost rather than a
// hole. The ratio never improves — both frames grow together, worst x2.76
// across the profiles in the tree. The answer must fit the waveform, which
// caps the callsign the caller can spend airtime on (see fitAnswer). A PONG
// arriving at a station that asked for nothing is dropped where it lands, with
// no event and no reply, so the third party is not made to do anything. And
// the whole thing is bounded above by this station's own budget rather than by
// the caller's behaviour: one answer per interval, whoever asks and however
// often.
//
// R3 — both frames carry Session = 0, so a probe belongs to no conversation.
// That alone does not keep it out of the peer-gone backstop: heard() has a
// second branch that matches on Src, and a PING forged as the peer would
// otherwise postpone the timer that writes a vanished station off. heard()
// therefore ignores the two probe types outright, which is what makes this
// rule true rather than nearly true. Every other callsign-carrying type still
// resets it from a spoofed Src; that is older than this exchange and is not
// made worse by it.
//
// R4 — the PING is always transmitted at BPSK-1/2. See atTheProbeRung.

// Prober is an optional Transceiver capability: the receive measurement of the
// most recently decoded frame, and the profile catalogue to analyse it
// against. A transceiver without it can still probe — the caller needs no
// measurement of its own — but it cannot answer one, because it has nothing
// truthful to say.
//
// The measurement is of the most recent frame rather than of a named one: this
// layer cannot yet associate a sounding with the frame it came from, which is
// exactly what Stage C adds. In practice the PING being answered is the frame
// that produced it, because a probe arrives as a single transmission and is
// dispatched immediately; where that is not true the responder describes a
// frame from the same station seconds earlier, and says so by carrying the
// measured frame's own mode in the payload rather than assuming the probe's.
type Prober interface {
	ProbeMeasurement() (probe.Measurement, bool)
	Profiles() []path.Profile
}

// ChannelWaitTransceiver is an optional capability: one transmission whose
// frames are built after carrier sense has succeeded, so a frame that must
// state how long this station waited for the channel can carry a true figure
// instead of one measured after the fact. PONG octet 10 is the only field in
// the tree that needs it. A relay uses the same order for another reason:
// what it has decoded once the channel is clear is what arrived in the
// transmission that just ended, and it repeats all of that as one (see
// transmitRepeats).
type ChannelWaitTransceiver interface {
	SendBatchAfterWait(ctx context.Context, build func(channelWait time.Duration) ([][]byte, error)) error
}

// ProbeResult is what the host interface is told about a completed probe.
//
// It is typed, and deliberately not text: what the host interface is given it
// writes to a line-delimited socket. Everything here is either a range-checked number decoded from the air or
// a token from a closed set compiled into this build: Profile and Suggest are
// this station's own names for a geometry, selected by comparing numbers. No
// string that arrived off the air is in this struct, and none can be.
//
// That is a statement about the *form* of what reaches the socket, not about
// its truth, and the two are easy to run together. Nothing authenticates a
// PONG. The first decodable one whose Src matches the callsign the operator
// typed is the answer, so any station in range can be the one that answers,
// and every number here is then that station's claim: SNR anywhere in +-64 dB,
// cooldown up to 17 minutes, turnaround and channel wait up to 51 s. The
// closed set is what stops a stranger putting a string on the socket; it does
// not stop a stranger choosing which of this build's own tokens appears there,
// because V and Suggest are computed from numbers that arrived off the air.
//
// What the range checks buy is that the result is a measurement some station
// could have made, rendered by this build, bounded in every field — not that
// the station that made it is the one that was asked. The operator-facing text
// says "SM0XYZ heard you", and that attribution is the honest one: this is
// what something calling itself SM0XYZ said.
type ProbeResult struct {
	M probe.Measurement
	V path.Verdict
	// Profile is this station's name for the answering station's carrier
	// layout, or "" when nothing in its catalogue matches — a PONG from a
	// profile this build has never heard of is still readable, and is simply
	// not named.
	Profile string
	// Suggest is the recommended profile's name, or "" when the profile in use
	// already fits or nothing in the catalogue does.
	Suggest string
}

// ProbeOutcome is the operator-facing result: everything in ProbeResult plus
// the full analysis, which is what draws the chart. The host interface gets the
// closed-set subset; the terminal gets the chart. They are different audiences
// and one struct for both would send carrier rows to a socket that has no
// vocabulary for them.
type ProbeOutcome struct {
	M        probe.Measurement
	Rep      path.Report
	Attempts int
	Elapsed  time.Duration
	// PingBytes is the encoded size of one PING, so a caller with a modem can
	// state the airtime it spent.
	PingBytes int
	// ReturnPeak is this station's own converter level as the answer arrived,
	// normalised to full scale; zero when its transceiver takes no
	// measurements. It is Rep.ReturnPeak, carried here as well because Rep is
	// empty for an answer that could not be analysed, one that arrived
	// without its level curve, while this figure and the far station's
	// (M.InputPeak) were both measured all the same.
	ReturnPeak float64
}

// Probe measures the path to dst by asking dst to measure it.
//
// It blocks for up to probe.HardDeadline. Received frames are still dispatched
// throughout — the wait runs the same loop an acknowledgement wait does — but
// no other host request is served until it returns, exactly as during a call.
// AbandonCall stops it, as it stops a call.
func (s *Session) Probe(dst string) (ProbeOutcome, error) {
	return s.ProbeContext(context.Background(), dst)
}

// ProbeContext is Probe for a probe that ctx can withdraw, as ConnectContext
// is for a call: cancelled before the run loop takes it up, nothing is
// transmitted, and cancelled during it, it stops before its next PING.
func (s *Session) ProbeContext(ctx context.Context, dst string) (ProbeOutcome, error) {
	var out ProbeOutcome
	err := s.doProbe(ctx, dst, &out)
	return out, err
}

// SetAnswerProbes turns probe answering on or off at runtime.
func (s *Session) SetAnswerProbes(on bool) { s.responder.SetAnswering(on) }

// SetProbeBudget changes the global answer rate.
func (s *Session) SetProbeBudget(d time.Duration) error { return s.responder.SetBudget(d) }

// probe runs one operator request on the session goroutine. stop withdraws it,
// as it withdraws a call (see connect).
func (s *Session) probe(ctx context.Context, dst string, out *ProbeOutcome, stop context.Context) error { //nolint:revive // stop withdraws the request and is not the context the work runs under
	if stop.Err() != nil {
		return abandonedEarly("probe of "+dst, stop)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(stop, cancel)()
	dst = strings.TrimSpace(dst)
	if s.State() == StateConnected {
		// A probe is a diagnostic and this one can occupy the station for 45 s.
		// Running it inside a live session would starve the peer past its own
		// timeouts, so the link would be torn down by a command whose whole
		// purpose is to find out why links do not work.
		return fmt.Errorf("arq: not while connected to %s: probe from an idle station", s.Peer())
	}
	release, err := s.caller.Begin(dst)
	if err != nil {
		return err
	}
	defer release()

	// FullArray is set because the array is the measurement. Nothing else in
	// this payload asks the far station for anything, and nothing ever will:
	// see R2.
	//
	// The measurement bit is not set. A repeat probe is meant to carry the
	// caller's measurement of the previous answer, and this layer cannot yet
	// attribute a sounding to the station that sent it — sending the last frame
	// this receiver measured, whoever transmitted it, would be a wrong
	// measurement of somebody's transmitter rather than a missing one. Stage C
	// pairs frames with soundings and unblocks it.
	payload, err := probe.EncodePing(probe.Ping{FullArray: true})
	if err != nil {
		return err
	}
	f := &wire.Frame{
		Type: wire.TypePing,
		// R3: a probe belongs to no conversation.
		Session:    0,
		Src:        s.myCall(),
		Dst:        dst,
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}},
	}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	out.PingBytes = len(raw)

	started := time.Now()
	deadline := started.Add(s.probeDeadline)
	defer func() { out.Elapsed = time.Since(started) }()

	for attempt := 1; attempt <= probe.MaxAttempts; attempt++ {
		if attempt > 1 && time.Until(deadline) <= 0 {
			// No time left to hear an answer, so there is nothing to be gained
			// by asking again. A transmission nobody will wait for is airtime
			// spent for a result that cannot arrive.
			break
		}
		out.Attempts = attempt
		// A probe is a transmission by a licensed station like any other, and
		// the case that needs identification most: a station that only ever
		// probes has nothing else carrying its callsign. A lapsed ID shares
		// the PING's transmission, ahead of it, as a call's does (see
		// sendIdentified), and so goes at the probe rung with it.
		send := func() error { return s.send(ctx, raw) }
		if s.idLapsed() {
			id, err := s.idFrame()
			if err != nil {
				return err
			}
			send = func() error { return s.sendWithID(ctx, id, raw, false) }
		}
		if err := s.atTheProbeRung(send); err != nil {
			return err
		}
		wait := min(s.probeWait, time.Until(deadline))
		m, ok, err := s.awaitPong(ctx, dst, wait)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		out.M = m
		// A measurement that cannot be analysed — no level curve, so no
		// discriminator between the edge verdicts — still reports its scalars.
		// The zero report that comes back carries VerdictNone and no
		// suggestion, which is the honest answer rather than a filled field.
		rep, analysed := probe.Analyse(m, time.Now(), s.probeCatalogue())
		// The other direction: this station's own converter level as the
		// answer arrived, set beside the far station's so the report can
		// show a difference between the two that neither station sees
		// alone (path.LevelGapDB). It is read the way the responder read
		// its own, and takes no part in the verdict. A transceiver that
		// takes no measurements leaves it unsaid. Read whether or not the
		// answer can be analysed: the levels do not depend on the curve.
		if pr, ok := s.tx.(Prober); ok {
			if own, ok := pr.ProbeMeasurement(); ok {
				out.ReturnPeak = own.InputPeak
			}
		}
		if analysed {
			rep.ReturnPeak = out.ReturnPeak
			out.Rep = rep
		}
		s.emit(Event{
			Kind: EventProbeResult,
			Peer: dst,
			Probe: &ProbeResult{
				M: m, V: rep.Verdict,
				Profile: probe.ProfileName(m.CarLo, m.CarHi, s.probeCatalogue()),
				Suggest: suggestName(rep),
			},
		})
		return nil
	}
	return fmt.Errorf("arq: %s did not answer the probe after %d attempts", dst, out.Attempts)
}

func suggestName(rep path.Report) string {
	if rep.Suggest == nil {
		return ""
	}
	return rep.Suggest.Prof.Name
}

// awaitPong waits for an answer from dst, ignoring anything else. A PONG from
// another station, or one whose payload does not decode, is not an answer to
// this probe and must not end the wait: the deadline is what ends it.
func (s *Session) awaitPong(ctx context.Context, dst string, wait time.Duration) (probe.Measurement, bool, error) {
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return probe.Measurement{}, false, nil
		}
		f, err := s.awaitAny(ctx, left, wire.TypePong)
		if err != nil {
			if ctx.Err() != nil {
				return probe.Measurement{}, false, ctx.Err()
			}
			return probe.Measurement{}, false, nil // timed out, not a failure
		}
		if !wire.SameCall(f.Src, dst) {
			s.log.Debug("heard a PONG from another station while probing",
				"from", f.Src, "probing", dst)
			continue
		}
		m, ok := decodeCapability(f)
		if !ok {
			s.log.Debug("a PONG carried no capability payload this build can read", "from", f.Src)
			continue
		}
		return m, true, nil
	}
}

// decodeCapability pulls the measurement out of a frame, refusing anything that
// does not decode exactly. Nothing partial is returned: half a measurement from
// a stranger is a wrong answer wearing a right one's clothes.
func decodeCapability(f *wire.Frame) (probe.Measurement, bool) {
	val, ok := f.Extension(wire.ExtCapability)
	if !ok {
		return probe.Measurement{}, false
	}
	m, err := probe.DecodePong(val)
	if err != nil {
		return probe.Measurement{}, false
	}
	return m, true
}

// probeCatalogue is the profile table this station can actually build, or nil
// when the transceiver has none. A nil catalogue still yields a verdict; it
// yields no recommendation, because there would be no profile to name.
func (s *Session) probeCatalogue() []path.Profile {
	if pr, ok := s.tx.(Prober); ok {
		return pr.Profiles()
	}
	return nil
}

// atTheProbeRung runs fn with the modem at the bottom of the ladder, restoring
// the rung it started on afterwards.
//
// Rx.MER is a mixture of two estimators and is not comparable across
// constellations: a dense mode absorbs error by snapping to a wrong neighbour
// and reads better while decoding worse — 24 dB applied gives BPSK 25.2 and
// QAM64-3/4 32.1 — and the transmitter's own clip threshold puts a 12 dB
// non-monotonic spread into the noiseless floor on top of that. The design does
// not correct for it; it removes the variable. One constellation, one clip
// threshold, one clean floor at 26.0 dB, and every probe array in the world
// comparable with every other.
//
// Unlike the calling rung this goes all the way down and does not step one back
// up. That compromise is about frame length during establishment, and it does
// not apply here: comparability is the entire point of the measurement, and a
// PING is 0.39 s at the bottom rung.
//
// It applies whether or not rate control is on. -adapt=false means the operator
// pinned a mode for traffic; a probe at that mode would measure something
// nothing else can be compared with, and the rung is restored the moment the
// frame is away.
func (s *Session) atTheProbeRung(fn func() error) error {
	st, ok := s.tx.(ModeStepper)
	if !ok || st.TxMode() == "" {
		return fn()
	}
	steps := 0
	for st.StepDown() {
		steps++
	}
	defer func() {
		for i := 0; i < steps; i++ {
			st.StepUp()
		}
	}()
	return fn()
}

// pongFrame encodes one answer to dst.
//
// R3, and R2: the answer goes to the caller's Src, at this station's own
// profile and mode, and nowhere else.
func (s *Session) pongFrame(m probe.Measurement, dst string) ([]byte, error) {
	val, err := probe.EncodePong(m)
	if err != nil {
		return nil, err
	}
	pong := &wire.Frame{
		Type:       wire.TypePong,
		Session:    0,
		Src:        s.myCall(),
		Dst:        dst,
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: val}},
	}
	return pong.Encode()
}

// fitAnswer trims the measurement until the frame carrying it fits the
// waveform, or reports that it cannot be made to fit.
//
// This is not defensive tidiness. The default profile run at its lowest
// ceiling (-mode BPSK-1/2) cannot answer a probe at all without it: anyradio's
// frame limit is 64 octets there, and a whole 36-carrier PONG between two
// six-character callsigns is 65, or 66 with the headroom octet. At the shipped
// QAM16-3/4 ceiling the limit is 448 and nothing is trimmed: the limit is the
// one the waveform was built with, which follows -mode and not the rung in
// use. One or two octets over, then, at that lowest ceiling, and the failure
// it produced was the class main.go still carries a comment about — "send
// fails with 'payload too large' — silently, from the operator's side" — after
// the budget had been spent and carrier sense had run. arq guards host data
// against the same limit for the same reason; this frame was the one that
// consulted nothing.
//
// Shedding is the responder's decision about its own waveform. Nothing in the
// PING selects it, it can only make the answer smaller, and the order is the
// design's: the block map is a cross-check and goes first, the pilot levels are
// the discriminator and go second, the scalars and the MER array never go. A
// caller that gets no levels gets scalars and no verdict, which is the honest
// outcome and is what path.Report already reports for a measurement it cannot
// classify.
//
// The trial frame is the real length: octets 9 and 10 are fixed-width, so
// filling in the turnaround and the channel wait after carrier sense cannot
// change it.
//
// A transceiver that states no limit is taken at its word and nothing is shed —
// a simulated channel has no waveform to overflow.
func (s *Session) fitAnswer(m probe.Measurement, dst string) (probe.Measurement, bool) {
	h, ok := s.tx.(PayloadHinter)
	if !ok {
		return m, true
	}
	_, maximum := h.PayloadHint()
	if maximum <= 0 {
		return m, true
	}
	for {
		raw, err := s.pongFrame(m, dst)
		if err != nil {
			s.log.Debug("a probe answer could not be encoded", "to", dst, "err", err)
			return m, false
		}
		if len(raw) <= maximum {
			return m, true
		}
		next, shed := probe.Shed(m)
		if !shed {
			// The scalars and the shape are what the answer is. What is left
			// over the limit is the callsigns, and one of them is the caller's:
			// this is also the bound on how much airtime a caller can buy by
			// naming itself at length (R2).
			//
			// Info rather than Debug, unlike every rate-limit refusal: this one
			// is a configuration the operator can fix, it says so in numbers,
			// and the budget above already caps it at one line per interval.
			s.log.Info("a probe answer does not fit this waveform and was not sent",
				"to", dst, "octets", len(raw), "limit", maximum,
				"carriers", probe.Carriers(m.CarLo, m.CarHi))
			return m, false
		}
		s.log.Debug("trimming a probe answer to fit the waveform",
			"to", dst, "octets", len(raw), "limit", maximum)
		m = next
	}
}

// handlePing answers a probe, or says nothing at all.
//
// Every refusal path here is silent — nothing is transmitted, ever, not even a
// "no". That is the whole design of the rate limiter: a refusal is a
// transmission, and a limiter that answers "I will not answer" has converted a
// cheap forged PING into a guaranteed emission.
//
// Silent on the air and nearly silent on the terminal. Everything decided
// before the gate is logged at Debug, because one line per forged PING is its
// own denial of service against the operator. The two lines at Info are both
// after it, so the budget caps them at one per interval, and both are things
// the operator can act on: an answer that will not fit the waveform, and one
// the transmit path refused.
func (s *Session) handlePing(ctx context.Context, f *wire.Frame, at time.Time) {
	if f.Dst == "" || wire.IsBroadcast(f.Dst) {
		// Unreachable: forMe refuses a broadcast probe before dispatch ever
		// sees it, and a test pins that. Kept because the invariant is worth
		// two lines, and because this is the frame that must never produce a
		// pile-up on a half-duplex channel.
		s.log.Debug("refusing a probe addressed to everybody", "src", f.Src, "dst", f.Dst)
		return
	}
	if st := s.State(); st != StateIdle && st != StateListening {
		// The same rule the operator is held to, applied to the stranger: probe
		// answers are for an idle station. Asking to probe during a session is
		// refused above with "a probe is a diagnostic and this one can occupy
		// the station for 45 s", and it would be a strange asymmetry if the
		// operator could not spend the link but anyone who knows the callsign
		// could — an answer is up to 30 s of carrier sense plus key-up plus
		// airtime, and for all of it the run loop serves neither the peer nor
		// the host. dispatch reaches this from the acknowledgement wait too, so
		// without this check a forged PING lands mid-transfer.
		//
		// Before the gate, so a session does not quietly spend the budget it
		// cannot use, and silent like every other refusal.
		s.log.Debug("not answering a probe: this station is in a session",
			"from", f.Src, "state", st.String())
		return
	}
	val, ok := f.Extension(wire.ExtCapability)
	if !ok {
		s.log.Debug("a PING carried no capability payload", "src", f.Src)
		return
	}
	ping, err := probe.DecodePing(val)
	if err != nil {
		s.log.Debug("a PING's capability payload did not decode", "src", f.Src, "err", err)
		return
	}
	// FullArray is decoded and deliberately not acted on. It is the one bit in
	// the exchange a caller could use to change the shape of the answer, and R2
	// says no field does that — the responder answers with its own standard
	// measurement or with nothing.
	_ = ping.FullArray

	grant, why := s.responder.Admit(f.Src)
	// On the line after the call and before the refusal is looked at, which is
	// where this belongs and where a reader will expect it: the latch has to be
	// released down every path out of here or this station answers nothing ever
	// again. A refused grant releases nothing and is safe to call.
	defer grant.Release()
	if why != probe.RefusalNone {
		s.log.Debug("not answering a probe", "from", f.Src, "reason", why.String())
		return
	}

	if ping.M != nil {
		// The caller's measurement of a frame of ours: a picture of this
		// station's own transmitter, which no receiver here can make of itself.
		// Logged, never re-transmitted and never routed to the host as a probe
		// result — nobody asked for it.
		//
		// After the gate, not before. A line per forged PING would be a denial
		// of service against the operator's terminal, which is the same reason
		// refusals are logged at Debug — and a measurement of ours rides on a
		// repeat probe, which by definition comes from a caller this station
		// has already answered once.
		s.log.Info("a probe carried a measurement of our own transmitter",
			"from", f.Src, "mode", ping.M.ModeName(),
			"snr_in_band", fmt.Sprintf("%.1f", ping.M.SNRdB))
	}

	pr, ok := s.tx.(Prober)
	if !ok {
		s.log.Debug("not answering a probe: this transceiver takes no measurements", "from", f.Src)
		return
	}
	m, ok := pr.ProbeMeasurement()
	if !ok {
		s.log.Debug("not answering a probe: nothing measured yet", "from", f.Src)
		return
	}
	m.Cooldown = grant.Cooldown

	// Before the identification and before carrier sense: an answer that cannot
	// be transmitted must not cost a key-up for the ID in front of it, nor up
	// to 30 s of the run loop waiting for a channel it will not use.
	//
	// heard is kept whole for the log line at the bottom. What fits in a frame
	// is a property of the waveform; what this station heard is not, and the
	// operator doing somebody a favour is entitled to the verdict their own
	// receiver computed rather than the one that survived the trim.
	heard := m
	m, ok = s.fitAnswer(m, f.Src)
	if !ok {
		return
	}

	// A lapsed identification shares the answer's transmission, ahead of the
	// PONG, as a call's does (see sendIdentified). Where the two cannot share
	// one it goes first as a keyup of its own. The PONG is sized here with its
	// two timing octets still zero; they are fixed-width, so the answer built
	// after carrier sense is the same length.
	var id []byte
	if s.idLapsed() {
		id, err = s.idFrame()
		if err == nil {
			var pong []byte
			if pong, err = s.pongFrame(m, f.Src); err == nil && s.keyupRoom([][]byte{id, pong}) < 2 {
				id, err = nil, s.identify(ctx)
			}
		}
		if err != nil {
			s.log.Debug("not answering a probe: could not identify first", "from", f.Src, "err", err)
			return
		}
	}

	// Built after carrier sense, because octet 10 states how long that took and
	// a figure measured after the transmission would be a figure about the
	// previous one.
	//
	// The two figures divide the delay between this station and the channel,
	// with one seam: when the identification above had to go out as a keyup
	// of its own, its carrier sense and airtime land in the turnaround rather
	// than in the channel wait, because only the answer's own wait is
	// measurable from here. It is the narrow case — a transceiver that cannot
	// batch, or a transmit-time limit with no room for both — and it errs
	// towards reporting this station as slow rather than the channel as busy.
	build := func(wait time.Duration) ([][]byte, error) {
		m.ChannelWait = wait
		m.Turnaround = time.Since(at)
		raw, err := s.pongFrame(m, f.Src)
		if err != nil {
			return nil, err
		}
		if id != nil {
			return [][]byte{id, raw}, nil
		}
		return [][]byte{raw}, nil
	}
	if err := s.transmitBuilt(ctx, build); err != nil {
		s.log.Info("a probe answer was not transmitted", "to", f.Src, "err", err)
		return
	}
	if id != nil {
		s.markIdentified()
	}

	// The one line an answering station prints, carrying the verdict this
	// station computed even though it transmits no verdict: the operator of a
	// helpful station can see what they are helping with. The verdict names a
	// band and a profile, never a component.
	verdict := path.VerdictNone
	if rep, ok := probe.Analyse(heard, at, pr.Profiles()); ok {
		verdict = rep.Verdict
	}
	s.log.Info("answered a probe", "from", f.Src,
		"profile", probe.ProfileName(heard.CarLo, heard.CarHi, pr.Profiles()),
		"mode", heard.ModeName(), "snr_in_band", fmt.Sprintf("%.1f", heard.SNRdB),
		"verdict", verdict.Token(), "next_answer_in", s.responder.Budget())
}
