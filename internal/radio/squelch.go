package radio

import (
	"math"
	"sort"
	"sync"
	"time"
)

// A fixed busy threshold cannot be correct across hardware, and the evidence is
// unambiguous: on the bench, the same signal read 0.32 on a Pi's USB sound card
// and 0.0074 on a laptop's — a factor of forty-four. Both failure modes were
// observed live. A laptop's internal microphone jack read permanently busy from
// its own noise floor, so a connect attempt failed with "channel busy" having
// never transmitted. A USB card read permanently clear even mid-reception, so
// carrier sense was blind and the station would have transmitted over a peer.
//
// The second is the one that matters. Transmitting on top of someone because
// the squelch is deaf is how a new mode becomes unwelcome on a shared channel.
//
// So the threshold is measured rather than configured: learn what silence sounds
// like on this particular card, and call the channel busy when it is meaningfully
// louder than that.

// squelch derives a busy threshold from the observed noise floor.
//
// It keeps a reservoir of recent level samples and takes a low percentile as the
// floor. A percentile rather than a mean, because a mean is dragged upward by any
// signal that arrives during the measurement — and the one thing guaranteed to
// happen while calibrating on a live channel is that somebody transmits.
type squelch struct {
	mu sync.Mutex

	samples []float64 // recent levels, oldest first
	cap     int

	floor     float64 // measured noise floor
	threshold float64 // floor * marginDB, in linear terms
	ready     bool
	// overridden means the threshold was configured, not measured, and
	// observe must leave it alone. See override.
	overridden bool
	learnedAt  time.Time
	// awayRun counts consecutive readings far from the floor, in either
	// direction. See squelchRebaseline.
	awayRun int

	marginDB float64
	minFloor float64
}

const (
	// squelchMarginDB is how far above the noise floor a signal must sit before
	// the channel counts as occupied. 6 dB is a factor of two in amplitude:
	// comfortably above the floor's own variation, comfortably below a real
	// signal, which on a quiet channel arrives tens of dB up.
	squelchMarginDB = 6.0

	// squelchMinSamples is how many level readings are needed before the
	// estimate is trusted. At one reading per capture chunk (100 ms) this is a
	// couple of seconds of listening.
	squelchMinSamples = 20

	// squelchWindow bounds the reservoir so the floor tracks conditions
	// changing through the day rather than averaging over all of history.
	squelchWindow = 600 // 100 ms chunks -> about a minute

	// squelchFloorPercentile picks the quiet end of the distribution. The
	// tenth percentile is low enough to ignore intermittent traffic and high
	// enough not to latch onto a single anomalously quiet reading.
	squelchFloorPercentile = 0.10

	// squelchRebaseline is how many consecutive readings far from the current
	// floor mean the channel itself has changed, rather than something passing
	// through it. Thirty readings is about three seconds.
	//
	// The reservoir alone recovers from a step, but only after the whole
	// window has rolled over — a minute — and a connect attempt gives up in
	// thirty seconds. Measured on the air: a station heard several
	// transmissions, its floor followed them down to -47 dBFS, and it then
	// read its own unchanged -22.8 dBFS hiss as a busy channel and refused to
	// transmit until the reservoir aged out. The call failed with "channel
	// busy for 30s" having never keyed.
	squelchRebaseline = 30

	// squelchAwayRatio is how far from the floor counts as "not the floor" for
	// that purpose: a factor of four in amplitude, 12 dB, well outside the
	// floor's own variation in either direction.
	//
	// In either direction, and that is the part worth pausing on. A signal
	// arriving on an FM receiver with the squelch open makes the channel
	// QUIETER, because capture replaces the hiss — so the level departs
	// downward, not upward, and a floor that follows it is learning a signal
	// and calling it silence.
	squelchAwayRatio = 4.0

	// squelchAbsoluteMin keeps a digitally silent input — a disconnected card,
	// or a backend that returns zeros — from producing a threshold of zero,
	// which would read as permanently busy.
	squelchAbsoluteMin = 1e-5
)

func newSquelch() *squelch {
	return &squelch{
		cap:      squelchWindow,
		marginDB: squelchMarginDB,
		minFloor: squelchAbsoluteMin,
		// Off unless asked for, same reasoning and same confounded A/B as the
		// reply exemption in radio.go: the freeze-on arms completed nothing,
		// but they also ran last on the weakest batteries.
	}
}

// observe records one level reading, taken while not transmitting.
func (s *squelch) observe(level float64) {
	if math.IsNaN(level) || level < 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.overridden {
		return
	}

	// A sustained departure in either direction is the channel changing, not
	// traffic crossing it, and the reservoir is then describing a radio that
	// no longer exists. Start again from what is actually arriving.
	if s.ready && (level > s.floor*squelchAwayRatio || level < s.floor/squelchAwayRatio) {
		s.awayRun++
		if s.awayRun >= squelchRebaseline {
			s.samples = s.samples[:0]
			s.awayRun = 0
		}
	} else {
		s.awayRun = 0
	}

	// A reading far BELOW the floor is FM capture quieting: a station is
	// transmitting and the receiver has swapped its hiss for their carrier's
	// silence. It says nothing about what this channel's quiet sounds like,
	// and feeding it to a floor computed as a low percentile drags the floor
	// down for the whole window — after which the returning hiss reads as a
	// busy channel, and every transmission this station wants to make waits
	// out a phantom. Measured live: seven carrier-sense holds up to 4.4 s on
	// a caller whose partner was transmitting nothing at all.
	//
	// So quieting is kept out of the reservoir. The re-baseline above still
	// runs — a channel that genuinely goes quiet and stays quiet is adopted
	// after squelchRebaseline readings — so a real drop in the floor is
	// followed, just not a transient one.

	s.samples = append(s.samples, level)
	if len(s.samples) > s.cap {
		s.samples = s.samples[len(s.samples)-s.cap:]
	}
	if len(s.samples) < squelchMinSamples {
		return
	}
	s.recomputeLocked()
}

func (s *squelch) recomputeLocked() {
	sorted := make([]float64, len(s.samples))
	copy(sorted, s.samples)
	sort.Float64s(sorted)

	idx := int(float64(len(sorted)) * squelchFloorPercentile)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	floor := math.Max(sorted[idx], s.minFloor)

	s.floor = floor
	s.threshold = floor * math.Pow(10, s.marginDB/20) // amplitude ratio, not power
	s.ready = true
	s.learnedAt = time.Now()
}

// busy reports whether a level counts as an occupied channel.
//
// Before the floor has been learned the answer is always yes. Assuming the
// channel is busy while we do not yet know what quiet sounds like is the safe
// direction to be wrong in: it delays our first transmission by a second or two,
// where the opposite would transmit over whoever is already there.
func (s *squelch) busy(level float64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return true
	}
	return level > s.threshold
}

// state reports the current estimate for logging and status.
func (s *squelch) state() (floor, threshold float64, ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.floor, s.threshold, s.ready
}

// override fixes the threshold explicitly, disabling measurement. An operator
// who knows their station may want this; it is not the default because a
// hardcoded number cannot be right across hardware.
//
// Disabling means observe stops recording altogether, not merely that the
// first reading is ignored. The capture loop calls observe on every chunk
// regardless, and it used to be that the first recompute, twenty readings in,
// quietly replaced the configured threshold with a measured one — so an
// override lasted two seconds and then became whatever was on the channel at
// that moment.
func (s *squelch) override(threshold float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threshold = threshold
	s.floor = threshold / math.Pow(10, s.marginDB/20)
	s.ready = true
	s.overridden = true
}

// dB renders a linear level as decibels relative to full scale, which is how
// operators and every other piece of audio software talk about levels.
func dBFS(level float64) float64 {
	if level <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(level)
}
