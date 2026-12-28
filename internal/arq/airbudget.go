package arq

import "time"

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
	// 105 groups, 190 kB, in the better part of half an hour. What it stops
	// is the station that is kept keyed for a stranger all day: with a second
	// for each of the four turnarounds that is 37% of the clock, for as long
	// as somebody feeds it. Bounded, it is at most 16 minutes of the
	// first hour and 6 of every hour after.
	//
	// There is no way to spend it on honest traffic only: nothing in a frame
	// says who sent it that a stranger could not write there too.
	relayAirCapacity = 10 * time.Minute
	relayAirRefill   = 10

	// nominalFrameKeyed stands for a frame's keyed time where the
	// transceiver cannot give one (KeyedTimer): a simulated channel, with no
	// airtime to bound. Half a refusal's 1.21 s, so that such a station is
	// held to about as many transmissions as a real one.
	nominalFrameKeyed = 600 * time.Millisecond

	// overBudgetLogEvery spaces the report of what a budget held back. One
	// line per frame would be a log anyone on the channel could fill.
	overBudgetLogEvery = time.Minute
)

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
