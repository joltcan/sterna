package arq

import (
	"context"
	"sync"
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

// dupWindow is how long a relayed frame is remembered, so the same frame
// heard twice is repeated once.
//
// Long enough to cover a sender's retry of a frame it believes was lost —
// which is the common duplicate and the one that matters, because repeating
// it doubles the airtime a struggling exchange costs the channel. Short
// enough that a genuinely new frame reusing the same identity after a session
// restart is not swallowed.
const dupWindow = 30 * time.Second

// dupLimit bounds the memory a relay spends on duplicate suppression. A relay
// on a busy channel must not grow without limit; the oldest entries are
// dropped, which at worst repeats a very old duplicate.
const dupLimit = 512

type relayMemo struct {
	mu   sync.Mutex
	seen map[relayKey]time.Time
}

// relayKey identifies a frame closely enough that repeating it twice is
// wrong, and loosely enough that two genuinely different frames never
// collide. The path position is part of it: the same frame at a different
// point in its route is a different transmission and must be repeated.
type relayKey struct {
	session uint32
	typ     wire.Type
	seq     uint16
	src     string
	dst     string
	next    int
}

func (m *relayMemo) seenRecently(k relayKey, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = make(map[relayKey]time.Time)
	}
	if at, ok := m.seen[k]; ok && now.Sub(at) < dupWindow {
		return true
	}
	if len(m.seen) >= dupLimit {
		for key, at := range m.seen {
			if now.Sub(at) >= dupWindow {
				delete(m.seen, key)
			}
		}
		// Still full: the channel is busier than the budget. Drop everything
		// rather than stop suppressing, because an empty memo repeats at most
		// one duplicate per frame while a frozen one repeats them forever.
		if len(m.seen) >= dupLimit {
			m.seen = make(map[relayKey]time.Time)
		}
	}
	m.seen[k] = now
	return false
}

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
	// The 30-second duplicate memo suppresses a sender's retransmission of a
	// frame it believes was lost. That is right for a handshake CONNECT — a
	// relay can assume it already carried it — and wrong for a routed
	// session's DATA/ACK/SREJ. The relay is the endpoints' only path and never
	// learns whether its forward arrived, so a retransmit after a dropped
	// second hop is exactly the frame that must be carried again, not swallowed
	// for 30 s while the sender's retry budget expires. It cannot be keyed
	// apart either: an ARQ retransmit is byte-identical to its first send
	// (same session, seq, ack, blank src/dst, same path position), so no field
	// added to relayKey distinguishes it from a true duplicate. A genuine
	// double-decode that slips through is dropped harmlessly at the endpoint
	// (accept: already-delivered or pending-dup), so the only cost of
	// forwarding one is airtime. Loop safety does not rest on this memo — it
	// rests on Path.Advance/Delivered/Validate and the origin check — so
	// dropping it for these types loses no protection.
	if f.Type.CarriesCallsigns() {
		k := relayKey{session: f.Session, typ: f.Type, seq: f.Seq,
			src: f.Src, dst: f.Dst, next: p.Next}
		if s.relayed.seenRecently(k, now) {
			s.log.Debug("already repeated this frame", "src", f.Src, "dst", f.Dst, "type", f.Type)
			return true
		}
	}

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
