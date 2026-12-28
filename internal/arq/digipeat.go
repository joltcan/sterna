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
	r, mine := s.repeatOf(f)
	if !mine {
		return false
	}
	if r != nil {
		s.transmitRepeats(ctx, *r)
	}
	return true
}

// repeat is one frame ready to go back on the air, and what the log line
// reports about it once it has.
type repeat struct {
	raw       []byte
	src, dst  string
	typ       wire.Type
	hop, hops int
}

// repeatOf decides whether f is this station's to carry. mine is false when
// it is not, and the ordinary receive path should consider it; true with no
// repeat when it was this station's to decide and nothing is to be sent.
func (s *Session) repeatOf(f *wire.Frame) (r *repeat, mine bool) {
	if !s.cfg.Digipeat {
		return nil, false
	}
	p, ok, err := wire.PathOf(f)
	if err != nil || !ok || p.Delivered() {
		// No route, an unreadable one, or one already completed. An
		// unreadable path is not repeated: a relay that guesses at a route is
		// worse than one that stays quiet, because the frame it invents
		// arrives somewhere nobody chose.
		return nil, false
	}
	if !s.answersTo(p.NextHop()) {
		return nil, false
	}
	// Never repeat this station's own transmission, whatever the route says.
	// A path naming us twice is refused at encode, but a frame we sent that
	// somehow names us next would otherwise loop against ourselves.
	if wire.SameCall(f.Src, s.myCall()) {
		s.log.Debug("not repeating our own frame", "dst", f.Dst)
		return nil, true
	}

	// There is deliberately NO duplicate suppression here. A relay is the two
	// endpoints' only path and never learns whether its repeat arrived, so a
	// frame it hears again is far more likely a retransmission it must carry
	// than a copy it already delivered. This was measured, not argued: with a
	// 30 s memo, ONE lost onward copy of a CONNECT killed the whole routed call
	// -- the caller sent its CONNECT seven times and the memo swallowed every
	// repeat ("did not answer after 7 attempts"). The same held for DATA, whose
	// ARQ retransmit differs from the original in its Ack field at most
	// (sendChunks' encode) and could never be keyed apart from a duplicate
	// anyway. The endpoint already tolerates a genuine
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
		return nil, true
	}
	raw, err := out.Encode()
	if err != nil {
		s.log.Info("cannot re-encode a frame to repeat it", "src", f.Src, "err", err)
		return nil, true
	}
	return &repeat{raw: raw, src: f.Src, dst: f.Dst, typ: f.Type, hop: p.Next + 1, hops: len(p.Hops)}, true
}

// transmitRepeats puts first on the air in one transmission with every other
// frame this station is named to carry that has been decoded by the time the
// channel is clear, and with this station's identification at the front when
// it is due.
//
// One transmission, because a carrier drop costs the far side more than the
// airtime it saves. Repeated one keyup per frame, a relay split whatever the
// sender had kept together: in an A-D-B chain the relay keyed [ID] [ID]
// [CONNECT] [ID] [CONNACK] for endpoints that had sent [ID CONNECT] and
// [ID CONNACK], so the relayed CONNACK began 0.5-0.6 s after the relayed ID's
// carrier dropped — inside the 0.86-0.93 s for which one bench radio mutes its
// receiver after any incoming carrier drop (2026-09-25).
//
// Assembled after carrier sense, because carrier sense is what says the
// incoming transmission has ended. The relay decodes a frame while the rest of
// the sender's keyup is still arriving, so waiting for the channel is waiting
// for that rest, and whatever is on the receive channel by then came in it or
// before it. The grouping is therefore exactly as good as carrier sense.
// Through an open squelch an FM carrier arrives as quieting, and while the
// radio's carrier sense read only a level above its floor as busy, the relay
// keyed after the first frame it decoded, as it had frame by frame. The
// radio now reads that quiet as busy too (internal/radio/squelch.go):
// replayed over the two-station open-squelch recordings of 2026-09-25 to 28,
// a relay holding a decoded frame with more of the same keyup to come would
// have waited it out in 76 of 76 cases, against 2. Two limits are left. The
// data-port profiles have no band under the lowest carrier to hear the quiet
// in: there, frames that arrive as loud as the hiss still read clear. And a
// far carrier that quiets the hiss only a little can still read clear: in
// the one run flagged as a degraded path (2026-09-28), 4 of 6 requests made
// over the far carrier still keyed.
//
// The identification goes at the front, so the transmission ends on a frame
// the far station is waiting for. Where a transmit-time limit will not let it
// and the repeats share one transmission, it goes alone, ahead of them, and
// the repeats stay together: the carrier drop a muting radio loses a frame to
// then falls before the first repeat, not inside the group ahead of its last
// frame, which carries the poll or is the CONNACK the caller is waiting for.
// Filling the first transmission greedily would put the drop there. The ID is
// looked at again on every keyup of a split, so one that outlasts the interval
// still identifies, but never on two keyups running, so an interval shorter
// than a keyup cannot fill every transmission with identification.
//
// Carrier sense and the transmit guard are the transceiver's, and apply
// unchanged to a repeat. A failed transmission drops every repeat already
// collected for it, as a failed Send dropped its one frame.
func (s *Session) transmitRepeats(ctx context.Context, first repeat) {
	queue := []repeat{first}
	justIdentified := false
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			s.log.Info("not repeating: stopping", "frames", len(queue), "err", err)
			return
		}
		var (
			built, identified bool
			took              []repeat
		)
		build := func(time.Duration) ([][]byte, error) {
			built = true
			queue = append(queue, s.collectRepeats()...)
			repeats := make([][]byte, len(queue))
			for i, r := range queue {
				repeats[i] = r.raw
			}
			identified = !justIdentified && s.idLapsed()
			if identified {
				id, err := s.idFrame()
				if err != nil {
					return nil, err
				}
				if all := append([][]byte{id}, repeats...); s.keyupRoom(all) == len(all) {
					took = queue
					return all, nil
				}
				took = nil
				return [][]byte{id}, nil
			}
			n := s.keyupRoom(repeats)
			took = queue[:n]
			return repeats[:n], nil
		}
		if err := s.transmitBuilt(ctx, build); err != nil {
			s.log.Info("repeat failed", "src", queue[0].src, "dst", queue[0].dst,
				"frames", len(queue), "identifying", identified, "err", err)
			return
		}
		if !built {
			// A transceiver that reported success without asking for the
			// frames sent none; going round again would never end.
			s.log.Info("repeat not transmitted: the transceiver built nothing",
				"src", queue[0].src, "dst", queue[0].dst, "frames", len(queue))
			return
		}
		justIdentified = identified
		if identified {
			s.markIdentified()
		}
		for _, r := range took {
			s.log.Info("repeated a frame", "src", r.src, "dst", r.dst,
				"type", r.typ, "hop", r.hop, "of", r.hops)
		}
		queue = queue[len(took):]
	}
}

// collectRepeats takes every frame already waiting on the receive channel,
// returns the repeats of those this station is named to carry, and holds the
// rest for the run loop to handle as it would have.
func (s *Session) collectRepeats() []repeat {
	var out []repeat
	for {
		select {
		case raw, ok := <-s.tx.Frames():
			if !ok {
				return out // the run loop sees the closed channel next
			}
			f, err := wire.Decode(raw)
			if err != nil {
				s.hold(raw)
				continue
			}
			r, mine := s.repeatOf(f)
			if !mine {
				s.hold(raw)
				continue
			}
			s.noteHeard(f)
			if r != nil {
				out = append(out, *r)
			}
		default:
			return out
		}
	}
}

func (s *Session) hold(raw []byte) {
	s.mu.Lock()
	s.held = append(s.held, raw)
	s.mu.Unlock()
}

// takeHeld returns the oldest frame collectRepeats held back, if any.
func (s *Session) takeHeld() ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.held) == 0 {
		return nil, false
	}
	raw := s.held[0]
	s.held = s.held[1:]
	if len(s.held) == 0 {
		s.held = nil
	}
	return raw, true
}

// transmitBuilt makes one transmission of the frames build returns: built
// after carrier sense where the transceiver can do that, and before it where
// it cannot. Without batching, build must return a single frame; keyupRoom
// sees to that.
func (s *Session) transmitBuilt(ctx context.Context, build func(channelWait time.Duration) ([][]byte, error)) error {
	if cw, ok := s.tx.(ChannelWaitTransceiver); ok {
		if err := cw.SendBatchAfterWait(ctx, build); err != nil {
			return err
		}
		s.noteTransmitted()
		return nil
	}
	frames, err := build(0)
	if err != nil {
		return err
	}
	return s.sendGroup(ctx, frames)
}

// keyupRoom reports how many of these frames, in order, one transmitBuilt
// transmission can carry: one where the transceiver cannot batch, otherwise
// as many as its transmit-time limit allows. At least 1 for any frames at all.
func (s *Session) keyupRoom(frames [][]byte) int {
	_, batch := s.tx.(BatchTransceiver)
	_, wait := s.tx.(ChannelWaitTransceiver)
	if !batch && !wait {
		return min(1, len(frames))
	}
	return s.budgetRoom(frames)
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
