package arq

import (
	"context"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Forwarding frames on behalf of other stations.
//
// A digipeater is not a passive listener. It receives, decides, and then keys
// a transmitter — so every rule that governs this station's own transmissions
// governs the ones it makes for somebody else. Carrier sense is taken by the
// transceiver on the way out, identification is due on the same schedule, and
// the operator of the relay is responsible for what it repeats. None of that
// is different because the payload belongs to a third party.
//
// It is off by default. A station does not start repeating other people's
// traffic because it was upgraded.

// relay forwards a frame this station is named to carry, and reports whether
// it handled it. A false result means the frame is not this station's to
// repeat and the ordinary receive path should go on to consider it.
//
// It deliberately runs BEFORE the addressed-to-me check: a frame being
// relayed is addressed to somebody else, which is exactly what makes it the
// relay's business.
func (s *Session) relay(ctx context.Context, f *wire.Frame) bool {
	if !s.cfg.Digipeat {
		return false
	}
	p, ok, err := wire.PathOf(f)
	if err != nil || !ok || p.Delivered() {
		// No route, an unreadable one, or one already completed. An
		// unreadable path is not repeated: a relay that guesses at a route is
		// worse than one that stays quiet, because the frame it invents
		// arrives somewhere nobody chose.
		return false
	}
	if !s.answersTo(p.NextHop()) {
		return false
	}
	// Never repeat this station's own transmission, whatever the route says.
	// A path naming us twice is refused at encode, but a frame we sent that
	// somehow names us next would otherwise loop against ourselves.
	if wire.SameCall(f.Src, s.myCall()) {
		s.log.Debug("not repeating our own frame", "dst", f.Dst)
		return true
	}

	now := time.Now()
	// There is deliberately NO duplicate suppression here. A relay is the two
	// endpoints' only path and never learns whether its repeat arrived, so a
	// frame it hears again is far more likely a retransmission it must carry
	// than a copy it already delivered. This was measured, not argued: with a
	// 30 s memo, ONE lost onward copy of a CONNECT killed the whole routed call
	// -- the caller retransmitted seven times and the memo swallowed every one
	// ("did not answer after 7 attempts"). The same held for DATA, whose ARQ
	// retransmit is byte-identical to the original and could never be keyed
	// apart from a duplicate anyway. The endpoint already tolerates a genuine
	// repeat: an in-session CONNECT is answered again without touching state,
	// and a repeated DATA is dropped by ordinary sequence reassembly. So the
	// only cost of repeating a true duplicate is airtime, and the cost of
	// suppressing a retransmission is the session. Loop safety rests on
	// Path.Advance/Delivered/Validate and the origin and own-frame checks
	// above, not on suppression.

	out := *f
	out.Extensions = append([]wire.TLV(nil), f.Extensions...)
	if err := wire.SetPath(&out, p.Advance()); err != nil {
		s.log.Info("cannot advance the route; not repeating", "src", f.Src, "err", err)
		return true
	}
	raw, err := out.Encode()
	if err != nil {
		s.log.Info("cannot re-encode a frame to repeat it", "src", f.Src, "err", err)
		return true
	}

	// Identification is due on the same schedule as for our own traffic: this
	// station is about to transmit, and it does not matter whose payload it
	// is carrying. Sent first so the identification cannot be the thing that
	// gets dropped if the repeat fails.
	s.mu.Lock()
	due := now.Sub(s.lastIDAt) >= s.cfg.IDInterval
	s.mu.Unlock()
	if due {
		if err := s.identify(ctx); err != nil {
			s.log.Info("cannot identify; not repeating", "err", err)
			return true
		}
	}

	// Carrier sense and the transmit guard are the transceiver's, and apply
	// unchanged to a repeat.
	if err := s.tx.Send(ctx, raw); err != nil {
		s.log.Info("repeat failed", "src", f.Src, "dst", f.Dst, "err", err)
		return true
	}
	s.log.Info("repeated a frame", "src", f.Src, "dst", f.Dst,
		"type", f.Type, "hop", p.Next+1, "of", len(p.Hops))
	return true
}

// answersTo reports whether a callsign names this station, by its own call or
// any alias it answers to.
func (s *Session) answersTo(call string) bool {
	if call == "" {
		return false
	}
	for _, mine := range s.callsigns() {
		if wire.SameCall(call, mine) {
			return true
		}
	}
	return false
}
