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
// Two of them exist, for the two things anybody can make a station do by
// sending it frames: answer (answerAir) and repeat (relayAir). Both are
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
	// to frames that ask nothing it has agreed to: a refused call, a repeated
	// call answered again, a disconnect repeated for the session before this
	// one, and the question put to a peer that seems to have called again
	// (askThePeer). Ten seconds keyed at once and a twentieth of the clock
	// after that.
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
	// Not on it, because they are what the station was told to do: accepting
	// a call while it listens, and answering the disconnect of the session it
	// is in. A caller that connects and disconnects over and over is thereby
	// not bounded, and LISTEN OFF is what stops it.
	answerAirCapacity = 10 * time.Second
	answerAirRefill   = 20

	// denialAirCapacity bounds the answers to a peer's question about a call
	// in this station's name (denyCall), refilled as answerAir is. A minute,
	// because running it dry is a way to end a session: a stranger that puts
	// the question to this station until it can say nothing more can then
	// call the peer in its name. At 0.84 s a denial (anyradio, the calling
	// rung) that takes 71 forged questions, and with the turnarounds more
	// than three minutes of continuous transmitting. A station willing to do
	// that can end the session by transmitting over it.
	denialAirCapacity = time.Minute

	// nominalFrameKeyed stands for a frame's keyed time where the
	// transceiver cannot give one (KeyedTimer): a simulated channel, with no
	// airtime to bound. Half a refusal's 1.21 s, so that such a station is
	// held to about as many transmissions as a real one.
	nominalFrameKeyed = 600 * time.Millisecond

	// overBudgetLogEvery spaces the report of what a budget held back. One
	// line per frame would be a log anyone on the channel could fill.
	overBudgetLogEvery = time.Minute
)

// mayAnswer reports whether the store for unasked answers has anything left
// for the answer named, and logs that it has not. Nothing is transmitted in
// its place: a refusal to answer is a transmission too, and a limit that sends
// one has not limited anything (the probe responder says the same). The cost
// is the caller's, which cannot tell this station from an absent one for as
// long as it lasts.
func (s *Session) mayAnswer(what string, f *wire.Frame) bool {
	if s.answerAir.open() {
		return true
	}
	s.answersHeldBack++
	if s.answersHeldAt.IsZero() || time.Since(s.answersHeldAt) >= overBudgetLogEvery {
		s.log.Warn("not answering: this station has used the airtime it gives to answers nobody arranged",
			"answer", what, "from", f.Src, "held_back", s.answersHeldBack,
			"at_once", answerAirCapacity, "then_one_second_in", answerAirRefill*time.Second,
			"next_report_after", overBudgetLogEvery)
		s.answersHeldBack, s.answersHeldAt = 0, time.Now()
	}
	return false
}

// spendAnswer charges an answer of these frames, at the rung in use now. One
// that goes by a route is charged once for itself and once for every relay on
// it. The route is the calling frame's, reversed, so it is whoever wrote that
// frame that names the relays, and each of them keys for as long as this
// station does.
func (s *Session) spendAnswer(hops int, frames ...[]byte) {
	var d time.Duration
	if s.oneKeyupFits(frames...) {
		d = s.keyedFor(frames...)
	} else {
		for _, f := range frames {
			d += s.keyedFor(f)
		}
	}
	s.answerAir.spend(d * time.Duration(1+hops))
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
