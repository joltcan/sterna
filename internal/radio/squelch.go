package radio

import (
	"math"
	"sort"
	"sync"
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
	// bands holds the noise-band reading taken with each of samples, when the
	// radio measures one; see observeBand.
	bands []float64
	cap   int

	floor     float64 // measured noise floor
	threshold float64 // floor * marginDB, in linear terms
	// band is the noise band's floor, measured the way floor is; zero while
	// there is none. See squelchBandRatio.
	band  float64
	ready bool
	// overridden means the threshold was configured, not measured, and
	// observe must leave it alone. See override.
	overridden bool
	// upRun, departRun and silentRun count consecutive readings over the
	// threshold, departed below the floor, and at the chain's own silence.
	// See squelchRebaseline and squelchDepartureAdopt.
	upRun, departRun, silentRun int
	// traffic says the receiver found a frame in the audio of the reading
	// about to be observed; see heardTraffic.
	traffic bool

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

	// squelchRebaseline is how many consecutive readings over the threshold
	// with no frame heard in them, or at the chain's own silence under the
	// floor, mean the channel itself has changed rather than something
	// passing through it. Thirty readings is about three seconds.
	//
	// The reservoir alone recovers from a step, but only after the whole
	// window has rolled over — a minute — and a connect attempt gives up in
	// thirty seconds. Measured on the air: a station heard several
	// transmissions, its floor followed them down to -47 dBFS, and it then
	// read its own unchanged -22.8 dBFS hiss as a busy channel and refused to
	// transmit until the reservoir aged out. The call failed with "channel
	// busy for 30s" having never keyed. That downward half is now kept out of
	// the reservoir altogether (see squelchDepartureAdopt); a level turned up
	// and a squelch closed are what this still follows.
	//
	// Upward it counts from the threshold, not from 12 dB as it once did.
	// With departures kept out of the reservoir a level turned up 6 to 12 dB
	// never reached a 12 dB line and read busy until the reservoir rolled
	// over. Replayed with the volume up 9 dB from 20 s into the recordings of
	// 2026-09-25 to 28 (the 38 on the normal path), the hiss read busy for a
	// median of 53.0 s per recording at birch and 51.5 s at alder that way,
	// and 4.8 s at both this way. The old rule read 15.8 and 44.9 s, 14.1 s
	// of birch's already there at constant volume, where this rule reads a
	// tenth of a second at the most. A frame heard restarts the count; see
	// heardTraffic.
	//
	// What the upward half costs, and it is a cost in the direction this
	// file exists to avoid: the rule cannot tell a volume knob from a
	// signal. Anything that holds over the threshold for thirty readings
	// with no frame found in it starts the floor again, twenty readings
	// later the floor is that signal, and the channel reads clear with it
	// still there (a constant level 20 dB over the floor: clear at the 49th
	// reading). Voice, another mode or a carrier through a closed squelch
	// would be read that way, and the station could then key over it. The
	// security review of 2026-12-28 raised it (M-5) and asked for a narrower
	// rule if the recordings supported one. They do not, either way:
	//
	//   - Replayed through this code (TestForeignSignalReplay), the 22
	//     different station recordings in debug/ (one is there under two
	//     names), heard as anyradio and as dataport, and two
	//     recordings of VARA FM calls from 2026-11-13, never started the
	//     floor again: 0 times in 13,074 readings per profile and 0 in 712.
	//     The far station arrives under the hiss in the open-squelch ones,
	//     and in the cabled ones no transmission holds three seconds
	//     without a gap. So none of these shows the rule adopting a
	//     signal, and none can show a narrower rule refusing one. (Captures a
	//     transmitting station made of itself do set it off in replay: its
	//     receive mute is adopted as silence and the hiss is a rise when it
	//     returns. A live station does not judge audio from its own keyups.)
	//     Simulated audio does show it: in the link simulator's dump of
	//     TestCarrierSenseGiveUpTearsTheSessionDown (debug/link/, 2026-08-07)
	//     steady noise 50 dB over the cable's floor is adopted at 5.7 s, and
	//     220 readings (240 as dataport) read clear that would have read
	//     busy. That test itself runs on a fixed BusyThreshold, which adopts
	//     nothing, so it does not show this.
	//   - "Adopt only a steady level" does not separate the cases. With the
	//     volume turned up 9 dB from 20 s in (STERNA_FOREIGN_GAIN=20:9,
	//     anyradio), nine of the 22 set the rule off. The thirty readings
	//     before the first time spread 2.2 and 2.4 dB in the two that were
	//     idle hiss just then and 7.6 to 44.3 dB in the seven with traffic
	//     among them, and a steady foreign signal spreads less than hiss
	//     does. In six of the nine the noise band rose with the level (9.5
	//     to 11.3 dB against 9.5 to 10.3 dB), which is what a gain change
	//     does to every band at once; whether a foreign signal's band rises
	//     differently needs a recording of one.
	//
	// So the rule stands as measured and the limit is written where an
	// operator reads it: SECURITY.md, README and docs/FIELD-TEST.md.
	squelchRebaseline = 30

	// squelchAwayRatio is how far under the floor a reading of the chain's
	// own silence must be to count as the floor going away rather than being
	// the floor, for that purpose: a factor of four in amplitude, 12 dB.
	squelchAwayRatio = 4.0

	// squelchAbsoluteMin keeps a digitally silent input — a disconnected card,
	// or a backend that returns zeros — from producing a threshold of zero,
	// which would read as permanently busy.
	squelchAbsoluteMin = 1e-5
)

// Carrier sense is symmetric: a level far BELOW the floor is a busy channel
// too.
//
// With the radio's squelch open a station idles on hiss and learns its floor
// from it. A signal arriving on an FM receiver does not add to the hiss, it
// replaces it — capture quiets the receiver — so the level departs downward,
// and a rule that only looks up reads the channel clear while a station is
// transmitting. Measured on the 42 recordings of 2026-09-25 to 28, two
// stations idle in open-squelch hiss, replayed through this code a 100 ms
// reading at a time: the idle hiss never fell more than 1.5 dB under its
// floor, while birch heard alder's carrier a median 23.5 dB under it, alder's
// frames 19.8 dB under it, and its own receive mute 59 dB under it — on the
// normal path; in the two runs flagged as a degraded path alder's frames came
// within 5.5 dB. Of the 165 keyups either station asked for while the
// other's carrier was still up, carrier sense read clear for all but 18, and
// those 18 it caught only because its floor had been dragged down (see
// below).
//
// So a reading squelchMarginDB or more under the floor is busy, mirroring the
// margin above it — unless it is under squelchSilence, the capture chain's
// own silence, which is a closed squelch or a receive mute and is the channel
// clear. The same rule as the receiver's gate (phy/ofdm departureRatio), for
// the same reason; they measure different things, 5 ms mean squares there and
// 100 ms peaks here, so the figures below are this reading's own.
//
// A closed squelch is left alone. Its floor is the chain's silence — birch's
// closed-squelch recording reads about -79 dBFS here — and nothing lies
// between squelchSilence and a floor that far down, so there the busy
// decision is the old one; only a dropout 12 dB or more under that floor is
// now kept out of it.
//
// Departures and silence are kept out of the reservoir, and that half is not
// optional. Fed to a floor computed as a low percentile, the readings far
// under the hiss — the receive mute, the station's own keyed floor still
// coming out of the capture after it unkeys, the quieting — drag the floor
// down onto them, and then the returning hiss reads busy and every
// transmission waits out a phantom: seven carrier-sense holds up to 4.4 s on
// a caller whose partner was transmitting nothing, measured live in August
// 2026, and in the replay above 20 of the requests made on a clear channel
// held for 48 s in all. Of those 20 floors, 11 sat at the mute or keyed-floor
// level and 6 at the quieting's. With both kept out, 5 read busy, for one or
// two readings each, every one of them a reading of the far carrier itself
// at or just before its drop. Keeping out only the silence was not enough:
// replayed that way the floor still collapsed. An environment that really
// does go quieter is adopted once nothing has read at the floor for
// squelchDepartureAdopt, and silence once it has lasted squelchRebaseline.
//
// One cost measured and left in place: a station whose own keyed floor sits
// above squelchSilence reads it as a departure for the one or two readings
// it takes to come out of the capture after unkey, and the noise band often
// for one more. alder's does, at -48 dBFS, so it reads busy for 0.1 to 0.4 s
// after its keyups, mostly 0.2 to 0.3, and tells its host so; no request in
// the replay fell there. Ignoring a departure for up to five readings after
// our own unkey was tried: the tail often runs straight on into the far
// station's answer, and on the normal path 76 of alder's readings of the far
// carrier and 11 under its frames then read clear.
//
// Two stations measured, not more, and one radio pair; the figures are
// theirs, and so is the limit the noise band exists to close (see
// squelchBandRatio).
const (
	// squelchSilence is the level under which a reading is the capture
	// chain's own silence rather than a quieted carrier: -63 dBFS. Measured
	// here: birch's receive mute at -76 dBFS and under, its closed squelch
	// about -79, its own keyed floor after unkey at -66.6 and under, and the
	// quietest quieted carrier at either station -58.9; the line sits midway
	// between the last two. It is not the receiver gate's -76 dBFS line
	// (phy/ofdm departureSilence) plus the ten or so decibels a 100 ms peak
	// stands over a 5 ms mean square, -66, though that was the first guess:
	// replayed with the line at -72, 522 readings turned busy, almost all of
	// them birch's keyed floor just after its keyups, and at -69, 38. From
	// -60 to -66 every reading of the replay was the same.
	squelchSilence = 7e-4

	// squelchDepartureAdopt is how long, in readings, nothing may read at the
	// floor — every reading a departure under it or the chain's silence —
	// before that is taken as the channel changing, a receive volume turned
	// down, rather than traffic: thirty seconds. A transmission ends with its
	// carrier dropping and the hiss comes back between transmissions; a
	// volume turned down never comes back to the floor. The count restarts
	// at each of our own keyups too (see ownKeyupEnded), so it measures one
	// far transmission and what follows it; the longest in the replay of
	// 2026-09-25 to 28 was 16.5 s, on a degraded-path recording (16.0 s on
	// the normal path), and thirty seconds leaves nearly twice that.
	//
	// It is counted through frames and through the radio's mutes. Counted as
	// departures with no frame heard, as the upward run is, a volume turned
	// down 9 dB 20 s into each recording had to wait for a stretch of that
	// length with no frame and no mute in it; with sixty seconds the hiss read
	// busy for a median 84 s per recording at birch and 86 s at alder (on the
	// normal path, as below).
	//
	// The cost, replayed with the volume down 9 dB: on the normal path the
	// hiss read busy for a median 46.2 s per recording at birch and 54.2 s at
	// alder, 105.8 s at the most. The old rule read 14.1 s at birch there too,
	// but that is its phantom holds, there at constant volume as well; it
	// reads nothing under its floor busy. Turned down 7 dB, part of the hiss
	// stays within squelchMarginDB of the floor and the floor follows it: 4.2
	// and 4.4 s. The 9 dB figure is pessimistic at alder, which has no receive
	// mute: the replay keeps every keyup the station made, and a station
	// reading busy through a volume turned down could not have made them. At
	// birch it is not: its replies go out in the mutes that follow the far
	// carrier, and each restarts the count, so while the far station keeps
	// transmitting birch keeps replying and the new floor waits for a pause.
	squelchDepartureAdopt = 300

	// squelchBandRatio is how far under its own floor the noise band must
	// fall to be a departure: a factor of four in power, 6 dB, the same
	// margin as the level.
	//
	// The level alone cannot see a station whose frames arrive as loud as the
	// hiss they replace. alder heard birch's frames from 2.7 dB under its floor
	// to 0.4 dB over it, well inside squelchMarginDB, so the level read every
	// one of them clear: of the 50 times alder decoded one of birch's frames
	// with more of the same keyup to come — the moment a relay would transmit
	// — the level alone read a clear channel before that keyup ended in 20.
	// The noise band is where the difference shows: the band between the
	// receive highpass and the lowest carrier, where the waveform puts
	// nothing and the hiss is all there is, and capture quiets it whatever the
	// carriers carry. There alder's hiss never fell more than 2.0 dB under the
	// band's floor and birch's frames sat 8.3 dB or more under it, so the line
	// at 6 dB has 4 dB to spare on one side and 2.3 on the other; with it the
	// replay held all 50. It is measured only where a profile leaves such a
	// band — see noiseBandFor.
	squelchBandRatio = 4.0
)

func newSquelch() *squelch {
	return &squelch{
		cap:      squelchWindow,
		marginDB: squelchMarginDB,
		minFloor: squelchAbsoluteMin,
	}
}

// noBand stands for a noise-band reading the radio does not take.
const noBand = -1.0

// observe records one level reading, taken while not transmitting.
func (s *squelch) observe(level float64) { s.observeBand(level, noBand) }

// observeBand records one level reading with the noise band's power over the
// same audio, or noBand.
func (s *squelch) observeBand(level, band float64) {
	if math.IsNaN(level) || level < 0 {
		return
	}
	if math.IsNaN(band) || band < 0 {
		band = noBand
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { s.traffic = false }()
	if s.overridden {
		return
	}

	// A sustained change is the channel changing, not traffic crossing it,
	// and the reservoir is then describing a radio that no longer exists.
	// Start again from what is actually arriving.
	if s.ready {
		departed := s.departedLocked(level, band)
		silent := level < squelchSilence && level < s.floor/squelchAwayRatio
		// A transmission this station can hear frames in is traffic however
		// long it has lasted, and the channel changing is a level that holds
		// with none; see heardTraffic.
		s.upRun = countRun(s.upRun, level > s.threshold && !s.traffic)
		s.departRun = countRun(s.departRun, departed || silent)
		s.silentRun = countRun(s.silentRun, silent)
		switch {
		case s.upRun >= squelchRebaseline, s.silentRun >= squelchRebaseline,
			s.departRun >= squelchDepartureAdopt:
			s.samples, s.bands = s.samples[:0], s.bands[:0]
			s.upRun, s.departRun, s.silentRun = 0, 0, 0
		case (departed || silent) && len(s.samples) >= squelchMinSamples:
			// A departure is a station transmitting, and a mute or a dropout
			// under a floor of hiss is not what this channel's quiet sounds
			// like either; see squelchSilence. Not while the reservoir is
			// starting again, though: until it has relearned, these are
			// judged against the floor it is replacing, and keeping them out
			// would keep it from ever relearning.
			return
		}
	}

	s.samples = append(s.samples, level)
	if len(s.samples) > s.cap {
		s.samples = s.samples[len(s.samples)-s.cap:]
	}
	if band != noBand {
		s.bands = append(s.bands, band)
		if len(s.bands) > s.cap {
			s.bands = s.bands[len(s.bands)-s.cap:]
		}
	}
	if len(s.samples) < squelchMinSamples {
		return
	}
	s.recomputeLocked()
}

// heardTraffic says the receiver found a frame, decoded or not, in the audio
// of the reading about to be observed.
//
// It is what tells a loud transmission from a level turned up. A data group
// through a closed squelch holds far over the threshold for as long as it
// lasts, and was adopted as the floor after three seconds before this, after
// which carrier sense read the rest of the group clear. It plays no part
// downward, where frames arrive through a volume turned down as well; see
// squelchDepartureAdopt.
func (s *squelch) heardTraffic() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traffic = true
}

// ownKeyupEnded marks the first reading after this station's own
// transmission, and restarts the counts that adopt a new floor.
//
// A station keys only on a clear reading, and hears nothing while it is
// keyed, so a run that spans its own transmission is an exchange, not the
// channel changing. Counted across them, the longest run with nothing at the
// floor in the replay of 2026-09-25 to 28 was 29.5 s, at alder: two of birch's
// keyups with alder's own acknowledgement between, half a second under
// squelchDepartureAdopt. Restarted at each of our keyups, a run is one far
// transmission and what follows it, 16.5 s at the longest (on a
// degraded-path recording; 16.0 s on the normal path).
func (s *squelch) ownKeyupEnded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upRun, s.departRun = 0, 0
}

func countRun(run int, now bool) int {
	if now {
		return run + 1
	}
	return 0
}

func (s *squelch) recomputeLocked() {
	s.floor = math.Max(lowPercentile(s.samples), s.minFloor)
	s.threshold = s.floor * math.Pow(10, s.marginDB/20) // amplitude ratio, not power
	// The band's floor is taken the way the level's is, a low percentile, so
	// traffic heard through it cannot raise it; with fewer readings than the
	// level needs there is no band floor, and no departure measured in it.
	s.band = 0
	if len(s.bands) >= squelchMinSamples {
		s.band = lowPercentile(s.bands)
	}
	s.ready = true
}

func lowPercentile(x []float64) float64 {
	sorted := make([]float64, len(x))
	copy(sorted, x)
	sort.Float64s(sorted)
	idx := int(float64(len(sorted)) * squelchFloorPercentile)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// departedLocked reports whether a reading departs below the floor: see
// squelchSilence and squelchBandRatio.
func (s *squelch) departedLocked(level, band float64) bool {
	if !s.ready || s.overridden || level < squelchSilence {
		return false
	}
	if level < s.floor/math.Pow(10, s.marginDB/20) {
		return true
	}
	return band != noBand && s.band > 0 && band < s.band/squelchBandRatio
}

// busy reports whether a level counts as an occupied channel.
//
// Before the floor has been learned the answer is always yes. Assuming the
// channel is busy while we do not yet know what quiet sounds like is the safe
// direction to be wrong in: it delays our first transmission by a second or two,
// where the opposite would transmit over whoever is already there.
func (s *squelch) busy(level float64) bool { return s.busyBand(level, noBand) }

// busyBand is busy for a reading taken with the noise band's power, or noBand.
func (s *squelch) busyBand(level, band float64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		return true
	}
	if math.IsNaN(band) || band < 0 {
		band = noBand
	}
	return level > s.threshold || s.departedLocked(level, band)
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
