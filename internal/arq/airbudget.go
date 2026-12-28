package arq

import (
	"time"

	"github.com/joltcan/sterna/wire"
)

// airBudget bounds how long other stations can keep this one keyed. It is a
// store of transmitter time: full when the station starts, drawn down by what
// each transmission keys for, and filled again at a fixed share of the clock
// up to its capacity. So a run of transmissions goes out as asked while the
// store lasts, and no run however long gets more than the share after it.
//
// There is one for each thing anybody can make a station do by sending it
// frames: answer a call it has not agreed to take (answerAir), take one
// (callerAir), deny a call in its own name (denialAir) and repeat (relayAir).
// Separate, so that spending one does not silence another. All are
// constants and there is no setting, because the operator of an unattended
// station has no figure to put in one: too low breaks honest calls in a way
// nobody sees, and too high is the hole again.
//
// It is counted in time and not in transmissions because a frame's length is
// partly the other station's to choose: the answer to a call carries the
// caller's callsign, which may be 255 octets.
//
// A transmission is admitted while anything is left and then charged whole,
// so the last one can overdraw by its own length, and what is owed is paid
// back before the next. Refusing one the store cannot cover whole would
// silence a station for good about any frame longer than its capacity.
//
// Charged when it is attempted and not credited back when it fails, for the
// probe responder's reason (probe.Responder.Admit): a send that failed has
// occupied the transmit path, and may have keyed.
//
// Not guarded: every transmission is made from the run loop, and so is every
// use of this.
type airBudget struct {
	capacity time.Duration
	// refill is how much clock buys one unit of transmitter time: 20 for a
	// twentieth of the clock.
	refill int
	left   time.Duration
	at     time.Time // when left was last brought up to date
	now    func() time.Time
}

func newAirBudget(capacity time.Duration, refill int) airBudget {
	return airBudget{capacity: capacity, refill: refill, left: capacity, now: time.Now}
}

// open reports whether a transmission may be made on this budget now.
func (b *airBudget) open() bool {
	now := b.now()
	if !b.at.IsZero() {
		b.left = min(b.capacity, b.left+now.Sub(b.at)/time.Duration(b.refill))
	}
	b.at = now
	return b.left > 0
}

func (b *airBudget) spend(d time.Duration) { b.left -= d }

const (
	// relayAirCapacity and relayAirRefill bound what a -digipeat station
	// repeats for others: ten minutes keyed at once, and a tenth of the
	// clock after that.
	//
	// Ten minutes is a long transfer. At the shipped anyradio and QAM16-3/4 a
	// full group is 4.89 s keyed and its acknowledgement 0.78 s (KeyedTime),
	// and a relay repeats both for 1792 octets, so ten minutes carries about
	// 105 groups, 190 kB, in the better part of half an hour, and 40 kB at
	// BPSK-1/2. What it stops
	// is the station that is kept keyed for a stranger all day: with a second
	// for each of the four turnarounds that is 37% of the clock, for as long
	// as somebody feeds it. Bounded, it is at most 16 minutes of the
	// first hour and 6 of every hour after.
	//
	// There is no way to spend it on honest traffic only: nothing in a frame
	// says who sent it that a stranger could not write there too.
	relayAirCapacity = 10 * time.Minute
	relayAirRefill   = 10

	// answerAirCapacity and answerAirRefill bound the answers a station gives
	// to frames that ask nothing it has agreed to: a refused call, and a
	// disconnect repeated for the session before this one. Ten seconds keyed
	// at once and a twentieth of the clock after that.
	//
	// A refusal is an identification and a CONNACK in one transmission: at
	// the calling rung 1.21 s on anyradio, 1.07 s on dataport and 0.94 s on
	// dataport-wide, and 1.60 s on anyradio at BPSK-1/2 (KeyedTime, two
	// six-letter callsigns). So the store holds an answer to every one of the
	// six attempts of a call even at the slowest rung, and to eight calls
	// that hear their first answer on the default profile. After that one
	// refusal in 24 s is what a twentieth of the clock pays for, which is
	// inside the half minute a call goes on trying: a caller that meets an
	// empty store is still answered, if nobody else takes the answer first.
	// Fed without end, the station is keyed for at most 190 s of the first
	// hour and 180 s of each one after, 5%. A datagram's sender is held to
	// 14.3% and a probe responder at its operator's fastest setting to 13.6%.
	//
	answerAirCapacity = 10 * time.Second
	answerAirRefill   = 20

	// callerAirCapacity and callerAirRefill bound what a station transmits
	// for the calls it takes: the acceptance, the acceptance repeated for a
	// caller that missed it, the DISCACK that ends such a session, and the
	// question put to a peer that seems to have called again (askThePeer).
	// The relay's figures, ten minutes keyed at once and then a tenth of the
	// clock.
	//
	// Listening is agreeing to all of it, and it had no bound for that
	// reason. But a call and its disconnect cost a stranger two frames under
	// any callsign, and one after the other, a frame every 2 s, they kept a
	// station in its default configuration keyed for half of every hour, and
	// two relays of the stranger's choosing with it. A session opened and
	// closed is 2.4 s of this station's keying on anyradio, so the store is
	// some 250 of them at once and then 150 an hour, which no gateway's
	// honest callers come near. Its data is not counted: that goes by the
	// host.
	//
	// Not on answerAir, whose ten seconds a stranger empties with a few
	// calls that are refused. A caller whose CONNACK was lost was then not
	// answered again and the station sat connected to nobody, and a peer that
	// had restarted could not be asked about.
	//
	// denialAir has the same figures and is a store of its own, because
	// running it dry is a way to end a session: a stranger that puts the
	// question to this station until it can say nothing more can then call
	// the peer in its name (denyCall). At 0.84 s a denial (anyradio, the
	// calling rung) that takes some 700 forged questions; by a route with
	// relays, which are charged for too, 350 with one and 240 with two.
	callerAirCapacity = 10 * time.Minute
	callerAirRefill   = 10

	// nominalFrameKeyed stands for a frame's keyed time where the
	// transceiver cannot give one (KeyedTimer): a simulated channel, with no
	// airtime to bound. Half a refusal's 1.21 s, so that such a station is
	// held to about as many transmissions as a real one.
	nominalFrameKeyed = 600 * time.Millisecond

	// overBudgetLogEvery spaces the report of what a budget held back. One
	// line per frame would be a log anyone on the channel could fill.
	overBudgetLogEvery = time.Minute
)

// mayAnswer reports whether the store b has anything left for the answer
// named, and logs that it has not. Nothing is transmitted in
// its place: a refusal to answer is a transmission too, and a limit that sends
// one has not limited anything (the probe responder says the same). The cost
// is the caller's, which cannot tell this station from an absent one for as
// long as it lasts.
func (s *Session) mayAnswer(b *airBudget, what string, f *wire.Frame) bool {
	if b.open() {
		return true
	}
	s.answersHeldBack++
	if s.answersHeldAt.IsZero() || time.Since(s.answersHeldAt) >= overBudgetLogEvery {
		s.log.Warn("not answering: this station has used the airtime it gives to what other stations make it send",
			"answer", what, "from", f.Src, "held_back", s.answersHeldBack,
			"at_once", b.capacity, "then_one_second_in", time.Duration(b.refill)*time.Second,
			"next_report_after", overBudgetLogEvery)
		s.answersHeldBack, s.answersHeldAt = 0, time.Now()
	}
	return false
}

// spendAnswer charges an answer of these frames to b, at the rung in use now. One
// that goes by a route is charged once for itself and once for every relay on
// it. The route is the calling frame's, reversed, so it is whoever wrote that
// frame that names the relays, and each of them keys for as long as this
// station does.
func (s *Session) spendAnswer(b *airBudget, hops int, frames ...[]byte) {
	var d time.Duration
	if s.oneKeyupFits(frames...) {
		d = s.keyedFor(frames...)
	} else {
		for _, f := range frames {
			d += s.keyedFor(f)
		}
	}
	b.spend(d * time.Duration(1+hops))
}

// spendIdentified charges callerAir with a frame of this type to dst, by the
// session's route, and the identification sent with it (sendIdentified).
func (s *Session) spendIdentified(t wire.Type, dst string) {
	s.mu.Lock()
	hops := len(s.path.Hops)
	s.mu.Unlock()
	raw, err := s.frameBytes(t, dst, wire.ReasonNormal, nil)
	if err != nil {
		return // and so it will not be sent either
	}
	id, err := s.idFrame()
	if err != nil {
		return
	}
	s.spendAnswer(&s.callerAir, hops, id, raw)
}

// keyedFor is how long one transmission of these frames keys the
// transmitter, at the rung in use now.
func (s *Session) keyedFor(frames ...[]byte) time.Duration {
	kt, ok := s.tx.(KeyedTimer)
	if !ok {
		return time.Duration(len(frames)) * nominalFrameKeyed
	}
	sizes := make([]int, len(frames))
	for i, f := range frames {
		sizes[i] = len(f)
	}
	return kt.KeyedTime(sizes)
}
