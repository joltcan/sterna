package arq

import (
	"context"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A call from the station this one is connected to, under a new session
// identifier (SPEC §30.4.4).
//
// An honest one means the peer restarted, or dropped its side with no
// teardown this station heard. Refusing it would lock the two out of each
// other until the backstop, so it used to be believed at once: the session was
// released and the call taken. But a callsign is public. Anybody could end a
// session they had never heard with one CONNECT under the peer's name, where
// a forged DISC at least has to cite the session (M-2 of the 2026-12-28
// security review).
//
// So the peer is asked first. The question is a CONNACK with the reason
// `retry later`, citing the call and sent to the peer by the session's route,
// and it says two things to the two stations that may be listening. The one
// that made the call learns that it was heard and should call again. A peer
// that is still in the session, and made no such call, answers that it is not
// so: a DISC citing the call. Only when nothing has said the peer is there is
// the session released, for the call as it is repeated.
//
// The obvious question is a poll in the session itself, which every receiver
// answers already. It is not used, because it carries the session's
// identifier: a stranger would send one CONNECT in the peer's name, listen,
// and have what it needs to put data into the session or end it with a DISC.
// That is the leak a refusal had (H-1), and it would make this check the way
// round itself. The question and its answer cite only what the caller chose.

// peerCall is a call in the peer's name being looked into. Its zero value is
// none. Guarded by Session.mu.
type peerCall struct {
	id     uint32    // the identifier the call proposed, which the question cites
	since  time.Time // when the call was heard: a sign of life has to be later
	asked  time.Time // when the question had gone out
	denied bool      // the peer has answered that it made no such call
}

// peerIsBack reports whether the CONNECT f, from the station this one is
// connected to and citing another session, is to be taken for a peer that has
// restarted, in which case the session is to be released and the call handled
// as any other. Otherwise what there was to send has been sent.
//
// It never waits. It is reached from inside the waits of a send, and a wait
// of its own in there would swallow the acknowledgement that one is for. The
// call's own repeat is what brings the decision back here.
func (s *Session) peerIsBack(ctx context.Context, f *wire.Frame, back wire.Path) bool {
	if f.Session == 0 || len(f.UnknownCriticalExtensions(criticalExtensionsImplemented)) > 0 {
		// A call that would be refused if the session were not there is no
		// reason to give the session up, nor to ask about it.
		_ = s.answerCall(ctx, f, back, wire.ReasonBusy)
		return false
	}
	now := time.Now()
	s.mu.Lock()
	pc, heardAt := s.peerCall, s.lastHeard
	hops := len(s.path.Hops)
	s.mu.Unlock()
	// How long the peer has to answer: the wait for one reply to one frame.
	reply := s.cfg.AckTimeout * time.Duration(1+hops)
	if pc.id != 0 && now.Sub(pc.asked) > reply*time.Duration(s.cfg.Retries+1) {
		// Older than a call lasts. What went unanswered then says nothing
		// about the peer now.
		pc = peerCall{}
	}
	switch {
	case pc.id != 0 && (pc.denied || heardAt.After(pc.since)):
		// The peer is there. The call it was asked about is somebody
		// else's; a call under another identifier is a new question.
		if f.Session == pc.id {
			s.log.Info("refused connect: a call in our peer's name, and the peer is still in the session",
				"peer", f.Src, "call", f.Session)
			_ = s.answerCall(ctx, f, back, wire.ReasonBusy)
			return false
		}
	case pc.id != 0:
		// Asked, and nothing has said the peer is there. Which call this is
		// makes no difference: the question was whether the peer is in the
		// session. Three quarters of the wait, because the clocks of two
		// stations are involved and nothing is lost by it: a caller waits
		// all of it, and then its CONNECT has to be keyed and decoded.
		if now.Sub(pc.asked) >= reply*3/4 {
			return true
		}
		s.log.Debug("our peer's callsign is calling again; its answer is still awaited", "peer", f.Src)
		return false
	}

	if !s.mayAnswer(&s.callerAir, "a question to our peer about a call in its name", f) {
		return false
	}
	s.log.Info("our peer's callsign is calling under a new session; asking whether it is still in this one",
		"peer", f.Src, "call", f.Session)
	if err := s.askThePeer(ctx, f.Session); err != nil {
		// Not asked, so silence will prove nothing: the next CONNECT asks.
		s.log.Info("could not ask", "peer", f.Src, "err", err)
		return false
	}
	s.mu.Lock()
	s.peerCall = peerCall{id: f.Session, since: now, asked: time.Now()}
	s.mu.Unlock()
	return false
}

// askThePeer transmits the question about the call that proposed id: see
// above. By the session's route and not by the call's, because it is the peer
// this station knows that is being asked. At the calling rung, as every answer
// to a call, and without an identification: a station in a session identifies
// on its interval.
func (s *Session) askThePeer(ctx context.Context, id uint32) error {
	s.mu.Lock()
	path, peer := s.path, s.peer
	s.mu.Unlock()
	raw, err := s.frameBytesOn(id, path, wire.TypeConnAck, peer, wire.ReasonRetryLater, nil)
	if err != nil {
		return err
	}
	return s.atTheCallingRung(func() error {
		s.spendAnswer(&s.callerAir, len(path.Hops), raw)
		return s.send(ctx, raw)
	})
}

// denyCall answers the question, at the station it is put to: this one is in
// a session, did not make the call the question cites, and says so to its peer
// with a DISC citing the call. The source of the question is not looked at,
// since a station answers under its own callsign whatever alias it was called
// by, and nothing hangs on it: the answer goes to the peer and nowhere else.
//
// It has a store of airtime of its own (denialAir). On the one for refusals,
// a stranger could spend that first, with calls to this station, and then
// call the peer in this station's name with nobody left to deny it. It can
// still do so by asking the question itself until the store is empty: the
// source of a question proves nothing, and one that proved the asker is in
// the session would tell a listener the session. The size of the store is
// what that costs.
func (s *Session) denyCall(ctx context.Context, f *wire.Frame) {
	s.mu.Lock()
	inSession, sess, path, peer := s.state == StateConnected, s.sessID, s.path, s.peer
	s.mu.Unlock()
	if !inSession || f.Reason != wire.ReasonRetryLater || f.Session == 0 || f.Session == sess {
		return
	}
	if !s.mayAnswer(&s.denialAir, "a denial of a call in our name", f) {
		return
	}
	s.log.Info("our peer asks about a call in our name that we did not make; denying it", "peer", peer, "call", f.Session)
	raw, err := s.frameBytesOn(f.Session, path, wire.TypeDisc, peer, wire.ReasonBusy, nil)
	if err != nil {
		return
	}
	err = s.atTheCallingRung(func() error {
		s.spendAnswer(&s.denialAir, len(path.Hops), raw)
		return s.send(ctx, raw)
	})
	if err != nil {
		s.log.Info("could not deny a call made in our name", "peer", peer, "err", err)
	}
}

// callDenied takes the peer's answer, and reports whether f was one. It does
// not count as hearing the peer (heard), because anybody who heard the call or
// the question knows the identifier it cites and could have sent this.
//
// Forged by the maker of the call, it gains nothing but a refusal. Forged by
// a third station that hears a peer which really has restarted, it has that
// peer refused, call after call, and this station stays in the dead session
// until the backstop ends it (dropIfPeerHasGone), which nothing here puts
// off. A station that hears a call can refuse it in the called station's
// place in any case.
func (s *Session) callDenied(f *wire.Frame) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateConnected || s.peerCall.id == 0 || f.Session != s.peerCall.id {
		return false
	}
	s.peerCall.denied = true
	return true
}
