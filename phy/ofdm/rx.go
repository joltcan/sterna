package ofdm

// Receiver.
//
// Order of operations, and why:
//
//  1. burst gate     - find the energetic region, so the envelope estimator is
//                      not confused by silence
//  2. Schmidl & Cox  - a symbol with two identical halves gives a
//                      power-normalised timing metric that does not care about
//                      level or channel; the technique is aicodix's, the
//                      numerology is not
//  3. matched filter - refine timing to the sample against the known sync
//                      symbol
//  4. reference pair - two identical symbols give the channel estimate and,
//                      via a Theil-Sen fit of their phase difference against
//                      carrier index, a first sample-clock estimate
//  5. header         - mode and length, CRC-16 protected: this is the gate
//                      that keeps noise from being reported as a frame
//  6. data           - per-symbol pilot tracking of gain, common phase and
//                      timing slope; integer window nudging keeps the FFT
//                      inside the cyclic prefix as the clocks diverge
//  7. block FEC      - soft Viterbi per block, each with its own CRC

import (
	"slices"
	"sort"
	"time"

	"github.com/joltcan/sterna/internal/gatediag"
	"github.com/joltcan/sterna/phy"

	"math"
	"math/cmplx"
)

// burstThreshold is how far above the measured noise floor a block must sit to
// count as signal — 13 dB, which clears the floor comfortably without needing
// the burst to be loud.
const burstThreshold = 20.0

// BurstThresholdDB is burstThreshold expressed in dB, for callers that want
// to report how much margin a signal has over the gate.
//
// The margin is the number that decides whether a transmission is gated as
// ONE region or shredded into fragments, and until 2026-09-04 nothing printed
// it. A signal sitting 2 dB over the threshold has its mask flicker on
// ordinary envelope variation: measured at the gate's own 5.3 ms resolution,
// a 1.576 s frame came apart into runs of 0.374 s, and acquisition failed on
// every one of them because the frame was never whole in any region. Loud
// signal, gate firing, nothing decoded, zero Undecoded — and the cause was a
// two-decibel margin nobody could see.
const BurstThresholdDB = 13.0

// nvFloor is the smallest noise variance any estimator here will report, which
// caps a reported SNR at 60 dB. Nothing on air is that quiet; the floor exists
// because the simulator's noiseless wire really does leave a residual of zero,
// and because a zero divisor in the LLR scaling would produce NaNs rather than
// confident bits.
const nvFloor = 1e-6

// BlockStatus reports which blocks of the last frame verified, which is what a
// selective-repeat ARQ needs. An alias rather than a local type since
// phy.Sounding started carrying it: ofdm imports phy, not the other way round,
// so the type has to live below this package, and an alias keeps every
// existing caller compiling unchanged.
type BlockStatus = phy.BlockStatus

// Rx is the demodulator.
var _ phy.Receiver = (*Rx)(nil)

type Rx struct {
	// prof is the carrier layout this receiver demodulates. It comes from the
	// Waveform that made it and never changes. A receiver of the wrong profile
	// cannot acquire a burst at all — see the note on Profile — so this is not
	// a hint, it is the whole contract.
	prof *Profile
	// hp removes sub-audible energy the radio adds under the signal; see
	// newHighpass.
	hp   *highpass
	plan *fftPlan
	win  []complex128 // FFT scratch, reused per symbol
	buf  []float64
	base int64 // absolute sample index of buf[0]
	done int   // samples of buf already scanned
	// pendingTried is the buffer length at the last streaming-decode attempt
	// that found nothing, so a still-arriving burst is not re-scanned on
	// every chunk — only once at least streamRetryGrowth more audio exists.
	// Zeroed when a streaming decode succeeds and adjusted when Process
	// trims the buffer.
	pendingTried int
	// allLoud counts consecutive trackFloor looks in which no block of the
	// buffer was below the busy threshold, in steps of audio rather than in
	// calls; see floorStep and floorDeafAfter.
	allLoud float64
	// heardAt is the absolute end of the first decoded frame that no quiet
	// block has yet followed, or zero. For pendingBurstMax from there the
	// all-loud count does not run; see floorDeafAfter.
	heardAt int64
	// floorAt is the absolute sample index of the end of the buffer the floor
	// tracker last looked at; see floorStep.
	floorAt int64
	// idleRef is the floor the channel idled at, held while a departure below
	// it or the chain's own silence is in the window; see followIdle.
	idleRef float64
	// departing is set while a sustained departure is in progress; see
	// departureRatio.
	departing bool

	// measurements from the most recent frame attempt
	mer         []float64 // per-carrier MER in dB
	snrDB       float64
	floor       float64 // tracked noise floor, deliberately surviving Reset
	learned     bool    // floor has measured a real channel, not just held a default
	floorStale  bool    // floor carried across Reset and not looked at since; see trackFloor
	frameEndRel int     // end of the last demodulated frame, region-relative; see decodeBurst
	// Streaming-decode scan state. pendingScan marks a decode attempt on a
	// burst that is still arriving, so the demod can tell "the frame has not
	// finished arriving" apart from "the frame is truncated" — the first is
	// not an Undecoded and must not count a header, the second is and must.
	// needRel is the region-relative index the earliest incomplete frame
	// needs before it can possibly decode, read off its own header, needAt
	// the absolute start of that frame, needCFO the carrier offset it was
	// read at and needBody what its header look measured, for listening to
	// its body with (nil when the frame waits only for its last window; see
	// awaitWindow). Process turns the four
	// into an appointment: an absolute sample index (base-anchored, so the
	// buffer trim cannot skew it) at which the one retry is scheduled. This
	// is the 802.11 shape: the header states the duration, so the receiver
	// retries once when the frame is complete instead of rescanning the
	// growing region on every chunk.
	//
	// appts holds every appointment standing, and pendingNeed the earliest
	// of their stated ends, zero when there is none. An appointment holds
	// the scan back only while its frame is heard arriving; see appointment.
	pendingScan bool
	lookTried   []int64 // absolute starts whose header this look has judged; see decodeSpan
	lookKnown   []int64 // and those it has tried where the header was first read; see tryKnown
	lookLost    []int64 // starts this look, a settled one, has counted in hdr,
	lookHdrFail []int64 // and in hdrFail; see takeBack
	read        int     // samples this look has read, its region and the stretches under its level
	readMax     int     // and how many it may; see descentPasses
	readFree    int     // and how many more, when it goes back over audio already read; see goBackFree
	judgedTo    int64   // absolute end of the audio settled looks have read and delivered nothing from,
	judged      int     // samples they have read since the scan stood clear of it,
	judgedMax   int     // and how many they may; see mayGoBack
	aheadTo     int64   // absolute end of the audio of the last look at an arriving burst that took of goBackFree,
	ahead       int     // and what such looks have taken of it since the scan stood clear of that; see allowReading
	readTotal   int     // samples read by all looks so far, for the tests
	needRel     int
	needAt      int64
	needCFO     float64
	needBody    *bodyWatch
	//
	// retried is the appointment the look on offer is the retry of, nil when
	// the look is a scan; nextBurst sets it and Process reads it. reached
	// says that the retry got as far as trying that frame's start.
	appts       []appointment
	retried     *appointment
	reached     bool
	pendingNeed int64
	// pendingFrom is the absolute sample index the next pending scan may
	// start from: everything before it has been scanned and yielded no frame
	// start. Zero means unset. See the comment in nextBurst.
	pendingFrom int64
	// cuts holds the frames a settled look has read the header of and run out
	// of region on, cutsRead whether the look on hand collects them, regionEnd
	// the absolute end of the energy of the region nextBurst has just
	// returned, and spent the starts of the frames whose retry has been
	// offered or refused, until the scan has passed them. See reopen.
	cuts      []appointment
	cutsRead  bool
	regionEnd int64
	spent     []int64
	// heldNext is where energy resumes behind the first quiet in the settled
	// region on offer that only a hold bridged, absolute, or zero when there
	// is none. See consumeRegion.
	heldNext int64
	// failedAt holds the absolute start of each frame a pending scan read the
	// header of, had the whole of, and could not decode, until it is counted
	// in hdr, or forgotten because it decoded or a settled pass counted it.
	// hdrRead and notYet describe the demod attempt just made: whether it
	// reached a verdict on the header that its pass counts, and whether it
	// stopped for audio still to come. See noteAttempt.
	failedAt        []int64
	hdrRead, notYet bool
	// attemptAt is the absolute start of the frame demod is trying, and
	// soundedAt the absolute start of each frame whose header-stage sounding
	// has been published, until the scan has passed it. refBuried says the
	// attempt's reference symbols read at or below their own noise: a
	// spurious sync candidate rather than a frame. See emitSounding.
	attemptAt int64
	soundedAt []int64
	refBuried bool
	// lastBurstAt is the absolute start of the region most recently offered
	// for decoding, so re-offers of a growing pending region are not counted
	// as new bursts.
	lastBurstAt int64
	// settledNext is where energy resumes after the settled region nextBurst
	// has just returned, buffer-relative: the first loud block past the quiet
	// that closed it, or the end of the buffer. See Process.
	settledNext int
	// regionAt is the absolute energy start of the region nextBurst has just
	// returned — the burst counter's identity, unaffected by scan-window
	// clamping. See nextBurst.
	regionAt   int64
	ppm        float64
	ppmCoarse  float64
	timingStep float64 // see phy.Sounding.TimingStepMax
	hdrFail    int     // see HeaderFails
	cfoHz      float64
	blocks     BlockStatus
	level      float64
	frames     int
	hdr        int // frames whose header decoded, whether or not the payload followed
	bursts     int // energetic regions the gate handed to the demodulator

	// regionQuieted says the departure gate alone admitted the region
	// nextBurst has just returned: no block of it reached the threshold the
	// idle channel set. quieted counts the bursts admitted that way, and
	// countedQuieted says the burst counted last was one of them; see
	// quietedBursts.
	regionQuieted  bool
	countedQuieted bool
	quieted        int

	// sounding is the whole-frame snapshot of the accessors above, emitted by
	// value inside demod so that no caller can compose a report from fields of
	// different frames. serial survives Reset — it is what tells a consumer
	// "new measurement" — while haveSounding does not: a reset receiver holds
	// no measurement, which is precisely the guarantee r.snrDB never gave.
	sounding     phy.Sounding
	haveSounding bool
	serial       uint64
	pass         uint64 // Process call counter; see emitSounding
	soundingPass uint64 // pass the published sounding was emitted in
	soundingAt   int64  // absolute start of the frame it measured; see emitSounding

	// hum is the hum retry's state; see humretry.go.
	hum humState
}

func newReceiver(p *Profile) *Rx {
	if p == nil {
		p = DataPort
	}
	return &Rx{prof: p, hp: newHighpass(HighpassCornerFor(p)), plan: newFFT(fftN),
		win: make([]complex128, fftN)}
}

// Level satisfies the phy.Receiver interface.
func (r *Rx) Level() float64 { return r.level }

// Profile reports the carrier layout this receiver demodulates.
func (r *Rx) Profile() *Profile { return r.prof }

// Reset discards partial state — including the last sounding. The scalar
// accessors below survive a reset (r.snrDB always has), which is exactly why a
// consumer that needs "current" rather than "last ever" must read Sounding()
// and honour the bool: after our own transmission there is no current
// measurement, and a five-minute-old SNR reported as current is worse than
// none.
//
// The streaming scan's markers describe the buffer being discarded, so they
// go with it, the appointments (appts) among them: a frame whose header was
// read before the station keyed is not arriving any more, and one left
// standing would have the next look listen for its body in audio that never
// held it. pendingTried is buffer-relative and pendingFrom and pendingNeed
// are absolute; left behind, they aimed the scans of the NEW audio at offsets
// inside the old buffer. A burst that never settles — open-squelch hiss —
// grows the buffer through the whole wait for an acknowledgement, so after a
// four-frame group pendingTried held some sixteen seconds of samples: a new
// pending region was not "ready" until that much audio arrived again, and
// pendingFrom then started the scan that far into it. A reply a second after
// unkey was never scanned. On the air it was an acknowledgement sitting clean
// at 25 dB in the sender's own recording, decoding offline, while the live
// receiver logged "gating energy and decoding none" and the transfer stalled
// with every frame delivered. With the squelch closed the reply arrives in
// silence, its region settles, and the settled path never reads these
// markers — which is why it bit only with the squelch open.
//
// base is advanced past the discarded audio rather than rewound, so every
// absolute marker from before — the burst counter's region anchors included —
// lies behind the new buffer and cannot reach into it. The noise floor is
// deliberately kept, as are the scalar accessors above — but marked stale:
// it has not heard what our own transmission left on the channel, so the
// first look trackFloor takes after this is believed outright.
func (r *Rx) Reset() {
	r.rememberHeld()
	r.countPassed(math.MaxInt64) // the audio dropped here is never scanned again
	r.soundedAt = r.soundedAt[:0]
	r.hum.tried = r.hum.tried[:0]
	r.judgedTo, r.aheadTo = 0, 0
	r.base += int64(len(r.buf))
	r.buf = nil
	r.done = 0
	r.pendingTried = 0
	r.pendingFrom = 0
	r.appts = r.appts[:0]
	r.retried = nil
	r.cuts = r.cuts[:0]
	r.spent = r.spent[:0]
	r.pendingNeed = 0
	r.needRel = 0
	r.needAt = 0
	r.needBody = nil
	r.settledNext = 0
	r.heardAt = 0
	r.floorStale = true
	r.hp = newHighpass(HighpassCornerFor(r.prof))
	r.haveSounding = false
}

// MER returns per-carrier modulation error ratio in dB for the last frame.
// This is what actually landed on the cells — channel noise plus the
// transmitter's own clip distortion plus any residual timing or phase error —
// so it is the number to read when asking whether *this* mode is working.
// It is not a property of the path: a mode with a tighter clip threshold
// measures worse on an identical channel. For that, read SNR.
func (r *Rx) MER() []float64 { return r.mer }

// SNR returns the signal-to-noise ratio of the path in dB for the last frame,
// measured in the occupied bandwidth — equivalently, per-subcarrier Es/N0,
// which is the same quantity because the subcarriers tile the occupied band.
//
// A simulator that spreads its noise over the whole 24 kHz sample band is
// stating a different quantity, lower by 10*log10(fftN/(2*nCar)) — which is a
// property of the profile, not a constant: 10.10 dB narrow, 7.14 dB wide.
// Anything that converts must read nCar from the profile in use — nCar counts
// carriers (99 at wide), not the top bin index (106), which gives 6.84 dB and
// is wrong by the 0.30 dB between them. estimator_test.go's inBandGap pins
// these figures.
// On a real FM audio path the noise arrives already band-limited to roughly
// 300-3000 Hz and the two conventions differ by well under a decibel, so this
// is the definition worth reporting to the far end. Anything that compares
// against a wideband figure has to convert.
//
// Two limits, both measured, neither of them fatal for what this is used
// for. It saturates near 60 dB, where the noise variance hits nvFloor — far
// above anything an audio path delivers, but it means a reading of 60 is
// "cleaner than this can tell you" rather than a number. And it loses its
// mode-independence under an uncorrected carrier offset: at 8 Hz the spread
// across constellations reaches ~2 dB. The CFO loop normally leaves far less
// than that, and a station carrying 8 Hz of residual offset has a problem
// this reading is not the way to find.
func (r *Rx) SNR() float64 { return r.snrDB }

// ClockPPM returns the tracked sample-clock offset of the last frame, in
// parts per million: positive when the frame took fewer of this receiver's
// samples than the transmitter made for it, as phy.Sounding.ClockPPM
// states it.
func (r *Rx) ClockPPM() float64 { return r.ppm }

// CFOHz returns the carrier frequency offset measured on the last frame, in
// Hz, the coarse and the fine stage together: positive when the spectrum
// arrived higher than it was sent, as phy.Sounding.CFOHz states it.
func (r *Rx) CFOHz() float64 { return r.cfoHz }

// Blocks returns per-block CRC status of the last frame attempt.
func (r *Rx) Blocks() BlockStatus { return r.blocks }

// Sounding returns the last frame attempt's measurements as one atomic value,
// satisfying phy.Sounder. The individual accessors above stay for the tests
// that use them; nothing new should read them, because sampled one at a time
// they can compose a report drawn from different frames.
//
// Owned by the same goroutine that calls Process — the radio's capture loop —
// like every other piece of demodulator state; it is not safe to call from
// elsewhere.
func (r *Rx) Sounding() (phy.Sounding, bool) { return r.sounding, r.haveSounding }

// emitSounding stamps and publishes one snapshot. Serial is monotone per
// receiver and deliberately survives Reset: it answers "is this a measurement
// I have not seen", and reusing serials after a reset would make an old
// measurement look new.
//
// A StageAcquired snapshot never displaces a validated one from the same
// Process call. Acquisition tries several sync candidates per burst, earliest
// first, so a real frame whose payload died — a StageHeader sounding, the
// measurement that matters most — is followed by attempts on the spurious
// candidates, each of which dies at the header CRC and would otherwise
// publish last and win. Validated stages publish: two real frames in one call
// resolve to the newer, which is the latest-not-each contract.
//
// A frame whose payload died is sounded once. The scan tries such a frame
// again — a streaming scan goes back eight symbols for a preamble that
// straddles where it last stopped, so once streamRetryGrowth more audio has
// arrived it reaches again a frame short enough to lie in that overlap, and a
// settled pass often follows when the region ends — and each try published a
// new serial, which the radio folds into the path report as a new frame. On
// birch's recording of a 2026-10-06 sweep, ten frames that died published
// seventeen header-stage soundings: the report counted 47 frames for 40 sent,
// and its window leaned toward the failures by however many tries each had.
// So a header-stage sounding is published once per frame start, within a
// symbol, as noteAttempt keys a failure. A later try that decodes still
// publishes: it is a new verdict on the frame, not the same one again.
//
// And while such a frame is still ahead of the scan, the spurious candidates
// tried around it — those whose reference symbols read at or below their own
// noise, the same test the header-failure count applies — do not displace its
// measurement in any call. Its retries used to win the newest place back for
// it by publishing again; without them a spurious candidate's level-only
// snapshot stayed newest, and on the same recording five of the dead frames
// read as unmeasured for 47 calls between them, which is what a probe answer
// or a timing-step reading takes. A candidate with a plausible reference still
// publishes: it may be the next transmission, and with an open squelch the
// region never settles, so the dead frame can stay ahead of the scan until
// pendingBurstMax releases it.
//
// A hum retry's look at a frame publishes only a frame it decodes, and then
// with the first look's measurements under its verdict: see humRetry.
func (r *Rx) emitSounding(s *phy.Sounding) {
	if first := r.hum.again; first != nil {
		if s.Stage != phy.StagePayload {
			return
		}
		m := first.snd
		m.Stage, m.Blocks = s.Stage, s.Blocks
		*s = m
	}
	if s.Stage == phy.StageAcquired && r.haveSounding && r.sounding.Stage != phy.StageAcquired &&
		(r.soundingPass == r.pass || r.refBuried && r.retrying(r.soundingAt)) {
		return
	}
	if s.Stage == phy.StageHeader {
		if r.retrying(r.attemptAt) {
			return
		}
		r.soundedAt = append(r.soundedAt, r.attemptAt)
	}
	r.serial++
	s.Serial = r.serial
	s.At = time.Now()
	r.sounding = *s
	r.soundingAt = r.attemptAt
	r.haveSounding = true
	r.soundingPass = r.pass
}

// retrying reports whether the frame starting at at, within a symbol, has had
// its header-stage sounding published and is still ahead of the scan, so that
// a pass may try it again. See emitSounding.
func (r *Rx) retrying(at int64) bool {
	return slices.ContainsFunc(r.soundedAt, func(f int64) bool { return f > at-symLen && f < at+symLen })
}

// Undecoded counts frames whose header decoded and whose payload did not.
// These deaths are otherwise pure silence: Process returns nothing and no
// counter moves — and on the bench that silence read as "no frame was ever
// sent" while three acknowledgements were dying at block CRC.
func (r *Rx) Undecoded() int { return r.hdr - r.frames }

// Bursts counts energetic regions the gate has handed to the demodulator, and
// Floor reports the noise floor it is gating against.
//
// Together with Undecoded these separate the three ways a receiver can hear
// audio and produce nothing, which are otherwise identical from outside:
//
//   - bursts not moving — the gate is not firing. Either nothing is arriving,
//     or the floor is wrong and the signal does not clear it.
//   - bursts moving, Undecoded not — regions are gated and acquisition finds
//     no header in them. Timing or frequency, not level.
//   - Undecoded moving — headers decode and payloads do not, which is the
//     mode being wrong for the path rather than the path being bad.
//
// Written for a station on the bench that went deaf for thirty to fifty
// seconds at a time with a signal arriving at -16 dBFS, where the log could
// say only that the frame counter had stopped.
func (r *Rx) Bursts() int { return r.bursts }

// HeaderFails counts frames whose header was read and failed its CRC.
//
// It completes the set beside Bursts and Undecoded, and it is the one that was
// missing when it was most needed. The three-way split those two document —
// nothing gated, gated but not acquired, acquired but the payload died — has a
// fourth case hidden inside "gated but not acquired": the burst was found, the
// preamble was read, and the header itself failed. From outside, that was
// indistinguishable from never having found a frame at all, because Undecoded
// is hdr-frames and hdr only rises after a header has already decoded.
//
// That gap produced a wrong conclusion on 2026-09-05: a link delivering half
// its frames showed gated bursts, zero undecodable frames and no failed
// blocks, and the header was reasoned to be excluded. It was not excluded; it
// was invisible.
//
// Settled regions whose reference symbols were strong enough to decode from —
// not a raw attempt count. Two things inflate a naive counter and both did:
// a region still arriving is re-offered on every chunk, and decodeBurst
// attempts every candidate the matched filter offers, most of which are noise
// that was never going to decode. A counter that ticks when nothing is wrong
// is worse than none, because it sends the next investigation down a path the
// evidence does not support — which is exactly what the first version of this
// counter did.
//
// It deserves watching most on a narrow profile. The header is QPSK on every
// carrier wrapped over 2*nCar cells, so its redundancy is a property of width:
// 2.61x at dataport-wide, 1.32x at dataport, and 0.947x at anyradio — the
// default for a handheld's microphone path, where every coded bit is carried
// exactly once and four are never sent at all.
func (r *Rx) HeaderFails() int { return r.hdrFail }

// Floor is the tracked noise floor and whether it has measured a real channel
// rather than holding its default.
//
// Returned on the same scale as Level — a normalised amplitude between 0 and
// 1 — rather than in the units the gate keeps it in, which are the mean
// square of raw sample values. The conversion belongs here, where the sample
// scale and the block length are known, and the first version of this
// accessor is why it is worth saying: it handed the raw figure to a caller
// that formatted it as dBFS, and the station logged a noise floor of
// "+19.2 dBFS" — nine times full scale, on a receiver whose idle peak was
// -59. A number that cannot happen is worse than no number, because the next
// reader has to work out that it is wrong before they can ignore it.
func (r *Rx) Floor() (float64, bool) {
	return math.Sqrt(r.floor) / 32768, r.learned
}

// Process consumes samples and returns any frames that completed.
func (r *Rx) Process(samples []int16) [][]byte {
	r.pass++
	var pk float64
	for _, s := range samples {
		v := r.hp.step(float64(s))
		r.buf = append(r.buf, v)
		if a := math.Abs(v); a > pk {
			pk = a
		}
	}
	// The peak is taken behind the highpass, which overshoots a hard edge:
	// a full-scale square wave reads 2.1 on anyradio and a frame clipped at
	// the converter 1.6 to 1.75 (FuzzProcess). phy.Receiver promises 0..1,
	// and full scale is all a reading past it can mean to carrier sense or
	// to a level line.
	r.level = min(pk/32768, 1)

	var out [][]byte
	reopened := int64(-1) // where the energy of the region just reopened ended; see reopen
	headerFails := 0      // and what the look before had counted in hdrFail
	for {
		lo, hi, settled, ok := r.nextBurst()
		if !ok {
			break
		}
		if settled && r.regionEnd == reopened {
			// The gate did not hold for the frames the look before this one
			// ran out of region on: the region is the same, and so is what a
			// look at it would find. The frames are cut, and are counted.
			for _, a := range r.cuts {
				r.rememberFailed(a.at)
			}
			r.hdrFail += headerFails
			r.consumeRegion(hi)
			continue
		}
		reopened = -1
		if at := r.regionAt; at != r.lastBurstAt {
			// A pending region re-offered as it grows is the same burst.
			// Counting each retry turned the gate's deafness diagnostic into
			// a decode-attempt counter — thirty seconds of hiss read as 150
			// bursts where the old gate, which never decoded pending
			// regions, correctly reported none.
			//
			// This is NOT "one region, one burst", and it never was, on
			// either decoder: the anchor is the region's energy start as
			// seen from r.done, and consuming a decoded frame moves r.done,
			// so a fused batch counts once per frame. Measured on a
			// synthetic four-frame QAM16-3/4 group: 5ecb747 counts 4,
			// streaming counts 5. What the anchor fixes is the RETRY
			// inflation, which was unbounded; the per-frame count is
			// pre-existing and bounded by the batch. Anchoring instead to
			// the previous offer's absolute end would make this read one per
			// transmission, but that redefines a diagnostic built after a
			// real deafness incident and is deliberately left to the
			// maintainer.
			r.bursts++
			if r.regionQuieted {
				r.quieted++
			}
			r.lastBurstAt = at
			r.countedQuieted = r.regionQuieted
		} else if r.countedQuieted && !r.regionQuieted {
			// A pending region is first offered as soon as a shortest
			// frame's worth has arrived, which on a station idling in hiss
			// is the carrier's quieting before any modulation. If what came
			// after it stands over the idle channel's threshold, the
			// departure gate is no longer all that admitted it.
			r.quieted--
			r.countedQuieted = false
		}
		r.pendingScan = !settled
		p, end := r.decodeBurst(lo, hi)
		r.pendingScan = false
		if p != nil {
			end = r.heardTo(end)
		}
		if p != nil && r.heardAt == 0 {
			r.heardAt = r.base + int64(end) // a transmission, not a louder channel; see floorDeafAfter
		}
		if !settled {
			// A burst still arriving: frames that decoded are consumed one
			// by one, exactly as in the settled fused-batch path below, but
			// the region itself is never consumed — its tail may be a frame
			// that has not finished arriving, and advancing past it is how
			// frames get lost. No progress means wait for more audio.
			if p != nil && end > r.done && end <= hi {
				out = append(out, p)
				r.done = end
				r.scanAfresh()
				r.passAppointments(r.attemptAt, r.base+int64(end))
				continue
			}
			if a := r.retried; a != nil {
				// A retry that failed searched nothing on behalf of the scan.
				// It read from where an old look began, 52 s of audio for the
				// longest frame there is, and tried the few starts that stand
				// out over the whole of it (syncCandidateCount). The newest
				// audio in it has been offered to nobody else, and a frame
				// that begins there may not be among the few. So the marker
				// stays, and a scan from it comes next, without waiting for
				// more audio. Until 2026-12-28 the retry moved the marker, and
				// a frame that began about where the stated end fell could be
				// lost (TestAFrameThatBeginsAtADeadHeadersStatedEndIsHeard).
				//
				// Its own frame may still want its last window (awaitWindow),
				// and it may have read a header the scan passed without
				// making an appointment, because another frame's end came
				// first (decodeSpan). A frame ahead of the marker is left to
				// that scan, whose look starts close to it.
				own := r.needAt > a.at-symLen && r.needAt < a.at+symLen
				if r.needRel > 0 && (own || r.needAt < r.pendingFrom) {
					r.appoint(lo)
				}
				if !r.reached {
					// Other starts stood out more and the frame itself was
					// never tried again. Its header was read and its payload
					// has not come, so it is counted. One that was tried has
					// been counted by that try, or read no header the second
					// time and was no frame. Four frames of a session under
					// hum are counted by this that were lost unseen before
					// (levels-frames-under-hum-20261102.wav on anyradio,
					// Undecoded 1, now 5; the frames delivered are the same).
					r.rememberFailed(a.at)
				}
				r.pendingTried = 0
				break
			}
			// Nothing decoded in this look: the audio scanned here is spent,
			// so the next scan starts at its end, less an overlap for a
			// preamble that straddles the boundary. That holds when a header
			// was read too. The frame it is for is not lost by it, because
			// its appointment remembers where this look began and the retry
			// is offered from there (nextBurst). Until 2026-12-28 the marker
			// stood still while an appointment stood, and with it the scan:
			// see appointment.
			if from := r.base + int64(hi) - int64(8*symLen); from > r.pendingFrom {
				r.pendingFrom = from
			}
			if r.needRel > 0 {
				// A header inside the prefix stated the frame's extent; retry
				// when exactly that much has arrived. No slack is added past
				// the stated end, deliberately: a burst can END with this
				// frame, and slack the transmitter never sends is an
				// appointment that never comes — the last frame of every
				// group then waits for the silence gate, which is the exact
				// latency this path exists to remove. The demod's trailing
				// windows are fed by the modulator's own ramp-down tail, and
				// chunked capture supplies up to a chunk of extra audio by
				// the time the appointment is checked. Base-anchored so the
				// buffer trim cannot move it.
				r.appoint(lo)
			}
			r.pendingTried = len(r.buf)
			break
		}
		if p != nil {
			out = append(out, p)
			// A frame in front of this one that ran past the region's end is
			// under what has just decoded, and will not be looked at again.
			for _, a := range r.cuts {
				if a.at <= r.attemptAt-symLen {
					r.rememberFailed(a.at)
				}
			}
			// A key-up may carry a whole window of frames, and on a receiver
			// whose floor is silence the batch arrives as ONE region: the
			// radio's quieted-carrier residual in the 250 ms inter-frame gaps
			// sits above a threshold anchored 13 dB over silence, so the gaps
			// never split the mask. Consuming the region after one decode
			// threw away three of every four batched frames — measured live
			// both directions the day the radios' squelches were first
			// closed, and never before, because open-squelch hiss had been
			// raising the floor and splitting the batch by accident. Advance
			// past the decoded frame instead, and take another pass at the
			// remainder.
			if end > r.done && end < hi {
				r.done = end
			} else {
				r.done = hi
			}
			r.takeBack(r.base + int64(r.done))
			r.passAppointments(r.attemptAt, r.base+int64(end))
			r.dropPassed()
			continue
		}
		if len(r.cuts) > 0 && !r.mayGoBack(hi-lo) {
			// The region would have to be read once more, and has been read
			// as often as it may be. The frames are cut, and are counted.
			for _, a := range r.cuts {
				r.rememberFailed(a.at)
			}
		} else if len(r.cuts) > 0 {
			// Nothing decoded, but a header in the region says its frame runs
			// past the quiet that closed it, and the gate had not been told.
			// Now it is, and the region is asked for again: a frame in a fade
			// comes back whole, one that stopped comes back as it was.
			for _, a := range r.cuts {
				a.from = r.base + int64(lo)
				r.addAppointment(a)
			}
			headerFails = r.takeBack(math.MinInt64) // all of it is judged again
			reopened = r.regionEnd
			continue
		}
		r.consumeRegion(hi)
	}
	r.countPassed(r.base + int64(r.done))
	r.dropPassed()
	r.soundedAt = slices.DeleteFunc(r.soundedAt, func(at int64) bool { return at < r.base+int64(r.done) })
	// Kept well behind the scan, which re-reads a few symbols back.
	r.hum.tried = slices.DeleteFunc(r.hum.tried, func(at int64) bool { return at < r.base+int64(r.done)-64*symLen })
	// keep the tail: a burst may still be arriving
	if r.done > 4*symLen {
		keep := r.done - 2*symLen
		r.buf = append([]float64(nil), r.buf[keep:]...)
		r.base += int64(keep)
		r.done -= keep
		if r.pendingTried -= keep; r.pendingTried < 0 {
			r.pendingTried = 0
		}
	}
	return out
}

// dropPassed forgets the appointments of frames the scan has passed.
//
// An appointment for a frame the scan has passed cannot be kept: the
// retry would be offered audio that starts behind the frame. Those a settled
// look has left behind without a verdict have been counted already
// (passAppointments), so these go without a count. Left standing, one
// made in a keyup that ended in a mute switched the streaming decode off
// for the start of the next keyup; see appointment.
//
// Passed means by a symbol or more. A frame is taken to end where its
// header says, counted in the receiver's samples, and a sender whose
// clock runs fast ends it sooner: 1800 ppm over a 5.75 s frame is some
// 500 samples, and a frame that follows a few milliseconds behind then
// starts a little before the scan. It decodes all the same, because a
// region is offered from two blocks before the scan, and it needs its
// appointment to. Measured 2026-12-28 with no such allowance: 3 of 45
// frames lost, 440 octets of BPSK-1/2 on anyradio at 1800 ppm with gaps
// of 0 to 12 ms, and none with it.
func (r *Rx) dropPassed() {
	passed := r.base + int64(r.done) - symLen
	r.appts = slices.DeleteFunc(r.appts, func(a appointment) bool { return a.at < passed })
	r.syncNeed()
	r.spent = slices.DeleteFunc(r.spent, func(at int64) bool { return at < passed })
}

// consumeRegion moves the scan past a settled region that ended at hi and
// decoded nothing, but never into the energy that follows it. hi carries a
// four-symbol margin past the quiet that closed the region, there so the last frame's final
// windows have audio, and frames of one key-up are only 50 ms apart
// (InterFrameGap), so when the gap between two frames is quiet enough
// to split the burst the margin reaches 37 ms into the next frame.
// After a frame that decoded that never mattered — the scan
// advances to the frame's own end — but after one that FAILED,
// consuming the margin took the next frame's sync symbol with it:
// one bad frame cost two. Seen on the air as a 13/14 frame followed
// by a clean poll frame whose header had already been read and which
// was never delivered, once a floor raised mid-transmission let the
// 50 ms gap split the key-up. The margin itself can hold no frame
// this region would decode (the shortest frame is five symbols), so
// stopping where the next energy starts loses nothing, and it still
// advances: that energy lies past the region, which lies past done.
// Should that ever not hold, consume the region as before rather than
// stand still: a scan that does not advance never returns.
//
// Nor past a quiet that was only bridged for a frame the region then failed
// to deliver. The hold was for that frame and has served its turn, so the
// gate closes there after all, and what is behind it is looked at by itself:
// it can be another station's frame, on another carrier offset, and a look
// takes one offset for all it holds (precorrectCFO). Scene 229 of the
// 2026-12-29 review: a frame that stopped 7 symbols short, and 50 ms behind it
// one 35 Hz away that was lost with it in calls of 200 ms or more. How much
// may be looked at again that way is bounded (mayGoBack), and past the bound
// the region is consumed whole.
func (r *Rx) consumeRegion(hi int) {
	if held := int(r.heldNext - r.base); r.heldNext > 0 && held > r.done && held < hi && r.mayGoBack(hi-held) {
		r.done = held
	} else if next := min(hi, r.settledNext); next > r.done {
		r.done = next
	} else {
		r.done = hi
	}
	r.scanAfresh()
	r.takeBack(r.base + int64(r.done))
	r.passAppointments(r.base+int64(r.done), r.base+int64(r.done)-symLen)
	r.dropPassed()
}

// takeBack makes what the look on hand has counted of frames that start at
// from or later provisional again, because the scan goes on from there and
// they are judged once more: they are remembered as a pending scan's failures
// are (noteAttempt) and counted when the scan has passed them, or by the
// settled look that passes them. It reports how many failed headers it took
// out of hdrFail.
//
// Counted by each look that came to it, a frame that failed read as two
// undecodable ones when a cut frame behind it had the region reopened, and when
// a quieter frame ahead of it decoded (2026-12-29: in 5400 runs over random
// mixes Undecoded read more than the frames that were lost in 126 on
// de8c7c5). It is all inside one call, so nobody reads the counters between.
func (r *Rx) takeBack(from int64) (headerFails int) {
	r.lookLost = slices.DeleteFunc(r.lookLost, func(at int64) bool {
		if at < from {
			return false
		}
		r.hdr--
		r.rememberFailed(at)
		return true
	})
	n := len(r.lookHdrFail)
	r.lookHdrFail = slices.DeleteFunc(r.lookHdrFail, func(at int64) bool { return at >= from })
	n -= len(r.lookHdrFail)
	r.hdrFail -= n
	return n
}

// scanAfresh puts the pending scan's marker back to the start of what is
// left, when the scan has stepped out of the region it was in.
//
// The marker says what has been looked at and found empty, and that was in
// looks which held what has just been left behind. While a hold bridged the
// quiet behind a frame that had stopped, those looks took their carrier offset
// from that frame, and the next station's, 50 ms behind it and 20 Hz away, was
// not found and was under the marker by the time the hold ran out: lost, where
// a gate that closed at once had offered it by itself (scene 779 of the mixes
// of 2026-12-29).
func (r *Rx) scanAfresh() {
	r.pendingFrom, r.pendingTried = 0, 0
}

// trackFloor maintains the noise floor across calls instead of re-deriving it
// from whatever happens to be in the buffer.
//
// This was a percentile of the current buffer — the 20th — and that assumes the
// buffer is mostly quiet. It stops being true exactly when it matters. A long
// transmission arriving on a channel that has only been quiet briefly fills the
// buffer with signal, the percentile lands *inside* the burst, the threshold
// goes 13 dB above the signal itself and nothing is ever gated. Measured: a
// burst occupying more than about 80% of the buffer was never decoded at any
// length or signal-to-noise ratio, which put a false ceiling on frame size and
// cost about 37% of the achievable goodput.
//
// It is the second on-air fault from the same root cause. Acquisition had a
// statistic — a normalised correlation — that quietly stopped meaning what it
// should when its window held noise instead of signal. This is the same shape:
// a statistic over the receiver's own buffer that assumes something about the
// buffer's contents.
//
// So the floor is now a property of the channel rather than of one buffer. It
// falls immediately to any quieter measurement, because a channel that has
// genuinely gone quiet should be believed at once, and rises only slowly,
// because the only thing that raises the observed minimum over a whole buffer
// is a transmission filling it — and a transmission must never be mistaken for
// the noise floor. Deliberately not reset by Reset(): the floor survives our
// own transmissions, which is the case that broke.
//
// step is how much of one look's movement this look may make, from
// floorStep: 1 for a look with 100 ms or more of new audio behind it, the
// fraction for less — at chunks under 100 ms, every look while a burst is
// pending — and 0 for a second look at the same buffer.
func (r *Rx) trackFloor(sorted []float64, step float64) float64 {
	// Blocks quieter than floorObsMin are dropouts, mutes, or the highpass
	// ringing down after one — measurements of a glitch in the capture
	// chain, never of the channel — and the floor must not learn from them.
	// They still count as below-threshold for everything else: they are
	// certainly not bursts, and on a path with genuine digital silence
	// (an offline WAV, a perfect simulated cable) they are the quiet that
	// proves the channel is not uniformly loud.
	//
	// This distinction became load-bearing when the buffer became bounded.
	// The old unbounded buffer made the 5th percentile robust by sheer
	// population; over a window of ~46 blocks, one 100 ms USB dropout put
	// eighteen ringing blocks below the percentile index, the fall branch
	// believed the quietest of them, and the floor collapsed by 180 orders
	// of magnitude in one call — turning the channel's own noise into an
	// eternal pending burst and the receiver deaf for the ~97 s the cap
	// and the deaf-recovery path needed to dig it out.
	plausible := sorted[sort.SearchFloat64s(sorted, floorObsMin):]
	// The first look after a Reset, whatever it finds; see the fall below.
	stale := r.floorStale
	r.floorStale = false

	if !r.learned {
		switch {
		case len(plausible) == 0:
			// Nothing observable yet — a capture still delivering interface
			// silence. Hold at the plausibility limit, and keep waiting for
			// the channel: zeros read as quiet against it, anything real
			// reads as a burst, and nothing has been learned that a first
			// real measurement should have to fight.
			r.floor = floorObsMin
		case sorted[0] < floorObsMin:
			// The window holds genuine digital silence alongside energy: a
			// silence-gapped path. The silence is the channel's floor for
			// gating purposes, and its true value is below what can be
			// measured, so the plausibility limit stands in for it.
			r.floor = floorObsMin
			r.learned = true
		default:
			// The 5th percentile rather than the true minimum: one dead
			// block from a sample glitch should not redefine the channel.
			r.floor = plausible[len(plausible)/20]
			r.learned = true
		}
		return r.floor
	}

	// The floor may only learn from blocks the gate itself considers quiet.
	//
	// The first version took its percentile over the whole buffer, and that
	// reintroduced the fault it was built to fix, one step removed: once a
	// burst exceeds about nineteen times the leading quiet, the fifth
	// percentile of the buffer sits inside the burst, the floor climbs toward
	// the burst's envelope at 2% per call, and the threshold ends up inside
	// the signal's own envelope dips. The mask then fragments, the fragment is
	// consumed — sync symbol included — and the frame is unrecoverable.
	// Measured: with half a second of leading quiet the cliff sat between
	// 475404 and 481668 burst samples in *both* BPSK-1/2 and QPSK-1/2, which
	// is the 1-in-20 signature of the percentile itself.
	//
	// Taking the observation only from sub-threshold blocks removes the cliff:
	// however long the burst grows, the quiet that preceded it is still in the
	// buffer, still below threshold, and still what the floor learns from.
	thr := r.floor * burstThreshold
	quiet := sort.SearchFloat64s(sorted, thr)
	if quiet == 0 {
		// Nothing in the whole buffer is below threshold. Either a burst
		// filled it with no quiet at all before it, or the channel's floor
		// genuinely stepped up more than the threshold ratio — a squelch
		// opening onto raw hiss, a gain change. The first fixes itself when
		// quiet returns; the second never would, because everything above
		// threshold is excluded from learning. So after enough consecutive
		// all-loud audio to rule out any legitimate transmission's leading
		// edge, believe the buffer again.
		//
		// Unless the receiver already knows what the loudness is: the rest
		// of a transmission it has decoded a frame of, with no quiet since,
		// or a frame whose header has passed its CRC and which is still
		// arriving. Neither is a channel that changed; see floorDeafAfter.
		// The first holds for pendingBurstMax, longer than any transmission
		// lasts, and the second only while the frame's body is heard, or was
		// so lately that the frame can be in a fade it survives (holdEnd),
		// because a floor raised into a faded frame loses it. A header whose
		// frame never comes holds the count for half a second. It held it to
		// the stated end until 2026-12-29, up to 52 s.
		arrived := r.base + int64(len(r.buf))
		if r.heardAt > 0 && arrived-r.heardAt < pendingBurstMax ||
			r.awaiting(len(r.buf)) {
			r.allLoud = 0
			return r.floor
		}
		r.allLoud += step
		if r.allLoud >= floorDeafAfter && len(plausible) > 0 {
			r.floor += floorRise(step) * (plausible[len(plausible)/20] - r.floor)
		}
		return r.floor
	}
	r.allLoud = 0

	pq := sort.SearchFloat64s(plausible, thr)
	if pq == 0 {
		// Quiet exists but none of it is channel — a dropout or mute window.
		// Hold: the channel is unobservable right now, which is not the same
		// as quiet.
		return r.floor
	}

	obs := plausible[pq/20] // 5th percentile of the plausible quiet blocks
	if obs < r.floor {
		// Quieter than we thought: believe it quickly, but not in one step.
		// Falling is capped at a factor of floorFallMax per look because the
		// one-look fall is how a couple of glitch blocks that survive the
		// plausibility screen used to collapse the floor, and a wrong 6 dB
		// dent heals in seconds where a wrong 180 dB collapse took the
		// deaf-recovery path a minute and a half. It is slower than it looks:
		// in quiet, nextBurst reaches here only once 8*symLen of audio is
		// waiting — every second 100 ms chunk — so 6 dB a look is 30 dB/s.
		// While a burst is pending it looks at every chunk — and a fall far
		// enough under the idle floor is a departure, which is one (see
		// departureRatio) — so there it is 60 dB/s, 6 dB per 100 ms of audio
		// however the audio is chunked; see floorStep.
		//
		// Except on the first look after a Reset. The cap protects a continuous
		// record, and Reset is where the record breaks: the capture loop drops
		// what it dequeued while we were keyed, and on a radio that is its
		// receive mute — exactly the audio a continuous recording's floor falls
		// on. A floor learned from open-squelch hiss before our keyup was still
		// walking down from there when the reply came, and a reply does not
		// arrive over the hiss, it arrives quieted: on the air (2026-09-26, the
		// caller's first CONNACK) the floor was still at -50.8 dBFS, its
		// threshold 13 dB above the far station's CONNACK, when that began 0.68 s
		// after the resume. Its blocks read as quiet, the few that later cleared
		// the threshold made a run too short to be a frame, it was released
		// unscanned and the burst counter never moved; the decode of the whole
		// recording had heard the mute and delivered it (see floorfall_test.go).
		// The first look is believed whatever it finds rather than when most of
		// the window agrees, because a prompt reply can put the far carrier over
		// most of that window with only a few blocks of mute under it. Only the
		// fall is freed, and only once: the rise stays slow, so a frame arriving
		// at once still cannot lift the floor into itself, and the plausibility
		// screen above still keeps dropouts out of the observation.
		//
		// A station that has not transmitted since it learned its floor gets
		// no such exception: a called station that booted into hiss missed
		// the caller's opening ID in all five recordings of 2026-09-25/26.
		// Letting the floor fall at once to the median whenever most of the
		// window lay below the cap recovered the ID in four of them and cost
		// a CONNECT the capped floor delivered. It moves the floor onto the
		// quieted carrier sooner, not under it as a mute does, and a frame
		// 6 dB over that carrier then sits 2 dB over the threshold, where a
		// fraction of a decibel of floor decides it. That station is served
		// by the gate instead, which treats the quieting itself as signal;
		// see departureRatio.
		if lim := r.floor / math.Pow(floorFallMax, step); obs < lim && !stale {
			obs = lim
		}
		r.floor = obs
	} else {
		// Rise at 2% per look, and never toward anything above threshold, so
		// a genuinely noisier channel is followed within a few seconds while
		// a transmission cannot drag the floor into itself.
		r.floor += floorRise(step) * (obs - r.floor)
	}
	return r.floor
}

// floorRise is how far toward its observation the floor rises in one look of
// the given step: 2% for a whole look, compounded, so that the looks a
// smaller chunking makes of the same audio rise exactly as far between them.
func floorRise(step float64) float64 {
	return 1 - math.Pow(1-0.02, step)
}

// floorStep reports how much of one look's movement the floor tracker may
// make on the look nextBurst is about to take: the audio that has arrived
// since its last look, as a fraction of a 100 ms chunk, and never more than
// one. It starts the next interval as it reports, so it is called exactly
// once per look.
//
// Every rate in trackFloor was written as so much per call — a fall of
// floorFallMax, a rise of 2%, floorDeafAfter calls before an all-loud
// channel is believed. nextBurst looks whenever it is entered with 8*symLen
// of audio past the scan point, and while a burst is pending the scan point
// stays put between the frames it consumes, so it looks on every Process
// call: once per 100 ms at the chunks the capture backends ask for, once per
// 256 samples at a 256-sample ALSA period, where the same rates ran 18.75
// times as fast in audio time.
// Measured on four full-size anyradio QAM16-3/4 frames back to back at 0 ms,
// 1.05 s each, through the narrow-FM simulator, in four seeds of four: all
// four decoded at 4800 samples a call, the first two at 1024, the first
// alone at 256. Traced at 256: the first look with nothing below threshold
// came 0.18 s after the first frame was delivered, the fifty-call limit
// 0.26 s after that while the second frame was still arriving, and the
// floor rose 19 dB in the next 0.1 s and 28 dB by the batch's end. At 1024
// the limit came 1.19 s after that first look, behind the second frame; at
// 4800 the batch ended first and the floor never rose. SPEC
// §20.9.1 item 5 forbids exactly that: a decode that depends on how the
// audio was sliced. So a look covering less than 100 ms of audio moves the
// floor in proportion, and the looks at 256 samples that cover 100 ms move
// it, between them, as far as one look does at 4800. A second look at the
// same buffer within one Process call — after a region is decoded or
// consumed, or past one too short or too long to be a frame — has no audio
// of its own and moves nothing, where it used to count as a call of its
// own.
//
// Capped at one look, not scaled past it, because a quiet channel is looked
// at only every second 100 ms chunk, and the fall's 30 dB/s above is that
// cadence's arithmetic: scaling its two chunks of audio would double it.
// There the cadence is the gate's own, not the chunking's — it waits
// for 8*symLen of new audio, which came every 8192 to 8448 samples at
// 256-sample chunks, 8192 to 9216 at 1024 and 9600 at 4800 — so a quiet
// channel's floor moves up to 17% more often in small chunks, as it always
// did. Chunks larger than 100 ms still move the floor one step per look, as
// every look did before: the capture backends ask for 100 ms, but the native
// ALSA backend takes a larger period if the card insists on one, and there
// a pending burst's deaf limit is still fifty periods.
func (r *Rx) floorStep() float64 {
	now := r.base + int64(len(r.buf))
	dt := now - r.floorAt
	r.floorAt = now
	return float64(min(dt, floorChunk)) / floorChunk
}

// floorChunk is the chunk the floor tracker's rates were written for: the
// 100 ms every capture backend asks for by default.
const floorChunk = sampleRate / 10

// floorObsMin is the quietest block power that can be a measurement of the
// channel at all, in the mean-square units of pw: (half a least significant
// bit)². No physical capture chain idles below a bit of its own noise — a
// block under this is an all-zero dropout chunk, a muted device, or the
// receive highpass ringing down after one, and what it measures is the
// glitch, not the channel.
const floorObsMin = 0.25

// floorFallMax caps how far the floor may fall in a single trackFloor look
// (a whole step; see floorStep).
const floorFallMax = 4.0

// floorDeafAfter is how many consecutive all-loud looks the floor tracker
// tolerates before it concludes the channel itself got louder and starts
// following again, counted in whole steps (see floorStep): looks at 100 ms
// of audio each. While nothing is below threshold a burst is pending and
// every chunk is looked at, so this is about five seconds of audio — longer
// than any legitimate frame's leading edge, short enough that a receiver on
// a newly noisy channel is not deaf for long. It was fifty calls, which is the
// same at 100 ms chunks and was 1.07 s of audio at 1024-sample chunks and
// 0.27 s at 256.
//
// It counts only loudness the receiver cannot account for: not while a frame
// whose header has been read is still arriving, and not after a decoded frame
// until quiet follows it, for at most pendingBurstMax. The count was written
// on the premise in trackFloor — the quiet before a burst stays in the buffer
// however long the burst grows — and the streaming decode, which came three
// weeks later, broke it without anyone noticing: consuming the first frame of
// a burst still arriving trims the buffer to that frame's end, the quiet goes
// with it, and from then on every look is all-loud. Frames of one key-up
// spaced 10 ms or more leave a quiet block between them, which holds the count
// at zero, and the gap test's frames, under a second each, never ran five
// seconds past the first. Full-size frames stepped down the ladder do, at gaps
// under ten milliseconds: anyradio QPSK-1/2 is 2.9 s a frame, the count
// reached its limit 5.2 s after the first frame was consumed, and the rise
// below — 2% of the distance to the buffer's fifth percentile, which is now
// the signal, 34 dB up — lifted the floor 17 dB in one look and the threshold
// into the signal's own envelope in two. The third frame's region then settled
// where the mask broke, short of its header's stated end, failed as truncated
// and was consumed, and the fourth followed: four of four at 10 ms, two of
// four at 0. In smaller chunks, while the count was of calls, it came sooner —
// at 256 and at 1024 samples a call, one of four. See
// TestFullSizeFramesStepDownBackToBack.
//
// The hold after a decoded frame is what covers a frame whose header is lost.
// Nothing in that frame says how long it lasts, and with no silence before the
// next it is only loudness, so it was counted: with the second header of four
// destroyed, a 5.8 s BPSK-1/2 frame cost both frames after it at 0 and 1 ms
// and some at 3, a 9.0 s dataport frame's at 0 ms, and in 256-sample periods,
// while the count was of calls, even a 1.05 s QAM16-3/4 frame's. Held, every
// one of those costs only its own frame, and two lost in a row cost two. A
// header restarted the count before the hold existed and still holds it, while
// the body behind it is heard (holdEnd), which
// covers a long frame heard before any has decoded with no quiet ahead of it
// in the buffer.
//
// The hold ends pendingBurstMax after the first decoded frame that no quiet
// has followed — longer than any transmission lasts — and frames decoded after
// that one do not extend it. A hold each decoded frame renewed was tried
// first, and a channel that really got louder straight after a frame — a
// receive volume turned up, a squelch opened onto hiss — was never followed at
// all while a frame arrived every forty seconds. Bounded, one that arrives
// straight after the frame is followed about 97 s later, at 100 ms chunks and
// at 1024 samples alike, instead of the 8 s measured at 100 ms before the hold
// existed; frames heard meanwhile still decode, and the wait is spent in the
// long pending burst the cap exists for: 30 to 36 ms of processing per second
// of audio on a loaded M4 Pro at 100 ms chunks and up to 100 in 1024-sample
// periods, against about 1 once the floor has followed. See
// TestAHeldFloorStillFollowsALouderChannel and
// TestALostHeaderCostsOnlyItsOwnFrame.
const floorDeafAfter = 50

// The gate is symmetric: a block far BELOW the floor the channel idled at is
// signal too.
//
// With the radio's squelch open an idle station hears hiss and learns its
// floor from it. An FM carrier arriving does not add to the hiss, it quiets
// it. On the air (2026-09-28, m2g, birch behind a Digirig) the hiss sat at
// -30 dBFS after the receive highpass, the floor learned from it at -32.7,
// and the caller's carrier quieted it to -61 with its ID and CONNECT at -52,
// some twenty dB under the floor — gated as quiet. The floor falls onto the
// carrier at only 6 dB a call, and the keyup had ended by the time it got
// there: the live receiver and the decode of the whole recording both missed
// it, and the call went through on the CONNECT retried five seconds later.
// The same fall had cost the called station the caller's opening ID in all
// seven m2g recordings of 2026-09-25/26, at every alignment of the decode.
//
// So a block departureRatio or more under the idle floor, and above the
// chain's own silence (departureSilence), is on, as a block over the
// threshold is. The hiss does not reach that line: over the 34 recordings of
// 2026-09-25 to 28, not one block of idle hiss did, at either station. The
// shallowest quieting measured is alder's: its carrier at -52 to -58 against a
// floor of -39, 13 dB under the floor and 7 under the line.
//
// A departure that lasts a shortest frame's worth of blocks is a
// transmission, and from then until the window holds no departure at all the
// threshold drops to the chain's silence: everything the radio passes until
// it mutes is signal. The band alone is not enough, because the modulation
// over a quieted carrier can sit anywhere from the carrier up to the hiss —
// on alder it arrives at -36, level with the hiss. With the band alone, a frame
// between the band and the threshold lay outside every region while the
// floor was still falling: on a synthetic keyup with the frames 6 dB under
// the hiss after a 200 ms lead, the ID was lost at eight alignments of ten,
// and at three the CONNECT, which the old gate delivered. The opening is held
// rather than recounted on every window because a decoded frame is trimmed
// away with the carrier in front of it, and what is left of the departure —
// a 50 ms gap between frames — is shorter than the count that opened it: on
// synthetic keyups over -45 dBFS hiss with the frames within 6 dB of it,
// holding the gate open only while that count was met delivered the CONNECT
// in 114 of 200, and holding it delivers 176. The radio's mute after the
// carrier drops is silence, and ends the region as it always did.
//
// The floor itself learns exactly as before, departures included: it still
// falls onto the carrier, and then onto the mute, and from there the station
// is in the regime it always reached after its first transmission. What the
// departure must not do is move the line it is measured from, so idleRef
// holds the idle floor while any departure is in the window and is the floor
// otherwise; see followIdle.
//
// That regime looks like waste and is load-bearing. After our own keyup the
// floor sits on the radio's switchover silence, the hiss becomes one pending
// region, and the scan examines everything: up to a minute of buffered hiss,
// and 2.6 to 2.8 times the CPU of a gate that closes on the hiss, replayed
// over 42 captures of 21 two-station runs on 2026-09-28. It is also the only
// thing that finds a reply whose frames sit at the hiss level and whose
// carrier's lead was hidden behind our own transmission. Keeping the floor on
// the hiss instead, with the departures and the chain's silence kept out of
// it, lost 120 of this regime's deliveries in that replay, nearly all of them
// on alder, where the far station's frames arrive at its hiss level. See
// TestFramesAtTheHissLevelAfterOurOwnKeyupAreDecoded.
//
// A closed squelch is left alone. The band exists only while the floor is
// above the chain's silence, and a floor learned from a closed squelch — the
// radio's own noise, -91 dBFS on birch's closed-squelch recording — never
// is, so there this gate is the old one to the bit. A squelch closed mid-run
// is followed the same way: its silence is not a departure, the floor falls
// onto it as it always did, and the band closes behind it. The one way a
// closed squelch reaches the band is an interface that idles at exact
// digital zero, which the floor cannot learn from, after a transmission long
// enough (floorDeafAfter) to lift the floor onto its carrier. A model of the
// 34 recordings built that way decoded the same at twelve alignments but for
// one recording, where a frame the old gate delivered at only nine alignments
// of twelve was lost at two of those, and six frames it lost were delivered.
const departureRatio = 4.0

// departureSilence is the level under which a block is the capture chain's
// own silence rather than a quieted transmission, in the mean-square units of
// pw: 20 dB over floorObsMin, -76 dBFS. Measured after the receive highpass,
// the radios' receive mutes sit at -84 to -96 dBFS and birch's keyed floor at
// -80 to -86, while the quieted carriers sit at -52 to -70 and the modulation
// over them higher still. A station whose receive volume is so low that even
// the carrier falls under this line is left where it was before.
const departureSilence = 100 * floorObsMin

// followIdle moves idleRef once trackFloor has moved the floor: it holds while
// hold is set, and is the floor otherwise — or when the floor rises past it.
//
// nextBurst holds it while a departure is in the window, and also while any
// block of the window is the chain's own silence (under departureSilence):
// neither says anything about the channel the station idled on, and a floor
// on its way down to either is not an idle floor. Three ways it bit while the
// line followed the floor, each measured on synthetic keyups over -30 dBFS
// hiss (see departure_test.go):
//
//   - A squelch closed onto the radio's own noise at -92: the floor walks
//     down to it at 6 dB a call, and a keyup a second after the close found
//     the line walked down with it, its carrier no departure and its frames
//     under a threshold still above them — as the old gate lost them.
//   - A squelch closed onto exact digital zeros, which are no measurement at
//     all: the floor holds at the hiss, falls onto the first keyup's carrier,
//     and a line that followed it there once the keyup had gone put the next
//     carrier level with it, its frames 7 dB under the threshold.
//   - A receive mute under floorObsMin (-100 dBFS) as each carrier drops:
//     nothing takes the floor off the carrier, and 29 of the 40 frames that
//     followed the first keyup were lost the same way, frames the old gate
//     had delivered among them.
func (r *Rx) followIdle(hold bool) {
	if !hold || r.floor > r.idleRef {
		r.idleRef = r.floor
	}
}

// departureBand is the band of block powers that departs from the idle floor,
// and whether it exists: only while the floor is learned and above the
// chain's silence, and the idle floor far enough above that silence to leave
// a band.
func (r *Rx) departureBand() (lo, hi float64, ok bool) {
	lo, hi = departureSilence, r.idleRef/departureRatio
	return lo, hi, r.learned && r.floor >= lo && hi > lo
}

// quietedOnly reports whether the departure gate alone admitted the blocks
// pw: its band was live in the window (away), and not one of them reached
// idleThr, the threshold the channel set while it idled.
//
// Measured against the idle floor rather than the floor of the moment
// because the floor goes on falling through a departure, onto the carrier,
// and the threshold with it: against that, the hiss either side of the
// quieting — which the lowered threshold keeps in the region — soon stands
// over the line. Measured that way, a keyup that stood nowhere above the
// hiss (the first case of quieted_test.go) had regions read as ones the old
// gate took. What the question asks is whether anything in the region was
// louder than the hiss by the gate's margin, and only the idle floor answers
// it.
//
// The deaf-receiver warning needs the distinction. It judges a region by how
// far the loudest thing heard stands over the threshold, and for a region
// like this the loudest thing heard is the hiss the carrier quieted — the
// figure describes the idle channel, not the signal, and advice drawn from it
// ("raise receive gain") is advice about the wrong thing. A region with any
// block over the idle threshold is left to that figure, which then does
// describe it.
func quietedOnly(pw []float64, away int, idleThr float64) bool {
	if away == 0 {
		return false
	}
	for _, p := range pw {
		if p >= idleThr {
			return false
		}
	}
	return true
}

// quietedBursts is how many of Bursts the departure gate alone admitted; see
// quietedOnly. It reaches the radio through gatediag rather than as a method,
// because Rx's methods are phy's public API and this is a property of one
// gate's design, which an independent implementation owes nothing to.
func (r *Rx) quietedBursts() int { return r.quieted }

func init() {
	gatediag.QuietedBursts = func(rx any) (int, bool) {
		r, ok := rx.(*Rx)
		if !ok {
			return 0, false
		}
		return r.quietedBursts(), true
	}
}

func medianOf(x []float64) float64 {
	s := append([]float64(nil), x...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// lineResidualLimit is the median absolute residual, in samples, above which
// the straight-line timing model is judged not to describe the capture and
// the local-median track takes over. Healthy captures measure well under one
// sample; the wandering bench capture measured up to 11.6.
const lineResidualLimit = 1.5

// medianTrackHalf is the half-width, in symbols, of the local median. 8
// symbols is about 170 ms — short enough to follow the measured wander
// (smooth curves over roughly half a second and up), long enough that the
// median still suppresses the ~1-sample noise of a single measurement.
const medianTrackHalf = 8

// timingStepMax reports the largest symbol-to-symbol timing change that the
// frame's own clock offset does not account for, in samples. See
// phy.Sounding.TimingStepMax for why it is published.
//
// The differences between consecutive timing measurements are, on a healthy
// capture, all about the same: one sample clock running at a fixed ratio to
// the other advances the timing by a constant per symbol. Their MEDIAN is that
// constant, and it is a median rather than a mean so that the one step being
// looked for cannot inflate the baseline it is being measured against. What
// remains after subtracting it is measurement noise -- well under a sample --
// except where the capture chain removed samples, which appears as a single
// difference larger by the amount removed.
//
// Deliberately the maximum rather than a count: two excisions in one frame is
// no worse than one, since either loses it, and the size is the datum that
// says a step happened at all rather than the timing estimator being noisy.
func timingStepMax(ty []float64) float64 {
	// Two differences at minimum, or the median IS the single difference and
	// the answer is trivially zero for any input.
	if len(ty) < 4 {
		return 0
	}
	d := make([]float64, len(ty)-1)
	for i := range d {
		d[i] = ty[i+1] - ty[i]
	}
	slope := medianOf(d)
	worst := 0.0
	for _, v := range d {
		if a := math.Abs(v - slope); a > worst {
			worst = a
		}
	}
	return worst
}

// medianTrack is a running local median over the per-symbol timing
// measurements: robust to the odd wild estimate, and able to bend where a
// fitted line cannot.
func medianTrack(ty []float64, half int) []float64 {
	out := make([]float64, len(ty))
	win := make([]float64, 0, 2*half+1)
	for s := range ty {
		lo, hi := s-half, s+half+1
		if lo < 0 {
			lo = 0
		}
		if hi > len(ty) {
			hi = len(ty)
		}
		win = append(win[:0], ty[lo:hi]...)
		sort.Float64s(win)
		out[s] = win[len(win)/2]
	}
	return out
}

// nextBurst finds the next fully-arrived energetic region after r.done.
//
// The gate has to survive the envelope nulls: with a 20 Hz real-mixer offset
// the signal genuinely goes to zero forty times a second, and a naive
// threshold chops one frame into forty fragments. So the above-threshold mask
// is morphologically closed over a quarter of a second before regions are
// read off it.
func (r *Rx) nextBurst() (lo, hi int, settled, ok bool) {
	r.retried, r.reached = nil, false
	const step = 256
	// Bridge only what a burst's own shape can produce — the raised-cosine
	// edges and a symbol boundary. This used to bridge a quarter of a second,
	// solely because the old channel simulator's broken frequency offset drove
	// the envelope to zero forty times a second; there are no such nulls in a
	// real signal, and closing over 250 ms made the gate depend on seeing a
	// quarter second at a time, which is not how a sound card delivers audio.
	const closeGap = symLen / step
	n := len(r.buf)
	if n-r.done < 8*symLen {
		return 0, 0, false, false
	}
	np := n / step
	pw := make([]float64, np)
	for i := 0; i < np; i++ {
		var acc float64
		for j := 0; j < step; j++ {
			v := r.buf[i*step+j]
			acc += v * v
		}
		pw[i] = acc / step
	}

	// Threshold from the quiet end of the buffer, not from its loudest block.
	//
	// A fraction of the maximum cannot work on a stream: the maximum changes as
	// audio arrives, so the same transmission is gated differently depending on
	// how the sound card happened to chunk it — which is why this decoded
	// nothing when fed in chunks and everything when handed one buffer. A low
	// percentile is a noise-floor estimate, and a noise floor does not care
	// where the buffer boundaries fall.
	// Quiet after the frame that set the floor's hold ends it; quiet before
	// that frame does not (see floorDeafAfter). The distinction is needed
	// because the buffer is trimmed only when Process returns: a call that
	// carries a scan's worth of audio past a frame decoded within it still
	// holds the quiet the burst began with, and read anywhere in the window
	// that quiet ended the hold the moment it was set. In 200 ms periods two
	// lost headers after a decoded BPSK-1/2 frame then cost the frame after
	// them at 3 alignments of 24.
	if r.heardAt > 0 {
		thr := r.floor * burstThreshold
		for _, v := range pw[max(0, int(r.heardAt-r.base)/step):] {
			if v < thr {
				r.heardAt = 0
				break
			}
		}
	}
	sorted := append([]float64(nil), pw...)
	sort.Float64s(sorted)
	floor := r.trackFloor(sorted, r.floorStep())
	thr := floor * burstThreshold
	// A departure below the idle floor is signal, and while a sustained one is
	// in the window so is everything above the chain's own silence; see
	// departureRatio.
	dlo, dhi, ok := r.departureBand()
	away := 0
	if ok {
		away = sort.SearchFloat64s(sorted, dhi) - sort.SearchFloat64s(sorted, dlo)
	}
	r.followIdle(away > 0 || sorted[0] < departureSilence)
	switch {
	case away*step >= r.prof.minBurstRun:
		r.departing = true
	case away == 0:
		r.departing = false
	}
	if r.departing && dlo < thr {
		thr = dlo
	}
	if mx := sorted[len(sorted)-1]; mx < thr && away == 0 {
		// Nothing here stands above the noise — and quiet that has been
		// scanned can be released. Every return on this page that concludes
		// "no burst yet" must advance r.done past the quiet it scanned,
		// because the trim in Process only runs when done moves: without
		// that, a station listening to a quiet channel — the normal state of
		// a listening station — retained every sample it ever captured, as
		// float64. Measured on the bench pair: 365 MB in nine minutes, 2.5 GB
		// in a quarter of an hour, plus the cost of re-scanning and
		// re-sorting the whole history every chunk.
		r.releaseQuiet(np * step)
		return 0, 0, false, false
	}

	on := make([]bool, np)
	for i := range pw {
		on[i] = pw[i] >= thr || away > 0 && pw[i] >= dlo && pw[i] < dhi
	}
	for i := 0; i < np; i++ {
		if on[i] {
			continue
		}
		j := i
		for j < np && !on[j] {
			j++
		}
		// A quiet run that reaches the end of what has arrived is bridged
		// too, while it is no longer than closeGap: until more of it arrives
		// it cannot be told from a dip the next block ends, and leaving it
		// open let the region before it settle mid-transmission. Whether that
		// happened depended on where the buffer ended, not on the audio — a
		// receiver handed 256-sample periods looks at every block of a
		// pending burst as the newest, so any single block of it dipping
		// under threshold settled the region, which was decoded as a
		// fragment, failed and was consumed. Measured on the 2026-09-25 f4
		// capture fed without its silence lead, whose first frame sits a
		// median of about 2 dB over the threshold: at 256 samples its region
		// settled at 0.603 s on one block 0.9 dB under threshold with the
		// next one 2.9 dB over, and the frame came out only at 2400- and
		// 4800-sample chunks. The settle waits for the quiet that would end
		// the run in any chunking — closeGap blocks more audio, 21 ms, after
		// the end of a burst. A frame that decodes does not wait for it: the
		// streaming path delivers it once its stated end has arrived, settled
		// or not, and on synthetic frames at 16 to 25 chunk alignments each
		// of 256, 1024 and 4800 samples none came out later than before.
		if i > 0 && j-i <= closeGap {
			for k := i; k < j; k++ {
				on[k] = true
			}
		}
		i = j
	}
	held := r.holdGate(on, step)

	i := r.done / step
	for i < np && !on[i] {
		i++
	}
	if i >= np {
		r.releaseQuiet(np * step) // all quiet after done; see above
		return 0, 0, false, false
	}
	j := i
	for j < np && on[j] {
		j++
	}
	// A run that reaches the end of what has arrived is a burst still being
	// received, not a burst to decode. Consuming it would fail on a fragment
	// and then advance past it, losing a frame that was merely incomplete —
	// which on a stream is every frame, because audio always arrives split.
	// Wait for the quiet that proves the transmission ended — but release the
	// quiet *before* the burst, keeping the same two-block margin the decode
	// path takes below, so an arbitrarily long carrier bounds the buffer at
	// the carrier's own length rather than the session's.
	if j >= np {
		if (np-i)*step > pendingBurstMax {
			// (unchanged below: the eternal-pending-burst release)
			// A "burst" that has been arriving for a minute and a half is not
			// a transmission, it is the channel changing state under a pinned
			// floor. Measured live: a receiver that booted into a few chunks
			// of interface silence learned its floor from them, the radio's
			// squelch then opened onto steady hiss 40 dB above that floor,
			// and the hiss became one eternal pending burst — the release
			// above kept the poisoned silence as the retained tail, the floor
			// tracker kept learning from it, and the station leaked at the
			// capture rate with the "quiet channel" fix in place. Release the
			// lot, retained tail included: the next window is then all-loud,
			// the deaf-recovery path finally runs, and the floor climbs to
			// the channel that actually exists. Nothing decodable is lost —
			// the transmit path caps a transmission at 60 seconds, and a
			// region this long has already failed to end for half again that.
			//
			// The same holds for a departure below the floor (see
			// departureRatio): one that has not ended in ninety seconds is the
			// channel too — a receive volume turned down under the hiss the
			// reference remembers — so the reference goes with it.
			r.idleRef = r.floor
			r.releaseQuiet(np * step)
			return 0, 0, false, false
		}
		r.releaseQuiet((i - 2) * step)
		// A burst still arriving used to be strictly off limits, because
		// consuming it wholesale would fail on the incomplete tail and then
		// advance past it, losing frames that had merely not finished
		// arriving. But the frames at its FRONT have arrived in full, and
		// the protocol's reply is triggered by the last frame's poll flag —
		// waiting for the silence after the burst cost a measured 1.3 s per
		// exchange on top of the 0.2 s the decode itself needs. So the
		// settled prefix is offered for decoding as a NOT-settled region: the
		// caller may only consume frames that actually decode, never the
		// region itself, so an incomplete tail stays for the next pass and
		// nothing is lost that the completed-region pass would have found. A
		// failed attempt is remembered in pendingTried so the growing burst
		// is re-tried at streamRetryGrowth intervals rather than on every
		// chunk.
		//
		// A header read for a frame still arriving makes an appointment
		// (see appointment). One whose stated end has arrived is due, and
		// its retry goes ahead of any scan, the earliest look first. While
		// none is due and the frame of one is heard arriving, there is
		// nothing to scan: no other frame can begin inside audio that
		// carries this one's pilots. What has been heard of it is marked
		// searched, no further than the last stretch of it that was heard,
		// so that a frame which begins where a cut one stopped is still
		// ahead of the marker.
		ready := n >= r.pendingTried+streamRetryGrowth
		due := r.dueAppointment(r.base + int64(n))
		if due < 0 && ready {
			if through, heard := r.bodyHeard(n); heard {
				if from := through - int64(8*symLen); from > r.pendingFrom {
					r.pendingFrom = from
				}
				r.pendingTried = n
				ready = false
			}
		}
		if run := (np - i) * step; run >= r.prof.minBurstRun && (ready || due >= 0) {
			// Identity of the region, for the burst counter: where its
			// energy starts, taken before the scan window is clamped
			// forward. The clamp moves with every retry, so anchoring to the
			// clamped start would count one endless burst as hundreds.
			r.regionAt = r.base + int64((i-2)*step)
			r.regionQuieted = quietedOnly(pw[i:np], away, r.idleRef*burstThreshold)
			lo = (i - 2) * step
			if lo < 0 {
				lo = 0
			}
			// Never rescan audio that has already been scanned and found
			// nothing. Acquisition hunts sync preambles; one that lies
			// wholly inside audio already offered and not found will not
			// become findable later, so only NEW audio can hold a new frame
			// start — plus a small overlap for a preamble straddling the
			// boundary.
			//
			// Without this the scan starts where the burst's energy started
			// and is repeated as the burst grows, which for a pending burst
			// means up to pendingBurstMax — ninety seconds — of repeated
			// work. Measured on the documented eternal-pending-burst failure
			// (loud hiss over a mislearned floor): thirty seconds of it went
			// from 118x real time to 1.0x. A receiver that only just keeps
			// up on a laptop drops audio on a Pi, and what it drops is the
			// next real transmission.
			//
			// The marker moves on past a header that has been read for a
			// frame still arriving, so the retry is not offered from the
			// marker: it is offered from where the look that read the header
			// began, which the appointment kept, so that the frame's start
			// is in the region for the retry to find again. The appointment
			// is spent by the offer; Process makes it again if the frame
			// answers "not yet" once more (awaitWindow).
			if due >= 0 {
				if from := int(r.appts[due].from - r.base); from > lo {
					lo = from
				}
				a := r.appts[due]
				r.retried = &a
				r.spent = append(r.spent, a.at)
				r.appts = slices.Delete(r.appts, due, due+1)
				r.syncNeed()
			} else if r.pendingFrom > r.base {
				if from := int(r.pendingFrom - r.base); from > lo {
					lo = from
				}
			}
			// Everything that has arrived, not just the whole blocks the mask
			// covers: flooring to np*step clips up to a block of the newest
			// audio, and when a burst ends with its last frame those are the
			// samples that frame's final window needs.
			if lo < n {
				return lo, n, false, true
			}
		}
		return 0, 0, false, false
	}
	lo = i * step
	hi = j * step
	r.regionAt = r.base + int64(lo)
	r.regionEnd = r.base + int64(hi)
	r.heldNext = 0
	for _, h := range held {
		if h > i && h < j && (r.heldNext == 0 || r.base+int64(h*step) < r.heldNext) {
			r.heldNext = r.base + int64(h*step)
		}
	}
	r.regionQuieted = quietedOnly(pw[i:j], away, r.idleRef*burstThreshold)
	if hi-lo < r.prof.minBurstRun {
		// Released unscanned, and not joined to energy that follows it,
		// though a frame's head can be such a run: a dip wider than closeGap
		// inside the first five symbols leaves the sync symbol here and the
		// rest of the frame in a region with no preamble in it. Measured
		// offline, 400 lone CONNECTs at QPSK-1/2 on a path fading to a
		// hundredth of its level: at 3 Hz 112 had their sync symbol in a
		// run released here, and at 1 Hz 54. With the gate forced open over
		// each whole frame, 34 more decoded at 3 Hz (217 for 183), 46 more
		// were tried with the header not read and 32 more were never tried
		// at their start; at 1 Hz 28 more decoded (265 for 237) and 31 more
		// were tried with the header not read. Joining a short run to
		// energy that follows within 6 blocks (32 ms) gave the 217 and left
		// the 237; within 18 blocks (96 ms) it gave the 265.
		//
		// It was not built. Over the on-air recordings, both profiles in
		// 256-, 1024- and 4800-sample chunks, 60 of the 878 runs released
		// here had energy within 6 blocks after them and 216 within 18, so
		// the pattern is on the air. Joining at 6 blocks delivered the same
		// 417 frames with the same Undecoded and HeaderFails in every
		// replay, and moved Bursts in three recordings; at 18 blocks it
		// lost three frames of the 2026-09-25 f4 capture. The frames it
		// finds are on the simulator's flat fade, and none in a recording;
		// a recording with a frame lost this way is what would reopen it.
		if hi <= r.done {
			return 0, 0, false, false
		}
		r.done = hi
		return r.nextBurst()
	}
	if hi-lo > completedBurstMax {
		// The same judgement as the pending-path cap, on the completed side:
		// a gap-terminated region this long is not a transmission either,
		// and decoding it is not merely futile but expensive — the decode
		// path builds region-sized analytic signals and correlations, a
		// transient of hundreds of megabytes against the 35 MB the caps
		// exist to enforce, and seconds of stall on a Pi-class host.
		// Release it unread and keep scanning. This bound is deliberately
		// tighter than pendingBurstMax: a region can only complete under the
		// pending cap, so a completed-side bound at the same value would
		// never fire — the expensive case is exactly the gap that arrives in
		// the eighty-somethingth second.
		r.releaseQuiet(hi)
		return r.nextBurst()
	}
	k := j
	for k < np && !on[k] {
		k++
	}
	r.settledNext = k * step
	if k == np {
		r.settledNext = n
	}
	lo -= 2 * step
	if lo < 0 {
		lo = 0
	}
	hi += 4 * symLen
	if hi > n {
		hi = n
	}
	return lo, hi, true, true
}

// streamRetryGrowth is how much more audio must arrive after a streaming
// decode attempt found nothing before the still-pending burst is scanned
// again. Acquisition over the region costs real work, chunks arrive ten
// times a second, and a frame is ~48 symbols long — so retrying every
// 8 symbols bounds the retries per frame at about six without adding
// meaningful latency to the frame's own arrival.
const streamRetryGrowth = 8 * symLen

// pendingBurstMax is how long a still-arriving burst may grow before it is
// judged not to be a transmission at all and released unread. The transmit
// path caps a single transmission — batching included — at 60 seconds, and
// no handheld's timeout timer keys longer than that either, so 90 seconds is
// past anything a cooperating station can produce. What does exceed it is a
// channel state change under a mislearned floor, and the cost of releasing a
// real transmission that long would be one lost frame group on a channel
// that has bigger problems.
const pendingBurstMax = 90 * 48000

// completedBurstMax is the longest gap-terminated region worth handing to
// the decoder. The transmit path caps a transmission — batching included —
// at 60 seconds, so 75 is past anything a cooperating station completes,
// with headroom for an operator who raised -max-transmit a little. It must
// sit below pendingBurstMax, or it can never fire at all.
const completedBurstMax = 75 * 48000

// releaseQuiet advances the scan point past audio that has been examined and
// found quiet, so the trim in Process can discard it. Monotonic: a caller
// computing its release point from a block index may land before a previous
// advance, and the scan point never moves backward. The trim keeps two
// symbols of history behind the scan point, which preserves both the leading
// margin decodeBurst takes and a run of sub-threshold blocks for the floor
// tracker to keep learning from.
func (r *Rx) releaseQuiet(upTo int) {
	if upTo > r.done {
		r.done = upTo
	}
}

// scMetric is the Schmidl & Cox timing metric over a region: the squared
// correlation coefficient between the two halves of the sync symbol.
//
// The textbook form normalises by the second half's energy alone, which is
// valid only when both halves carry the same power. They do not here: the
// envelope matched filter deliberately weights samples unequally, so a lag
// whose second half lands in a null would score above 1. Normalising by the
// geometric mean of the two energies keeps the metric a correlation
// coefficient and keeps the peak where the signal is.
func scMetric(x []float64) []float64 {
	const h = fftN / 2
	n := len(x)
	if n < 2*h+1 {
		return nil
	}
	out := make([]float64, n-2*h)
	var p, e1, e2 float64
	for i := 0; i < h; i++ {
		p += x[i] * x[i+h]
		e1 += x[i] * x[i]
		e2 += x[i+h] * x[i+h]
	}
	for d := 0; d < len(out); d++ {
		if e1 > 0 && e2 > 0 {
			out[d] = p * p / (e1 * e2)
		}
		if d+1 < len(out) {
			p += x[d+h]*x[d+2*h] - x[d]*x[d+h]
			e1 += x[d+h]*x[d+h] - x[d]*x[d]
			e2 += x[d+2*h]*x[d+2*h] - x[d+h]*x[d+h]
		}
	}
	return out
}

// decodeBurst decodes the first decodable frame in buf[lo:hi] and reports the
// buf index just past that frame, so the caller can come back for the rest of
// a region that holds several. A failed region reports 0.
func (r *Rx) decodeBurst(lo, hi int) ([]byte, int) {
	r.needRel = 0
	r.needAt = 0
	r.needBody = nil
	r.lookTried = r.lookTried[:0]
	r.lookKnown = r.lookKnown[:0]
	r.lookLost, r.lookHdrFail = r.lookLost[:0], r.lookHdrFail[:0]
	r.cuts = r.cuts[:0]
	r.allowReading(lo, hi)
	before, offered := r.read-(hi-lo), max(r.read, r.readMax)
	p, at := r.decodeSpan(lo, lo, hi, hi)
	r.readTotal += r.read - before
	if p == nil {
		p, at = r.tryKnown(lo, hi, hi)
	}
	if !r.pendingScan {
		r.judged, r.judgedMax = r.read, r.readMax
	} else if n := r.read - offered; n > 0 {
		r.ahead += n
		r.aheadTo = r.base + int64(hi)
	}
	if p != nil {
		r.aheadTo = 0
		if !r.pendingScan {
			r.judgedTo = 0
		}
	}
	return p, at
}

// allowReading sets what the look at buf[lo:hi] may read: read, which starts
// with the region itself, against readMax. A look at audio that settled looks
// have read already goes on their account (mayGoBack).
//
// A look at a burst that is still arriving is not charged to that account, so
// what it takes of goBackFree is counted by itself, once until the scan has
// passed the burst or a frame decodes. Each call can end in such a look, and
// each had the 30 s again until 2026-12-31: calls of one second read 136 s so
// (TestTheThirtySecondsAreGivenOnceToAnArrivingBurst). The settled looks'
// account cannot count it, for each short region that settles at the front of
// the burst begins a new one. Nor is such a look refused the 30 s: a settled
// one behind it does not find every frame it does, and two of 2000 random
// scenes lost one in calls of one second.
func (r *Rx) allowReading(lo, hi int) {
	r.read, r.readMax, r.readFree = hi-lo, (1+descentPasses)*(hi-lo), 0
	if r.base+int64(r.done) >= r.aheadTo {
		r.ahead = 0
	}
	end := r.base + int64(hi)
	if !r.pendingScan {
		end = r.regionEnd // hi has a margin behind it, and the next region may begin in that
	}
	if r.base+int64(lo) < r.judgedTo {
		r.read += r.judged
		r.readMax = r.judgedMax + (1+descentPasses)*int(max(0, end-r.judgedTo))
		r.readFree = goBackFree // beside readMax and not in it, or every look would add 30 s to the account
		if r.pendingScan {
			r.readFree -= r.ahead
		}
	}
	if !r.pendingScan {
		r.judgedTo = max(r.judgedTo, end)
	}
}

// mayGoBack reports whether the scan may go back over n samples that settled
// looks have read and delivered nothing from.
//
// There are two ways back: to the first quiet that only a hold bridged
// (consumeRegion), and to the start of a region that a cut frame's header
// makes longer (Process, reopen). Both happen inside one call, and what is
// behind can hold another header that does the same again. With no bound the
// audio decided how often: six headers at three carrier offsets, each kept
// heard over the dips behind it by pilots laid for it, and 45 s of the
// staircase of descentPasses had one 100 ms call read nearly all of it four
// times over, each time with the descent. That call took 5.9 s of an Apple M4
// Pro, and carrier sense is not brought up to date until a call returns.
//
// So the looks share one account. All that settled looks read of a stretch of
// audio they deliver nothing from is what one look at it may (descentPasses),
// and goBackFree more. It is an account of the audio and not of the call, so
// that it does not hang on where the audio was cut into calls, and it is
// closed when a frame decodes: every frame of a batch in one region is
// another look at the rest of it, as before.
func (r *Rx) mayGoBack(n int) bool {
	return r.judged+n <= r.judgedMax+goBackFree
}

// goBackFree is how much audio may be read again that way beyond three times
// the audio: 30 s, a third of a second's work on an Apple M4 Pro.
//
// The descent may use all of the three, and a frame behind a cut one still has
// to be found. The look that goes back may use it for its own descent too
// (readFree), because such a frame can lie under hiss that is louder: with only
// the way back paid for, 55 of 2984 whole frames that lay so were lost in one
// call, and nearly all of the 30 s was left. In 1200 random mixes of five whole, cut and dipped frames, each
// in three slicings, the scan asked to go back 1067 times; without this 69 of
// them were refused, for want of 1.85 s at the most, and one whole frame was
// lost, in one call (2026-12-31).
const goBackFree = 30 * sampleRate

// decodeSpan is decodeBurst over buf[lo:hi], which is the region
// buf[origin:end] or a quieter stretch of it (see quieterSpans). needRel is
// left relative to origin, where Process reads it.
func (r *Rx) decodeSpan(origin, lo, hi, end int) ([]byte, int) {
	heard := r.buf[lo:hi]
	region := heard
	// Take the frequency offset out before anything tries to find the timing:
	// the real-valued correlators used below lose 13 dB at 20 Hz and lock onto
	// the wrong lag.
	region, coarse := precorrectCFO(region)

	// Candidates are tried in position order, earliest first, and the block
	// CRCs arbitrate. The matched filter still refines each candidate's
	// timing and still rejects the noise peaks the Schmidl & Cox metric
	// invents — but letting it pick ONE winner for the whole region silently
	// assumed a region holds one frame. A fused batch region holds four, all
	// with legitimate sync symbols, and the global winner was whichever
	// happened to correlate best: the trace that found this read
	// candidates=[4] and decoded exactly the third. Front-to-back attempts
	// cost at most syncCandidateCount demod tries, and a spurious candidate
	// that wins an attempt still dies at the header or block CRC — silent,
	// never wrong, exactly as before.
	cutAt := int64(-1) // the start whose header set needRel; see below
	var im []float64   // the Hilbert transform of region, once a start needs it
	for _, start := range r.acquireStarts(region) {
		// Frames come out earliest first, and one ahead of this start may be
		// known to be there. In a stretch so may the one at it, and the
		// stretch may end inside that: a frame that came up out of a fade
		// is quiet at its start and loud behind, and was given up here as cut
		// short (TestAFrameWhoseStartCameInAFadeIsDelivered).
		upTo := lo + start - symLen
		if hi < end {
			upTo = lo + start + symLen
		}
		if p, at := r.tryKnown(origin, end, upTo); p != nil {
			return p, at
		}
		// Take the carrier frequency offset out before demodulating. Timing
		// comes first because the estimate is read off the two reference
		// symbols, and they have to be located before they can be compared;
		// Schmidl & Cox is insensitive enough to an offset for that ordering
		// to work. The correction is sample-aligned, so the start index stays
		// valid. Two stages, wide then narrow: the sync symbol's half-symbol
		// correlation reaches +/-46.9 Hz but is noisy; the reference symbols
		// are precise but wrap beyond +/-23 Hz.
		attempt := region
		total := coarse
		if f, ok := r.estimateCFO(region, start); ok && math.Abs(f) > cfoDeadband {
			total += f
			// The transform is the same for every start and is taken once.
			// Taken for each of four it was three quarters of the longest
			// call on levels-frames-under-hum-20261102.wav, which is 63 s of
			// audio in one look (dataport, 2026-12-29: 4115 ms).
			if im == nil {
				im = hilbertAligned(region)
			}
			attempt = derotate(region, im, -f)
		}
		// One verdict a look for one frame. The two lines overlap (see
		// underLevelFraction), so a frame 3 to 6 dB under its region's level
		// is a candidate at that level and lies in a stretch under it as
		// well; when its payload fails, the stretch would try it again and
		// count it again. Measured before this: twelve frames with their
		// payloads destroyed, 4.5 or 5.5 dB under a second of hiss, read
		// Undecoded 24. Only a start whose header was judged is skipped. A
		// try that got no further than acquisition has counted nothing, and
		// at the edge of the level test it is often the stretch that gets
		// the timing right: skipping every start already tried cost 6 and 7
		// of 40 frames 20 Hz off and 8 dB under a second of hiss, where
		// this costs 4 and 1, and 1 and none are lost with no skip at all.
		//
		// The skip is for stretches, and only there can it fire. The list
		// is emptied for each region, and the starts one acquisition offers
		// are a symbol or more apart (acquireStarts merges closer hits;
		// TestStartsOneAcquisitionOffersAreASymbolApart), so a region's own
		// candidates never skip one another and a look that decodes at its
		// region's level tries the starts it always tried.
		at := r.base + int64(lo+start)
		if slices.ContainsFunc(r.lookTried, func(f int64) bool { return f > at-symLen && f < at+symLen }) {
			continue
		}
		// A pending look meets the header of a frame that is waited for
		// already whenever the frame lies in it. It is known and the frame
		// is not all here, and stopping at it as at news would leave the
		// rest of the look unread: a frame more than 6 dB under it, which
		// only the descent below reaches, would be passed over for good
		// (TestWholeFramesAmongDamagedOnesAreDelivered).
		if r.pendingScan && r.waitedFor(at, end) {
			continue
		}
		r.hdrRead, r.notYet, r.refBuried = false, false, false
		r.attemptAt = at
		if a := r.retried; a != nil && at > a.at-symLen && at < a.at+symLen {
			r.reached = true
		}
		need := r.needRel
		r.cutsRead = !r.pendingScan && hi == end
		p := r.demod(attempt, start, total)
		if r.needRel != need {
			cutAt = at
			r.needAt, r.needCFO = at, total
		}
		if p == nil && r.hum.last != nil {
			p = r.humRetry(attempt, total)
		}
		// In a settled look "not yet" is a frame that ran past the region's
		// end and is noted for it (reopen): that is this look's verdict too,
		// and a stretch that met the frame again counted it as cut besides.
		if r.hdrRead && !r.notYet || r.notYet && !r.pendingScan {
			r.lookTried = append(r.lookTried, at)
		}
		r.noteAttempt(r.attemptAt, p != nil)
		if p != nil {
			r.cfoHz = total
			return p, lo + r.frameEndRel
		}
	}
	if r.needRel > 0 && hi < end {
		// A stretch that stops short of the region's end stops at louder
		// audio, which has arrived: a frame that runs past it is not still
		// arriving, it is under that audio, and waiting brings no more of
		// it. Left standing, the appointment was met at once on every later
		// look and kept the scan from ever marking the region searched, so
		// each look read the whole of a growing region again: debug/2048.wav,
		// 31 s of a foreign waveform that never ends its burst, took 151 s
		// to scan where it had taken 2.
		//
		// It is a frame whose header decoded and whose payload never will,
		// which is what Undecoded exists to show, so it is remembered as any
		// pending failure is and counted when the scan passes it, unless a
		// settled pass counts it first (noteAttempt). Dropped without that,
		// it was counted only if the region settled: a frame whose carrier
		// went 8 or 20 symbols in, at a station idling in open-squelch hiss,
		// read Undecoded 0 at all of ten receivers, also after a later keyup
		// had decoded behind it, and 1 at each when a mute followed the hiss
		// (2026-12-28). 1 at each in both now; while nothing but hiss has
		// followed it waits, as every pending failure does, for the scan to
		// pass it.
		if cutAt >= 0 && !slices.ContainsFunc(r.failedAt, func(f int64) bool { return f > cutAt-symLen && f < cutAt+symLen }) {
			r.failedAt = append(r.failedAt, cutAt)
		}
		r.needRel = 0
		r.needBody = nil
	}
	if r.needRel > 0 {
		// A frame here is still arriving, and its header has said when to
		// come back.
		r.needRel += lo - origin
		return nil, 0
	}
	// What a span holds under its own level is looked at only when nothing
	// at that level decoded or is on its way. That leaves one loss as it
	// has been since the level test was written, and makes "earliest first"
	// (see quieterSpans) true of frames of one level and of a louder frame
	// ahead of a quieter one, not of the reverse. A frame more than 6 dB
	// under a louder frame behind it in the same look is refused at the
	// region's level; the louder one decodes, the return above sends the
	// scan to its end, and the quiet one is behind the scan, untried and not
	// counted, unless an earlier look had read its header (tryKnown). Two
	// frames 50 ms apart handed over in one call: 20 of 40 with the first 7
	// to 25 dB under the second, at 657e444 and now; 40 of 40 in 100 ms
	// chunks, where the quiet frame decodes before the louder has arrived
	// (TestAQuietFrameAheadOfALouderOneInOneLook; SPEC 20.9.2).
	//
	// What the descent costs is time in a look that decodes nothing, once
	// more over the audio for each level it goes down. Measured 2026-12-28
	// on an Apple M4 Pro at a load average of 4 to 5, one tree at a time,
	// 657e444 (no descent) then this: the 252 decodes of the recordings
	// under debug/ 233.6 s then 253.8 s, and the longest single call in
	// 100 ms chunks 21 then 167 ms on 2048.wav (31 s of a foreign waveform,
	// anyradio; seven spans in that look, the deepest two levels under its
	// region), 38 then 154 ms on hiss stepping 3 dB every 300 ms, and 3168
	// to 3179 then 4139 to 4172 ms over three repeats on
	// levels-frames-under-hum-20261102.wav (dataport; twelve spans, the
	// deepest seven levels under, in a look that already took as long as
	// 32 of its chunks last).
	// Carrier sense is brought up to date when a look returns
	// (internal/radio), so a long look is a late reading. Not measured on
	// a Raspberry Pi. Since 2026-12-29 the descent is bounded
	// (descentPasses) and a pass takes one Hilbert transform for all its
	// starts, and the two recordings read 123 and 1851 ms.
	//
	// Nothing at this span's own level decoded or is on its way. What it
	// holds under that level has not been looked at yet: both level tests,
	// the one in precorrectCFO and the one in syncCandidates, are relative
	// to the loudest thing in the audio they are handed.
	for _, q := range quieterSpans(heard) {
		if r.read+q[1]-q[0] > r.readMax+r.readFree {
			continue
		}
		r.read += q[1] - q[0]
		if p, at := r.decodeSpan(origin, lo+q[0], lo+q[1], end); p != nil || r.needRel > 0 {
			return p, at
		}
	}
	return nil, 0
}

// descentPasses is how much audio one look may read again on its way down
// through the stretches under its own level, in lengths of the region it was
// offered. With the pass over the region itself, a look reads no more than
// three times the audio in it, whatever that audio is. One that goes back over
// audio already read has what is left of that audio's account instead, and
// that can be more (allowReading).
//
// Without a bound the audio decides, and audio can be made for it. A burst
// that steps down 3.2 dB at a time, eighteen times, and then holds its lowest
// level has a stretch under one step after another that is nearly the whole
// of it, and each was read in full: one call took 8.4 s for 72 s of
// such audio on an Apple M4 Pro, and takes 2.1 with this, where 60 s at one
// level takes 0.6 (the security review of 2026-12-27, L-1; timed 2026-12-29).
// Nothing in it need be a frame, and carrier sense is not brought up to date
// until the call returns.
//
// Two because frames need one. Over the recordings under debug/ on three
// profiles, in 256-, 1024-, 4800- and 48000-sample chunks, and all this
// package's tests, the 159 looks that found a frame under their level, or
// the header of one still arriving, had read at the most 0.95 of their
// region again by then (2026-12-29). A frame
// under a run of steps that each leave a long stretch is lost with this and
// was not without; none has been seen.
//
// A stretch that is over what is left is passed over and a shorter one
// behind it still tried.
const descentPasses = 2

// quieterSpans returns the stretches of x that sit under its own level,
// earliest first: runs of lags whose windows are 3 dB or more under the level
// x holds for a preamble (see underLevelFraction), long enough to hold a
// frame.
//
// The level test asks that a sync symbol be about as loud as the
// transmission it belongs to, and takes the loudest level the region holds
// for a preamble's length to be that transmission. Open-squelch hiss holds
// its level for as long as it lasts, and a frame over a carrier that quiets
// the hiss sits under it: on the air (2026-09-28) hiss at -30 dBFS, the
// frames at -52. Whenever one look held both, the hiss set the line, every
// lag of the frame was refused, no candidate reached the demodulator and no
// counter moved. Instrumented 2026-12-27 on the scenes of
// TestAKeyupInARegionThatBeganInHiss and
// TestKeyupsOverOpenSquelchDecodeTheSameInLongPeriods: in every lost frame's
// last look the true start scored 0.78 to 0.82 on the Schmidl & Cox metric
// with its window at -51 dBFS against a line at -36 (hiss at -30) or -46
// (hiss at -40), and was admitted and decoded in every look that held no
// hiss (line at -57). Which looks hold both depends on how the audio is
// sliced, which SPEC 20.9.1 item 5 forbids: a region handed over whole, a
// period over 200 ms, and in 100 ms chunks a carrier that drops less than
// 30 ms after its last frame, where the look that first holds the whole
// frame holds a preamble's length of returned hiss as well (20 of 40 frames
// lost over twenty alignments at each tail tried from 0 to 28 ms and none
// from 30 ms; none at any tail in 256- or 1024-sample periods). The modem
// itself unkeys 30 ms after its last sample, and the radio takes its own
// time after that, so a sterna sender at its defaults is just outside the
// last of these, and no recording under debug/ changed its frames in 100 ms
// chunks.
//
// So the level test stands, for the audio at the level it judges, and what
// it refused is then judged by itself. Only when the louder level produced
// nothing: a look that decodes a frame, or reads the header of one still
// arriving, goes exactly as it did before, and the frames of a region still
// come out earliest first because each decode sends the scan back for the
// rest.
//
// A stretch is all the audio its windows cover, to the last sample of the
// last window under the line. It used to stop half a symbol inside each edge
// it shares with the louder level, to keep a remnant of that level out of
// precorrectCFO's 13 dB test, which then judged by the loudest single
// window. That test judges by the level held for a preamble now (heldFor in
// cfo.go), which half a window of anything is not, and the cut cost the
// frame beside the edge: with hiss back on the very sample after a frame's
// audio ends, the floor learned from hiss and 100 ms chunks, the stretch
// stopped short of the frame's stated end, a header was read, the scan took
// the frame for one still arriving behind louder audio and dropped the
// appointment (see decodeSpan), and nothing was counted. 38 of 40 frames
// over twenty alignments at tails of 0 to 3 ms, 40 of 40 without the cut
// (2026-12-28). The cut may not come back while heldFor stands, and heldFor
// may not go while the cut is out: with the offset search judging by the
// loudest window again and no cut, frames 20 Hz off and 16 dB or more under
// a second of hiss are lost in one call.
//
// Nothing else bounds the descent. A stretch was at first also required to
// hold a preamble's length over the gate's threshold, so that the quiet
// after a burst, where a normalised metric scores 1.000 on nothing, was not
// looked at. Measured 2026-12-28, the requirement decided nothing. The gate
// ends a region four symbols into the quiet that closes it and a stretch
// needs five, so that quiet reaches a stretch only behind a short tail of
// something quieter than the burst. In 96 scenes built to reach it (four
// bursts of noise or of a cut frame at -20 dBFS, each with 12 to 80 ms at
// -60 to -84 behind it and then the chain's silence at -80 or -92, forty
// seeds, both profiles) the requirement refused 2397 stretches in 37 of
// the scenes, and with it taken out the frames, HeaderFails, Undecoded and
// Bursts of all 96 came out the same; so did every recording under debug/
// and every test of this package. What keeps such a stretch silent is what
// keeps any candidate silent: the header's CRC, and the reference SNR a
// HeaderFails count requires.
func quieterSpans(x []float64) [][2]int {
	energy, peak := heldLevel(x, len(x)-fftN)
	under := peak * underLevelFraction
	var out [][2]int
	for d := 0; d < len(energy); d++ {
		if energy[d] >= under {
			continue
		}
		e := d
		for e < len(energy) && energy[e] < under {
			e++
		}
		// Lags d to e-1 sit under the line; their windows cover
		// x[d : e-1+fftN].
		lo, hi := d, len(x)
		if e < len(energy) {
			hi = e - 1 + fftN
		}
		d = e
		if hi-lo >= (preambleSyms+1)*symLen {
			out = append(out, [2]int{lo, hi})
		}
	}
	return out
}

// underLevelFraction is the line quieterSpans draws under the level a span
// holds for a preamble: -3 dB, where the level test of syncCandidates refuses
// a lag at -6. The two overlap on purpose. With one line for both, a frame
// 7 dB under the hiss straddled it: some of its windows passed the level
// test and some did not, so it was neither found at the hiss's level, where
// its sync symbol was refused, nor part of a stretch long enough to be looked
// at alone (4 of 40 frames at 7 dB under, where 40 of 40 came out at 6 and at
// 8). Hiss stays over a -3 dB line: in the traces, hiss at -30 dBFS had its
// loudest one-symbol window at -29.5 and held -29.9 for a preamble.
const underLevelFraction = 0.5

// noteAttempt keeps the books for a frame the demodulator has just tried,
// identified by its absolute start, so that a frame whose header decoded and
// whose payload did not is counted once, in one counter, whichever pass sees
// it last. A settled pass that reaches the frame counts it itself — in hdr
// whether its payload or its extent fell short, in hdrFail if the header no
// longer reads — and its verdict stands.
//
// A pending scan does not count the header of a payload it cannot decode, and
// leaves the verdict to the settled pass that later covers the same audio (see
// demod). In a key-up that never settles until it ends — a closed squelch,
// where the quieted carrier between frames sits above the gate, or an open
// one, whose hiss keeps the region pending — that pass never comes for a frame
// that fails in the middle: the next frame decodes, the scan moves past the
// failed one, and its death went uncounted. On the evidence replay that was
// two frames on a capture of 2026-10-06 that reported Undecoded zero, and the
// failed third frame of the 2026-09-25 capture once the floor stopped jumping
// mid-key-up. So a pending failure of a frame that had wholly arrived is
// remembered, and counted when the scan passes it (countPassed) unless a
// settled pass counts it first or it decodes after all. A frame stopped for
// want of audio (notYet) is not a failure, and is neither remembered nor
// forgotten.
func (r *Rx) noteAttempt(at int64, decoded bool) {
	if !r.hdrRead || r.notYet {
		return
	}
	i := slices.IndexFunc(r.failedAt, func(f int64) bool { return f > at-symLen && f < at+symLen })
	switch {
	case decoded || !r.pendingScan:
		// Counted now: with the frame, or by the settled pass's own verdict.
		if i >= 0 {
			r.failedAt = slices.Delete(r.failedAt, i, i+1)
		}
	case i < 0:
		r.failedAt = append(r.failedAt, at)
	}
}

// countPassed counts, as frames whose header decoded and whose payload did
// not, the remembered pending failures that start before upTo — audio the
// receiver will not scan again. See noteAttempt.
func (r *Rx) countPassed(upTo int64) {
	r.failedAt = slices.DeleteFunc(r.failedAt, func(at int64) bool {
		if at < upTo {
			r.hdr++
			return true
		}
		return false
	})
}

// acquireStarts finds the sync-prefix start of every distinct frame
// candidate in the region, earliest first. Empty when nothing acquires.
func (r *Rx) acquireStarts(region []float64) []int {
	x := region

	// --- coarse timing ---
	m := scMetric(x)
	if m == nil {
		return nil
	}
	// Search the whole region: an ignition burst in the silence before the
	// frame can drag the energy gate's start back, so the sync symbol is not
	// reliably near the beginning.
	// Take several candidates, not just the highest.
	//
	// The Schmidl & Cox metric is a *normalised* correlation, so noise alone
	// reaches 1.000 given enough lags to try — the two half-symbol windows only
	// have to resemble each other, and over a quiet tail they eventually do.
	// Measured on a real capture: a genuine sync symbol scored 0.999 at lag 613
	// and the noise after the burst scored 1.000 at lag 22098, so the higher
	// peak was the wrong one and every acknowledgement in that recording was
	// lost. An earlier fix caught the degenerate version of this — near-zero
	// energy giving a ratio of 6.36 — by gating on energy, but a real receiver
	// noise floor has energy, and this peak is a legitimate-looking 1.000.
	//
	// The matched filter is what actually tells them apart: on the same
	// capture it scored 4.2e9 at the true sync symbol against 61.9 at the
	// spurious one. It was never given the chance, because it only searches
	// +/-96 samples around whatever this loop chose. So choose several and let
	// the matched filter decide between them.
	cands := syncCandidates(region, m, syncCandidateCount, fftN/2, 0.10)
	if len(cands) == 0 {
		return nil
	}

	// --- fine timing: matched filter against the known sync symbol ---
	// The Schmidl-Cox plateau is as long as everything cyclic that precedes the
	// useful symbol: the 20-sample prefix plus the 192-sample ramp, which is
	// also a cyclic extension. Its peak can therefore sit up to ~212 samples
	// early, so the matched filter searches asymmetrically forward.
	//
	// The template is g*ref, so the statistic is normalised by the *template's*
	// energy at that lag, not the window's. Normalising by the window energy
	// rewards lags that land in an envelope null, where there is almost no
	// signal and almost no noise, and the detector then reports a frame start
	// 300 samples early.
	// The template comes from the profile, built once at start-up. It used to
	// be a package-level slice filled on first use under a sync.Once: race-
	// free, and silently wrong the moment a second profile existed, because
	// whichever receiver ran first would have installed its own sync symbol
	// and every receiver of the other profile would have correlated against
	// carriers it does not use and never acquired anything.
	ref := r.prof.syncTD
	type hit struct {
		start int
		score float64
	}
	var hits []hit
	for _, d := range cands {
		v, at := matchSync(region, ref, d)
		if v <= 0 {
			continue
		}
		// symStart is the first sample of the sync symbol's cyclic prefix
		symStart := at - cpLen
		if symStart < 0 {
			symStart = 0
		}
		hits = append(hits, hit{symStart, v})
	}
	slices.SortFunc(hits, func(a, b hit) int { return a.start - b.start })
	// Candidates refined onto the same sync symbol are one frame, not two —
	// and within such a cluster the matched-filter score still chooses, as
	// it always did, because a lower-scoring refinement a few samples off
	// puts the FFT window outside the prefix and loses the frame. Position
	// order applies BETWEEN clusters: one attempt per distinct sync symbol,
	// earliest frame first.
	var out []int
	for i := 0; i < len(hits); {
		best := hits[i]
		j := i + 1
		for j < len(hits) && hits[j].start-hits[j-1].start < symLen {
			if hits[j].score > best.score {
				best = hits[j]
			}
			j++
		}
		out = append(out, best.start)
		i = j
	}
	return out
}

// syncCandidateCount is how many timing candidates the matched filter judges.
//
// Four rather than one because the first is not reliably the right one, and
// rather than many because each costs a matched-filter sweep and the true peak
// has never been seen below the top few.
const syncCandidateCount = 4

// preambleSyms is the symbols every frame opens with before its payload: the
// sync symbol, the two reference symbols and the header — the 4 in the
// (4+nsym)*symLen frame length demod computes.
const preambleSyms = 4

// minLevelFraction is how far under the level its region holds for a
// preamble a lag's own window may sit and still be a sync candidate: -6 dB.
const minLevelFraction = 0.25

// heldLevel returns the energy of the one-symbol window at each of the first
// n lags of region, and the level acquisition judges them against.
func heldLevel(region []float64, n int) (energy []float64, peak float64) {
	if n <= 0 {
		return nil, 0
	}
	// Windowed energy over one symbol, as a running sum.
	energy = make([]float64, n)
	var acc float64
	for i := 0; i < fftN && i < len(region); i++ {
		acc += region[i] * region[i]
	}
	loudest := 0.0
	for d := range energy {
		energy[d] = acc
		if acc > loudest {
			loudest = acc
		}
		if d+fftN < len(region) {
			acc += region[d+fftN]*region[d+fftN] - region[d]*region[d]
		}
	}
	// The level a candidate is judged against is the loudest the region
	// stays for a whole preamble — sync, both references, header — not its
	// loudest single window. A transmission holds its level for that long; a
	// click does not. The radio's own receive audio returning after a keyup
	// arrives as a full-scale step, and the far station's frame can start
	// 112-133 ms behind it (measured, 2026-09-25): the step's windows sat
	// 23-26 dB above the sync symbol's, so every lag of the frame failed the
	// -6 dB test and acquisition returned nothing. On a pending region that
	// is worse than one failed look — the scan marks that audio as searched
	// and never returns to it, so the frame was lost whenever the scan window
	// held both, which depended only on where the chunk boundaries fell.
	//
	// The cost, measured: with the transient no longer vetoing a region,
	// admission is back to the energy test alone, so the four slots go to the
	// highest metric among admitted lags everywhere. A clean periodic tone at a
	// multiple of the carrier spacing scores near 1 and can fill them; a
	// constructed click-frame-tone sequence that HEAD decoded at 10 of 10
	// chunk alignments decodes at 7. Nothing like it has been seen on the air,
	// where the step cost real frames every session. If it ever is, rank or
	// reserve the slots by something other than the metric; not a setting.
	for d := 0; d+(preambleSyms-1)*symLen < len(energy); d++ {
		held := energy[d]
		for j := 1; j < preambleSyms; j++ {
			held = min(held, energy[d+j*symLen])
		}
		peak = max(peak, held)
	}
	if peak == 0 {
		// Too short to hold a preamble past any lag: nothing here can
		// decode, and the single-window level is all there is to go on.
		peak = loudest
	}
	return energy, peak
}

// syncCandidates returns up to n well-separated timing candidates, strongest
// first, considering only lags where there is actually a signal.
//
// The energy test is what makes this work, and ranking by the metric alone is
// what did not. Measured on one real capture: 3485 of 22608 lags scored above
// 0.9, the genuine sync symbol scored 0.998 and noise in the quiet tail after
// the burst scored 1.000. Picking the maximum is therefore close to a coin
// toss between the true peak and several thousand impostors — the companion
// capture, which decodes, won that toss by two thousandths.
//
// A sync symbol is part of a transmission, so it cannot be somewhere the
// transmission is not. Requiring a candidate's own window to carry within 6 dB
// of the loudest level the region sustains for a whole preamble (see below)
// discards every lag in the tail without any appeal to the metric, and 6 dB is
// a wide margin against the ~27 dB between this signal and this noise floor.
//
// Separation matters too: the metric has a plateau as long as everything
// cyclic before the useful symbol, so the top few raw samples of one peak are
// all the same candidate and would fill every slot.
func syncCandidates(region, m []float64, n, minSep int, floor float64) []int {
	energy, peak := heldLevel(region, len(m))
	need := peak * minLevelFraction

	out := make([]int, 0, n)
	taken := make([]bool, len(m))
	for len(out) < n {
		best, bestD := floor, -1
		for d := range m {
			if !taken[d] && energy[d] >= need && m[d] > best {
				best, bestD = m[d], d
			}
		}
		if bestD < 0 {
			break
		}
		out = append(out, bestD)
		for d := max(0, bestD-minSep); d < min(len(m), bestD+minSep); d++ {
			taken[d] = true
		}
	}
	return out
}

// matchSync correlates the known sync symbol against the region near d,
// returning the best score and where it was found.
//
// The statistic is normalised by the *template's* energy rather than the
// window's. Normalising by the window rewards lags that land in a quiet patch,
// where there is almost no signal and almost no noise, and the detector then
// reports a frame start hundreds of samples early.
func matchSync(region, ref []float64, d int) (score float64, at int) {
	lo := d - 96
	if lo < 0 {
		lo = 0
	}
	// The Schmidl-Cox plateau is as long as everything cyclic that precedes the
	// useful symbol: the 20-sample prefix plus the 192-sample ramp, which is
	// also a cyclic extension. Its peak can therefore sit up to ~212 samples
	// early, so the search is asymmetric, forward.
	hi := d + 96 + cpLen + rampLen
	if hi+fftN > len(region) {
		hi = len(region) - fftN
	}
	best, bestAt := 0.0, -1
	for p := lo; p <= hi; p++ {
		var c, et float64
		for i := 0; i < fftN; i++ {
			t := ref[i]
			c += region[p+i] * t
			et += t * t
		}
		if et <= 0 {
			continue
		}
		if v := c * c / et; v > best {
			best, bestAt = v, p
		}
	}
	return best, bestAt
}

// fftAt runs the FFT for the symbol whose cyclic prefix starts at p, returning
// the occupied carriers. The window is placed halfway into the prefix so that
// a small timing error in either direction stays cyclic.
func (r *Rx) fftAt(x []float64, p int) []complex128 {
	s := p + cpLen/2
	if s < 0 || s+fftN > len(x) {
		return nil
	}
	for i := 0; i < fftN; i++ {
		r.win[i] = complex(x[s+i], 0)
	}
	r.plan.run(r.win, false)
	out := make([]complex128, r.prof.nCar)
	copy(out, r.win[r.prof.carLo:r.prof.carHi+1])
	return out
}

// demod takes the already-measured carrier offset as an argument purely so the
// sounding can carry it: r.cfoHz is written by decodeBurst only after a
// successful return, and the soundings that matter most are the failures.
func (r *Rx) demod(x []float64, start int, cfoHz float64) []byte {
	r.hum.last = nil
	// --- reference symbols ---
	y1 := r.fftAt(x, start+symLen)
	y2 := r.fftAt(x, start+2*symLen)
	if y1 == nil || y2 == nil {
		return nil
	}
	nCar := r.prof.nCar
	rv := make([]complex128, nCar)
	for i := 0; i < nCar; i++ {
		rv[i] = r.prof.refFD[r.prof.carLo+i]
	}

	// Theil-Sen on the phase difference of the two identical symbols against
	// carrier index: slope is the timing drift per symbol, intercept the
	// residual rotation. This is aicodix's estimator; over one symbol pair at
	// FM numerology the baseline is short, so it is only a starting value.
	xs := make([]float64, nCar)
	ys := make([]float64, nCar)
	for i := 0; i < nCar; i++ {
		xs[i] = float64(r.prof.carLo + i)
		ys[i] = cmplx.Phase(y2[i] * cmplx.Conj(y1[i]))
	}
	unwrap(ys)
	sl, _ := theilSen(xs, ys)
	r.ppmCoarse = sl * fftN / (2 * math.Pi) / symLen * 1e6

	// channel estimate: average the two reference symbols after removing any
	// gain/phase difference between them
	var num, den complex128
	for i := 0; i < nCar; i++ {
		num += y2[i] * cmplx.Conj(y1[i])
		den += complex(real(y1[i])*real(y1[i])+imag(y1[i])*imag(y1[i]), 0)
	}
	g2 := complex(1, 0)
	if cmplx.Abs(den) > 0 {
		g2 = num / den
	}
	h := make([]complex128, nCar)
	for i := 0; i < nCar; i++ {
		v := (y1[i] + y2[i]/g2) / 2
		h[i] = v / rv[i]
	}

	// The sounding's level tap: the RAW estimate, one copy, no other
	// arithmetic, taken before smoothChannel — the smoother clamps its
	// averaging window at the array ends, so carrier 0 is averaged over a
	// one-sided window and the band edges come out biased at exactly the
	// carriers a path diagnosis cares about. The raw copy is noisier, about
	// 0.4 dB per carrier at 20 dB in-band SNR from a two-symbol average, and
	// that is resolved by cross-frame medians downstream, not here.
	levelDB := make([]float64, nCar)
	for i := range levelDB {
		levelDB[i] = 20 * math.Log10(cmplx.Abs(h[i]))
	}
	snd := phy.Sounding{
		Stage:    phy.StageAcquired,
		ProfName: r.prof.name,
		CarLo:    r.prof.carLo,
		CarHi:    r.prof.carHi,
		Pilot:    append([]bool(nil), r.prof.isPilot...),
		LevelDB:  levelDB,
		CFOHz:    cfoHz,
	}
	// Emitted at every exit from here on, whatever the frame's fate: a frame
	// whose payload dies still carries a complete MER profile (StageHeader),
	// and one that dies earlier still carries a level shape (StageAcquired,
	// which nothing downstream treats as validated). Emission inside demod is
	// the whole design: the snapshot leaves by value, whole, never assembled
	// by a caller from separately-sampled accessors.
	defer r.emitSounding(&snd)

	h = smoothChannel(h, r.prof.chanSmooth)

	// link SNR, measured here because this is the last point at which the
	// receiver holds two received copies of one known signal. See
	// refPairNoise. A frame is never dropped for a failed measurement: the
	// reported number is a diagnostic, the payload is the job.
	linkNV, okNV := r.refPairNoise(y1, y2, h, sl)

	// --- header ---
	//
	// The header gets the same courtesy the data symbols get, and for the
	// same reason. Its window sat on the fixed acquisition grid while every
	// data symbol was nudged onto a measured track, so as the clocks
	// diverged the header drifted out from under its own channel estimate —
	// which is measured one and a half symbols earlier, on the reference
	// pair. Past about 2000 ppm the residual phase ramp across the carriers
	// broke the header CRC while acquisition, CFO and reference SNR were all
	// healthy: 17.4 dB and hdrOK=false, the whole frame lost at the one
	// symbol nothing was tracking.
	//
	// The correction is the drift between the reference pair's centre and
	// the header, taken from the estimate the reference pair has just
	// produced. It only has to land inside the tolerance, which measured
	// about seven samples wide; what matters is that it grows with the
	// offset instead of staying at zero. The negation is ppmCoarse's own
	// sign convention against this window, established by measuring which
	// nudges decode at a known offset rather than by reasoning about it.
	//
	// Measured effect, both signs, QAM16-1/2: short frames went from failing
	// past 2000 ppm to decoding at 5000, long 32-block frames from 2000 to
	// 3000, where the data-symbol model becomes the binding limit instead.
	// The bench host's worst measured pacing is about 1800.
	hdrNudge := int(math.Round(-r.ppmCoarse / 1e6 * 1.5 * symLen))
	yh := r.fftAt(x, start+3*symLen+hdrNudge)
	if yh == nil {
		return nil
	}
	// noise estimate from the reference symbols, for the header LLRs
	var rn float64
	for i := 0; i < nCar; i++ {
		e := y1[i]/h[i] - rv[i]
		rn += real(e)*real(e) + imag(e)*imag(e)
	}
	rn /= float64(nCar)
	if rn < nvFloor {
		rn = nvFloor
	}
	r.refBuried = rn >= 1
	mode, length, ok := r.decodeHeader(yh, h, rn)
	if !ok {
		// Counted, because until now it was not, and that invisibility caused
		// a wrong diagnosis. Undecoded() is hdr-frames and hdr only rises
		// AFTER a header decodes, so a header CRC failure moved no counter at
		// all: a link losing every frame here reported gated bursts, zero
		// undecodable frames and no failed blocks — which reads exactly like a
		// failure somewhere earlier, and was argued to be one.
		//
		// Two gates, and both were paid for.
		//
		// Settled regions only, exactly as r.hdr is counted below: a region
		// still growing is offered to the demodulator again on every chunk, so
		// counting speculative looks measures how often the receiver tried
		// rather than how often a frame died.
		//
		// And a plausible reference SNR, because decodeBurst attempts EVERY
		// candidate acquireStarts returns and most of those are noise. The
		// matched filter deliberately offers several starts and lets the CRCs
		// arbitrate, so a spurious candidate failing its header is the design
		// working, not a frame being lost. Measured on a real capture, the
		// true candidate read refSNR 29.4 dB while its companions read -4.8,
		// -6.0, -6.1, -9.2 and -13.7: nothing whose reference symbols are
		// buried below their own noise was ever going to decode.
		//
		// rn is a noise power relative to the reference, so rn >= 1 is refSNR
		// <= 0 dB. Counting those turned the first on-air run into 148 failures
		// against 56 gated regions and 17 frames — a number that could not be
		// compared with anything, and which I nonetheless compared.
		if !r.pendingScan && rn < 1 && r.hum.again == nil {
			r.hdrFail++
			r.lookHdrFail = append(r.lookHdrFail, r.attemptAt)
			r.hdrRead = true // this pass's verdict on the frame; see noteAttempt
		}
		return nil
	}
	if mode >= len(Modes) || length == 0 || length > 4095 {
		return nil
	}
	if a := r.hum.again; a != nil && (mode != a.mode || length != a.length) {
		return nil // not the frame the retry is re-reading; see humFrame.agrees
	}
	md := Modes[mode]
	nb := (length + blockBytes - 1) / blockBytes
	cpb := codedBitsPerBlock(md.Rate34)
	per := r.prof.nData * md.Bits
	nsym := (nb*cpb + per - 1) / per
	// A pending scan waits for the WHOLE frame; the settled check below keeps
	// its one-symbol tolerance. Sharing that tolerance let a pending scan
	// attempt a frame whose last symbol had not arrived: the attempt died for
	// want of audio, needRel stayed zero, and Process read that as "nothing
	// here" and moved pendingFrom eight symbols short of the audio's end —
	// past the sync of any frame longer than that. In a region that never
	// settles (open squelch) nothing scanned it again. On the air it was an
	// acknowledgement 0.4 s after unkey, clean at 14 dB reference SNR, lost
	// because the scan that first read its header came 204 samples early.
	if end := start + (4+nsym)*symLen; (r.pendingScan && end > len(x)) || end > len(x)+symLen {
		if r.pendingScan {
			// The burst is still arriving and this frame's own header says
			// how much of it is still to come. Not a failure and not an
			// Undecoded — the frame has simply not finished arriving — so no
			// header is counted (it will be, when the frame is complete) and
			// the needed extent is recorded so the retry can be scheduled at
			// the frame's stated end instead of by blind rescanning.
			if r.needRel == 0 || end < r.needRel {
				r.needRel = end
				// What this look measured of the frame, kept so that its
				// body can be listened for while it arrives; see bodyHeard.
				r.needBody = &bodyWatch{h: append([]complex128(nil), h...), nsym: nsym}
			}
			return nil
		}
		// A settled region too short for the frame its header describes. The
		// gate may have closed it on a fade inside the frame, so unless that
		// has been ruled out Process asks the gate again, and the frame is
		// judged, and counted, by what comes of it.
		if r.cutsRead && r.hum.again == nil && r.reopen(end-start, h, cfoHz, nsym) {
			r.notYet = true
			return nil
		}
		// A truncated transmission, and exactly what Undecoded exists to show.
		if r.hum.again == nil {
			r.hdr++
			r.lookLost = append(r.lookLost, r.attemptAt)
		}
		r.hdrRead = true
		return nil
	}
	// A pending scan is speculative. It runs on the settled prefix of a burst
	// that is still arriving, so a payload failure there means "not yet",
	// not "the payload was corrupt" — and the frame is retried, and normally
	// decodes, when the rest of it turns up. Counting its header would make
	// a healthy receiver report the one signature Undecoded exists to name:
	// headers decoding while payloads do not, which is the mic-path failure.
	//
	// Measured on the six recorded on-air captures, HEAD against 5ecb747:
	// every single unit of Undecoded's increase was one of these speculative
	// attempts (2, 2 and 3 across the three sessions that moved), while the
	// settled-region count was identical to the old decoder's on every
	// capture. So the header is counted below, when the frame decodes, and
	// judging a real failure is left to the settled pass — which sees the
	// same audio and is the pass that has the whole frame — or, where no
	// settled pass will come, to the scan moving past it (see noteAttempt).
	if !r.pendingScan && r.hum.again == nil {
		r.hdr++
		r.lookLost = append(r.lookLost, r.attemptAt)
	}
	r.hdrRead = true
	// Where this frame's audio ends, region-relative: sync, two references,
	// the header, then nsym data symbols. Read by decodeBurst only when the
	// decode below succeeds, so the scan can advance frame by frame through
	// a region that holds several.
	r.frameEndRel = start + (4+nsym)*symLen

	// --- data symbols, two passes ---
	//
	// Pass 1 measures the timing error of every symbol against a fixed grid.
	// The per-symbol measurement is *worse than useless* on its own: at 200 ppm
	// the true drift is 0.21 samples per symbol, while eight pilots at 7 dB
	// give a phase-slope estimate whose noise is equivalent to about one whole
	// sample. Feeding that straight into a window nudge makes the FFT window
	// random-walk out of the 20-sample cyclic prefix. A Theil-Sen line through
	// all the measurements recovers the drift the individual measurements
	// cannot see, and pass 2 flies the window along that line.
	cst := constFor(md.Bits)
	var tx, ty []float64
	// Pass 1 uses a plain FFT, not the ICI solver. The inter-carrier
	// interference corrupts the pilot phases, but it corrupts them randomly,
	// and a line fitted through forty symbols does not care: measured, the
	// results are the same either way and the receiver runs 1.6x faster.
	// Pass 1 flies its own window along a running prediction — closed loop —
	// rather than measuring every symbol against the fixed acquisition grid.
	// The pilot phase-slope estimate is only unambiguous within
	// +-fftN/(2*pilotStride) = +-73 samples, and it degrades well before
	// that: as the carrier-to-carrier pilot phase steps approach +-pi, the
	// unwrap across carriers starts folding and the fitted slope is biased
	// toward zero. Measured on a capture that runs 1000 ppm fast — the new
	// bench host's real pacing, which this receiver reports as a ClockPPM
	// near -1000, more samples than were sent — an open-loop measurement
	// read -37 samples where the true
	// offset was -55, then wrapped outright, and no after-the-fact
	// unwrapping can repair measurements that were wrong before they
	// wrapped. Nudging the measurement window onto the prediction keeps
	// every measurement within a few samples of zero, where it is exact;
	// the prediction is a median of the last few absolute measurements, so
	// one wild estimate cannot steer the window off the frame.
	var recent []float64
	for s := 0; s < nsym; s++ {
		nudge := 0
		if len(recent) > 0 {
			nudge = int(math.Round(medianOf(recent)))
		}
		p := start + (4+s)*symLen + nudge
		y := r.fftAt(x, p)
		if y == nil {
			r.awaitWindow(p, len(x))
			return nil
		}
		sl, _, _, _, ok := r.pilotFit(y, h, s)
		if !ok {
			return nil
		}
		m := float64(nudge) - sl*fftN/(2*math.Pi)
		tx = append(tx, float64(s))
		ty = append(ty, m)
		recent = append(recent, m)
		if len(recent) > 5 {
			recent = recent[1:]
		}
	}
	beta, alpha := 0.0, 0.0
	var track []float64
	// Two points are enough for a slope, and frames too short for a good fit
	// are exactly the frames that cannot afford to go without one. This gate
	// was nsym >= 6, on the theory that short frames span too little time to
	// accumulate drift worth modelling. The bench disproved it: QAM16-1/2
	// packs every frame up to 32 bytes into nsym=4, and at the +1500 ppm the
	// new host's playback timebase actually slews, four untracked symbols
	// walk the FFT window several samples off the symbol — the lone block
	// fails CRC while every long frame on the same channel decodes, because
	// long frames get the very model short ones were denied. Measured cliff:
	// ~1000-1300 ppm depending on the burst; the session's acknowledgements
	// died at +1500 while its sub-900-ppm control frames survived. A 4-point
	// Theil-Sen is noisy (~25% on the slope), but the pass-2 window only
	// needs the model within a couple of samples, and the residual switch
	// below still applies. The acquisition stage itself gives out near
	// +-2000 ppm, so this model is no longer the binding limit.
	if nsym >= 2 {
		beta, alpha = theilSen(tx, ty)
		// The line assumes the two sample clocks differ by a constant ratio,
		// and real capture chains break that assumption. Measured on a bench
		// recording: the effective clock ratio wandered along smooth curves
		// spanning -670 to +766 ppm, the per-symbol timing moved +-5 to 12
		// samples within one 2.3 s frame, and the line's residual left a
		// phase ramp that destroyed the band-edge carriers — whose interleaver
		// columns are the first and last handful of blocks, so every long
		// frame died at block CRC while every short frame (which bypasses
		// this model entirely) decoded. A USB audio path or an adaptive
		// resampler slews; a crystal pair does not, and this model must
		// survive both.
		//
		// The line stays, because on a well-behaved channel forty noisy
		// measurements genuinely do share one slope and the global fit is the
		// best noise suppressor there is. The median of the line's absolute
		// residuals is the discriminator: healthy captures measure well under
		// a sample, the wandering one measured up to 11.6. Only when the line
		// is demonstrably not describing the data does the model switch to a
		// local median of the same measurements — noisier than the line, but
		// it follows the wander the line cannot represent.
		res := make([]float64, nsym)
		for s := 0; s < nsym; s++ {
			res[s] = math.Abs(ty[s] - (alpha + beta*float64(s)))
		}
		sort.Float64s(res)
		if res[nsym/2] > lineResidualLimit {
			track = medianTrack(ty, medianTrackHalf)
		}
	}
	r.ppm = -beta / symLen * 1e6
	r.timingStep = timingStepMax(ty)

	var syms []humSym // for the hum retry
	if !r.hum.off {
		syms = make([]humSym, nsym)
	}
	grid := make([]float64, nsym*per)
	merNum := make([]float64, nCar)
	merDen := make([]float64, nCar)

	for s := 0; s < nsym; s++ {
		model := alpha + beta*float64(s)
		if track != nil {
			model = track[s]
		}
		nudge := int(math.Round(model))
		p := start + (4+s)*symLen + nudge
		y := r.fftAt(x, p)
		if y == nil {
			r.awaitWindow(p, len(x))
			return nil
		}
		// residual sub-sample timing comes from the model, not the noisy
		// per-symbol slope; only the common phase and gain are re-measured.
		slUse := -2 * math.Pi * (model - float64(nudge)) / fftN
		_, ic, gain, nv, ok := r.pilotFitAt(y, h, s, slUse)
		if !ok {
			return nil
		}
		if syms != nil {
			syms[s] = humSym{p: p, sl: slUse, ic: ic, gain: gain}
		}
		di := 0
		for i := 0; i < nCar; i++ {
			c := y[i] / h[i] * cmplx.Exp(complex(0, -(slUse*float64(r.prof.carLo+i)+ic))) / gain
			if r.prof.isPilot[i] {
				// pilot carriers get an MER measurement too, against their
				// known value, so the reported spectrum has no holes in it
				e := c - complex(pilotVal(i, s), 0)
				merNum[i] += real(e)*real(e) + imag(e)*imag(e)
				merDen[i]++
				continue
			}
			copy(grid[s*per+di*md.Bits:], cellLLR(cst, c, nv))
			e := c - hardPoint(cst, c)
			merNum[i] += real(e)*real(e) + imag(e)*imag(e)
			merDen[i]++
			di++
		}
	}

	// measurements
	r.mer = make([]float64, nCar)
	for i := range r.mer {
		if merDen[i] > 0 && merNum[i] > 0 {
			r.mer[i] = -10 * math.Log10(merNum[i]/merDen[i])
		}
	}
	// The reported SNR is the reference-pair measurement, not the mean of the
	// per-symbol pilot residual this used to average. The pilot residual is a
	// fine noise variance for weighting a soft decision — it is measured on
	// cells next to the ones it weights — but it is the wrong thing to publish:
	// it also contains the transmitter's clip distortion, so it saturates at a
	// floor set by the mode's own clip threshold and reports a 10 dB spread
	// across constellations on one unchanged channel. What survives on the data
	// cells is still reported, per carrier, by MER.
	if okNV {
		r.snrDB = -10 * math.Log10(linkNV)
	}

	// The measurements are complete from this point on, whatever the block
	// CRCs decide below, so the sounding is upgraded now: a frame that dies at
	// a block CRC is a StageHeader sounding with a full, valid MER profile —
	// the measurement that matters most, because it describes a path on which
	// frames are dying.
	snd.Stage = phy.StageHeader
	snd.ModeName, snd.ModeBits, snd.Rate34 = md.Name, md.Bits, md.Rate34
	snd.MERdB = append([]float64(nil), r.mer...)
	if okNV {
		snd.SNRdB, snd.SNRValid = -10*math.Log10(linkNV), true
	}
	snd.ClockPPM = r.ppm
	snd.TimingStepMax = r.timingStep

	// --- descramble, deinterleave, decode blocks ---
	descrambleLLR(grid, 0x7A5F)
	coded := make([]float64, nsym*per)
	for i := range coded {
		rr := i % nsym
		cc := i / nsym
		coded[i] = grid[rr*per+cc]
	}
	payload := make([]byte, 0, nb*blockBytes)
	st := BlockStatus{Total: nb, OK: make([]bool, nb)}
	allOK := true
	for b := 0; b < nb; b++ {
		lo := b * cpb
		hi := lo + cpb
		if hi > len(coded) {
			allOK = false
			break
		}
		pb, ok := decodeBlock(coded[lo:hi], md.Rate34)
		st.OK[b] = ok
		if !ok {
			allOK = false
			payload = append(payload, make([]byte, blockBytes)...)
			continue
		}
		payload = append(payload, pb...)
	}
	r.blocks = st
	snd.Blocks = phy.BlockStatus{Total: st.Total, OK: append([]bool(nil), st.OK...)}
	if !allOK {
		if syms != nil && len(coded) >= nb*cpb {
			r.hum.last = &humFrame{
				start: start, hdrNudge: hdrNudge, h: h, mode: mode, md: md,
				length: length, nb: nb, nsym: nsym, sym: syms,
				coded: coded, payload: payload, ok: st.OK,
				snd: snd, ppm: r.ppm, ppmCoarse: r.ppmCoarse, step: r.timingStep,
				mer: r.mer, snrDB: r.snrDB, blocks: r.blocks,
			}
		}
		return nil
	}
	if a := r.hum.again; a != nil && !a.agrees(payload) {
		return nil
	}
	r.frames++
	if r.pendingScan {
		// Deferred from the header check above: a speculative attempt that
		// actually produced a frame must count its header too, or Undecoded
		// (hdr - frames) goes negative.
		r.hdr++
	}
	snd.Stage = phy.StagePayload
	return payload[:length]
}

// awaitWindow is the data passes' half of the pending scan's completeness
// test. The header states a frame's extent in the transmitter's samples; a
// capture clock offset in the stretching direction adds nearly two samples a
// symbol at the 1800 ppm the bench hosts reach — some seventy over a long
// frame — so the timing track can put the last windows past the stated end,
// and past the audio when the retry scheduled at that end fires on a chunk
// that only just reached it. That is the same "not yet" as a frame whose
// stated end has not arrived and must be answered the same way: schedule the
// retry for the window, never let the scan move past the frame. Measured with
// a 38-symbol frame at channel ClockPPM -1800, swept across a chunk of
// placements in an endless region: one in a hundred was lost without this.
// A settled region is judged as before; it has no more audio to wait for.
func (r *Rx) awaitWindow(p, have int) {
	need := p + cpLen/2 + fftN
	if !r.pendingScan || need <= have {
		return
	}
	r.notYet = true
	if r.needRel == 0 || need < r.needRel {
		r.needRel = need
		// All of this frame has been heard but its last window, so there is
		// no body left to listen for: the appointment counts as heard.
		r.needBody = nil
	}
}

// cellLLR produces max-log LLRs (positive means bit 0) for one cell. Bit 0 of
// the returned slice is the most significant bit of the constellation index,
// matching the modulator's packing.
func cellLLR(c *constellation, z complex128, nv float64) []float64 {
	nb := c.bits
	d0 := make([]float64, nb)
	d1 := make([]float64, nb)
	for i := 0; i < nb; i++ {
		d0[i], d1[i] = math.Inf(1), math.Inf(1)
	}
	for s, p := range c.points {
		dr, di := real(z)-real(p), imag(z)-imag(p)
		d := dr*dr + di*di
		for b := 0; b < nb; b++ {
			if (s>>(nb-1-b))&1 == 0 {
				if d < d0[b] {
					d0[b] = d
				}
			} else if d < d1[b] {
				d1[b] = d
			}
		}
	}
	out := make([]float64, nb)
	for b := 0; b < nb; b++ {
		v := (d1[b] - d0[b]) / nv
		if v > 40 {
			v = 40
		} else if v < -40 {
			v = -40
		}
		out[b] = v
	}
	return out
}

// smoothChannel denoises the channel estimate. w is the half-width of the
// averaging window in carriers, which the profile owns — see Profile.chanSmooth
// for why it is a property of the audio path rather than a constant.
//
// Two reference symbols at 7 dB leave each h[k] with about 25% error, and that
// error lands on every data cell that carrier ever carries: an unsmoothed
// estimate puts a -10 dB EVM floor under the whole frame, which is worse than
// anything the channel itself does. The FM audio path has no multipath, so the
// true response is smooth; the estimate is fitted for linear phase (that is
// just the residual timing offset), averaged across neighbouring carriers with
// the ramp removed, and the ramp put back.
func smoothChannel(h []complex128, w int) []complex128 {
	n := len(h)
	xs := make([]float64, n)
	ph := make([]float64, n)
	for i := 0; i < n; i++ {
		xs[i] = float64(i)
		ph[i] = cmplx.Phase(h[i])
	}
	unwrap(ph)
	sl, ic := theilSen(xs, ph)
	d := make([]complex128, n)
	for i := 0; i < n; i++ {
		d[i] = h[i] * cmplx.Exp(complex(0, -(sl*xs[i]+ic)))
	}
	out := make([]complex128, n)
	for i := 0; i < n; i++ {
		lo, hi := i-w, i+w
		if lo < 0 {
			lo = 0
		}
		if hi > n-1 {
			hi = n - 1
		}
		var acc complex128
		for j := lo; j <= hi; j++ {
			acc += d[j]
		}
		acc /= complex(float64(hi-lo+1), 0)
		out[i] = acc * cmplx.Exp(complex(0, sl*xs[i]+ic))
	}
	return out
}

// refPairNoise measures the path's noise variance from the two reference
// symbols, in units of mean received cell power — so -10*log10 of it is the
// signal-to-noise ratio in the occupied band.
//
// Modulate builds the reference symbol once and appends the same 1044 samples
// twice, so subtracting one received copy from the other cancels the signal
// exactly. That is the whole point: the difference needs no channel estimate,
// no constellation and no hard decisions, so it is the same measurement
// whatever mode is riding on the frame. The pilot residual it replaces could
// not be, because it is taken through the data symbols and therefore carries
// the transmitter's mode-dependent clip distortion with it.
//
// Two things have to come out of the difference before what is left is noise.
// The two sample clocks disagree, which puts a phase ramp across the carriers
// between one symbol and the next: sl is that ramp, already fitted from this
// very pair, so reusing it costs nothing. Removing it is not optional. On a
// 28.1 dB channel a scalar fit alone reads 27.5 dB at 200 ppm, 25.1 at 600,
// 22.3 at 1000 — the new bench host's real playback pacing — and 19.4 at 1500;
// with the ramp out it reads 27.9 to 28.1 at every one of them. What remains
// is one complex gain, which absorbs residual carrier offset (a whole symbol
// of it, 2.7 radians at 20 Hz) and any level change, and is fitted here by
// least squares.
//
// The survivor is n2 - g*n1, variance (1+|g|^2)*sigma^2 per carrier, summed
// over nCar carriers less the one complex parameter just spent. Dividing by
// the smoothed channel's power puts it in per-cell units; h's own noise
// inflates that denominator by about nv/26 — under 0.05 dB at any SNR this
// waveform decodes at — because it is averaged over two symbols and then over
// thirteen carriers.
//
// It is deliberately blind to the transmitter's clip distortion, which is
// identical in both copies and cancels. That is the right call for a number
// whose job is to describe the path and to mean the same thing at both ends of
// a link running different modes; MER reports what actually reached the cells.
func (r *Rx) refPairNoise(y1, y2, h []complex128, sl float64) (float64, bool) {
	nCar := r.prof.nCar
	z := make([]complex128, nCar)
	var gnum complex128
	var gden float64
	for i := 0; i < nCar; i++ {
		z[i] = y2[i] * cmplx.Exp(complex(0, -sl*float64(r.prof.carLo+i)))
		gnum += z[i] * cmplx.Conj(y1[i])
		gden += real(y1[i])*real(y1[i]) + imag(y1[i])*imag(y1[i])
	}
	if gden <= 0 {
		return 0, false
	}
	g := gnum / complex(gden, 0)
	gg := real(g)*real(g) + imag(g)*imag(g)
	var dn, sig float64
	for i := 0; i < nCar; i++ {
		e := z[i] - g*y1[i]
		dn += real(e)*real(e) + imag(e)*imag(e)
		sig += real(h[i])*real(h[i]) + imag(h[i])*imag(h[i])
	}
	if sig <= 0 {
		return 0, false
	}
	nv := dn * float64(nCar) / ((1 + gg) * float64(nCar-1) * sig)
	if nv < nvFloor {
		nv = nvFloor
	}
	return nv, true
}

// pilotFit measures the phase ramp (sample-timing error), common phase, gain
// and residual noise from the pilot carriers of one symbol.
func (r *Rx) pilotFit(y, h []complex128, s int) (sl, ic float64, gain complex128, nv float64, ok bool) {
	var pk, pv []float64
	var e []complex128
	for i := 0; i < r.prof.nCar; i++ {
		if !r.prof.isPilot[i] {
			continue
		}
		if cmplx.Abs(h[i]) < 1e-12 {
			return 0, 0, 0, 0, false
		}
		v := y[i] / h[i] * complex(pilotVal(i, s), 0)
		pk = append(pk, float64(r.prof.carLo+i))
		pv = append(pv, cmplx.Phase(v))
		e = append(e, v)
	}
	unwrap(pv)
	sl, ic = theilSen(pk, pv)
	gain, nv, ok = pilotGain(pk, e, sl, ic)
	return
}

// pilotFitAt is pilotFit with the phase ramp supplied rather than measured.
func (r *Rx) pilotFitAt(y, h []complex128, s int, sl float64) (_ float64, ic float64, gain complex128, nv float64, ok bool) {
	var pk []float64
	var e []complex128
	for i := 0; i < r.prof.nCar; i++ {
		if !r.prof.isPilot[i] {
			continue
		}
		if cmplx.Abs(h[i]) < 1e-12 {
			return 0, 0, 0, 0, false
		}
		v := y[i] / h[i] * complex(pilotVal(i, s), 0)
		pk = append(pk, float64(r.prof.carLo+i))
		e = append(e, v)
	}
	var acc complex128
	for j := range e {
		acc += e[j] * cmplx.Exp(complex(0, -sl*pk[j]))
	}
	ic = cmplx.Phase(acc)
	gain, nv, ok = pilotGain(pk, e, sl, ic)
	return 0, ic, gain, nv, ok
}

func pilotGain(pk []float64, e []complex128, sl, ic float64) (complex128, float64, bool) {
	var gnum complex128
	for j := range e {
		gnum += e[j] * cmplx.Exp(complex(0, -(sl*pk[j]+ic)))
	}
	gain := gnum / complex(float64(len(e)), 0)
	if cmplx.Abs(gain) < 1e-12 {
		return 0, 0, false
	}
	var nv float64
	for j := range e {
		c := e[j]*cmplx.Exp(complex(0, -(sl*pk[j]+ic)))/gain - 1
		nv += real(c)*real(c) + imag(c)*imag(c)
	}
	// Divided by len(e), which is one short of the unbiased estimator: gain is
	// the complex mean of these same pilots, so one complex parameter has
	// already been fitted to the data this residual is measured over and the
	// unbiased divisor would be len(e)-1, understating the noise by
	// 10*log10(8/7) = 0.58 dB.
	//
	// The biased divisor is kept deliberately. Since the reported SNR moved to
	// refPairNoise this value has exactly one consumer — cellLLR — where it is
	// a weight, not a measurement, and correctness of the weight is judged by
	// what decodes. Viterbi's metric is scale-invariant in principle, but the
	// LLRs are clamped at +-40, so scaling them by 8/7 is algebraically a
	// looser clamp and it is not free: over 88,760 paired trials the change
	// moved four block decisions and lost two frames that had verified, with
	// nothing recovered in the other direction. A measurement nobody publishes
	// is not worth two frames.
	nv /= float64(len(e))
	if nv < nvFloor {
		nv = nvFloor
	}
	return gain, nv, true
}

func hardPoint(c *constellation, z complex128) complex128 {
	best, bi := math.Inf(1), 0
	for i, p := range c.points {
		d := real(z-p)*real(z-p) + imag(z-p)*imag(z-p)
		if d < best {
			best, bi = d, i
		}
	}
	return c.points[bi]
}

func descrambleLLR(llr []float64, seed uint16) {
	lfsr := seed
	for i := range llr {
		b := lfsr & 1
		fb := ((lfsr >> 0) ^ (lfsr >> 1)) & 1
		lfsr = (lfsr >> 1) | (fb << 14)
		if b == 1 {
			llr[i] = -llr[i]
		}
	}
}

func (r *Rx) decodeHeader(y, h []complex128, nv float64) (mode, length int, ok bool) {
	nCar := r.prof.nCar
	q := constFor(2)
	llr := make([]float64, nCar*2)
	for i := 0; i < nCar; i++ {
		if cmplx.Abs(h[i]) < 1e-12 {
			return 0, 0, false
		}
		z := y[i] / h[i]
		l := cellLLR(q, z, nv)
		llr[2*i] = l[0]
		llr[2*i+1] = l[1]
	}
	descrambleLLR(llr, 0x1B3D)
	// undo the wrap-around repetition used in headerSymbol
	const infoLen = 16 + 16 + tail
	coded := make([]float64, 2*infoLen)
	for i := range llr {
		coded[i%len(coded)] += llr[i]
	}
	bits := viterbi(coded)
	if len(bits) < 32 {
		return 0, 0, false
	}
	var hdr uint32
	for i := 0; i < 16; i++ {
		hdr = hdr<<1 | uint32(bits[i])
	}
	var crc uint16
	for i := 0; i < 16; i++ {
		crc = crc<<1 | uint16(bits[16+i])
	}
	hb := []byte{byte(hdr >> 8), byte(hdr)}
	if phy.CRC16(hb) != crc {
		return 0, 0, false
	}
	return int(hdr>>12) & 0xF, int(hdr & 0xFFF), true
}
