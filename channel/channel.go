// Package channel simulates the impairments a signal meets between two
// stations, so a waveform can be measured without a radio.
//
// This is the package that decides whether other people can work on this
// project. Most contributors will never own two transceivers, an attenuator and
// a quiet frequency, and even those who do cannot run a repeatable experiment on
// the air — the band is different every hour. A simulator makes waveform work
// an ordinary software problem: change something, run the suite, see whether the
// number moved.
//
// It also makes "better" measurable rather than arguable. Bench tests over a
// cable prove a waveform *works*; only a simulator tells you at what signal-to-
// noise ratio it stops working, which is the figure that actually distinguishes
// one design from another.
//
// The impairments modelled here are the ones measured on real hardware during
// bench testing, not a textbook list:
//
//   - additive white Gaussian noise at a specified SNR
//   - sample-clock offset, because two USB sound cards run from independent
//     oscillators and were observed to differ by as much as 200 ppm
//   - a distortion floor, because a real FM audio chain saturates around
//     25-30 dB EVM regardless of how strong the signal is, and a waveform that
//     assumes otherwise will look excellent here and fail on a radio
//   - carrier frequency offset and drift
//   - hard clipping, so that reducing peak-to-average ratio buys something
//   - flat amplitude fading
//   - burst noise, since ignition and switching supplies do not politely
//     spread their energy
//   - the audio path's own bandwidth, because a microphone socket and a data
//     port are the same radio with two different frequency responses, and which
//     one the cable is wired to decides more about the achievable speed than
//     anything in the waveform
//
// # A warning about trusting this package
//
// An earlier version of it was wrong in a way that quietly reversed a design
// decision. Its "frequency offset" multiplied the real signal by a cosine,
// which produces both sidebands: the sum is the signal amplitude-modulated at
// the offset frequency, a full-depth fade reaching zero twice per cycle. A
// waveform bake-off run through it concluded that single-carrier beat OFDM by
// 89%. With the artefact removed, OFDM wins everywhere by 43-61%. The tests
// passed throughout, because they asserted that the code did what it did.
//
// Tests here therefore assert *properties a channel must have* — that a
// frequency shift produces one sideband and not two, that it preserves the
// envelope, that chunked delivery equals one-shot delivery — rather than
// re-stating the implementation. A simulator nobody can check is worth less
// than no simulator, because measurements taken through it look like evidence.
package channel

import (
	"fmt"
	"math"
	"math/rand"
)

// Config describes a channel. The zero value is a perfect wire, which is a
// useful baseline: if a waveform fails on the zero value, the fault is in the
// waveform and no impairment is needed to find it.
type Config struct {
	// SNRdB is the signal-to-noise ratio in decibels. Zero means no noise is
	// added; use a large value such as 60 for "clean but not perfect".
	SNRdB float64
	// NoNoise forces a noiseless channel whatever SNRdB says. SNRdB 0 adds no
	// noise either, so there is no way to ask for exactly 0 dB: use a small
	// non-zero value such as 0.1 (see docs/TESTING.md, The simulated cable).
	NoNoise bool

	// ClockPPM is the difference between the receiver's sample clock and the
	// transmitter's, in parts per million. The sign is stated in samples,
	// because that is what the code does and what can be measured: positive
	// means fewer samples come out than went in, n in and n/(1+ppm/1e6) out,
	// so +1000 turns 48000 samples into 47952 and -1000 into 48048, and
	// everything in the signal reaches the receiver sooner, by its own
	// count, than it was sent. That is a receiver whose converter runs
	// slow against the transmitter's (or a transmitter's that runs fast):
	// a converter that runs fast makes more samples of a second, not fewer.
	// This comment said the opposite until 2026-12-28. It is the sign
	// phy.Sounding.ClockPPM reports. Two USB sound cards' clocks have been
	// measured up to about 1800 ppm apart (docs/SPEC.md §20.1); this said
	// 200 until 2026-12-28. The presets below use 120 to 200.
	ClockPPM float64

	// EVMFloorDB is the distortion floor in decibels, modelling the part of a
	// real audio chain that no amount of transmit power improves: pre- and
	// de-emphasis, deviation limiting, codec nonlinearity. Measured hardware
	// sits around 25-30 dB. Zero disables it.
	//
	// This is the impairment most often left out of a simulator, and leaving
	// it out is what lets a design claim constellations it could never carry.
	EVMFloorDB float64

	// FreqOffsetHz shifts the whole signal, modelling transmitter and receiver
	// oscillators that do not agree. FreqDriftHzPerSec adds a slow ramp.
	//
	// This is a true single-sideband translation: the spectrum moves, and the
	// envelope does not change. It is not amplitude modulation — see FadeHz
	// for that, and read the package comment for why the distinction cost a
	// wrong conclusion once already.
	FreqOffsetHz      float64
	FreqDriftHzPerSec float64

	// FadeHz and FadeDepth model flat amplitude fading — the whole signal
	// rising and falling together, as it does for a moving station or a
	// multipath null drifting through. Depth runs 0 to 1, where 1 reaches
	// silence at the bottom of each cycle.
	//
	// Kept deliberately separate from FreqOffsetHz. Fading and frequency error
	// are different physical things that demand different receiver machinery,
	// and a channel that silently delivers one when asked for the other will
	// pick the wrong winner in a comparison.
	FadeHz    float64
	FadeDepth float64

	// ClipLevel is a hard limiter as a fraction of full scale, applied before
	// the noise. Zero disables it.
	//
	// Without a limiter, peak-to-average ratio is unmeasurable here: the
	// distortion floor is modelled as noise proportional to the instantaneous
	// signal, so a peaky waveform and a flat one of equal power come out
	// equally damaged, and any claim that reducing PAPR helps is unfalsifiable.
	// A real FM transmitter limits deviation, which is precisely a hard clip.
	ClipLevel float64

	// RumbleDB is sub-audible noise the *receiver* adds under the signal, in
	// decibels relative to the signal's own power. Positive means louder than
	// the signal, which is not a typo: measured off a Baofeng handheld through
	// an AIOC, 96.1% of the received power sat below 100 Hz against 0.3% in
	// the profile's own band — some 25 dB of rumble over signal, peaking at
	// -1.7 dBFS while the wanted carriers were down at -54.
	//
	// It matters because it is not modelled by anything else here. The band
	// limit describes what a path does TO a signal; this is what a receiver
	// adds UNDER one, and it costs converter headroom and, far worse, swamps
	// the time-domain acquisition correlation long before the FFT gets a
	// chance to separate it by frequency. A profile whose lowest carrier
	// leaves room for a high-pass shrugs it off; one that does not, cannot.
	//
	// Added after the channel's own noise and before the clock offset, because
	// it belongs to the receiving station's audio chain rather than to the
	// path.
	RumbleDB float64

	// BurstProb is the probability per sample of a noise burst starting;
	// BurstLen is its length in samples and BurstAmp its amplitude relative to
	// full scale. Models ignition noise and switching supplies.
	BurstProb float64
	BurstLen  int
	BurstAmp  float64

	// Gain scales the signal, modelling a receiver whose level is wrong. The
	// zero value means unity.
	Gain float64

	// PassbandTiltDB shapes the channel across the audio band, so that carriers
	// at the edges of the occupied range see less signal than those in the
	// middle. A sound card, a transformer-coupled interface and an FM radio's
	// audio stages all do this — coupling capacitors below, de-emphasis and
	// anti-alias filtering above.
	//
	// The number is the shaping filter's centre gain, not the delivered spread:
	// a smooth bow cannot be flat in the middle and square at the edges, so
	// asking for 12 delivers about 5 dB between the band edges and 1500 Hz,
	// symmetrically. TestTiltAttenuatesTheBandEdges measures and records what
	// each setting actually produces, because the previous attempt at this knob
	// delivered 0.2 dB when asked for 12 and nothing said so.
	//
	// It exists because its absence made the simulator lie in a way that cost
	// real time. Flat noise gives every carrier the same signal-to-noise ratio,
	// so the model reported every mode decoding at 15 dB and 500 ppm while two
	// of them failed on a cable measuring 24.7 dB. Per-carrier MER from that
	// cable spans 21.0 to 28.1 dB — 21.9 at 656 Hz and 21.5 at 2625 Hz against
	// 27.8 in the middle. A mode is only as good as its worst carriers, so a
	// channel that looks adequate on average can be several dB short exactly
	// where a high-order constellation needs it most.
	PassbandTiltDB float64

	// PassbandLowHz and PassbandHighHz are the audio path's usable edges: the
	// frequencies at which it is 3 dB down, at the bottom and at the top. Zero
	// at either end means no limit there, so the zero value is still a wire.
	//
	// This is the difference between the two sockets on the radio, which
	// docs/HARDWARE.md says decides almost everything about how fast a link can
	// run. The microphone and speaker path passes roughly 300-3000 Hz; the data
	// port on the 9600 pin is a tap off the modulator and the discriminator and
	// passes roughly 6 kHz; and some radios' data ports are worse than their own
	// microphone path, which can only be settled by measuring. So: 300 and 3000
	// for a handheld, 0 and 6000 for a good data port, and whatever was measured
	// for a real one. Compose them onto a preset rather than editing it —
	//
	//	cfg := channel.GoodFM
	//	cfg.PassbandLowHz, cfg.PassbandHighHz = 300, 3000
	//
	// PassbandTiltDB is not a substitute and is not made redundant. It is a
	// peaking bow centred at 1000 Hz, symmetric in log frequency, so it takes
	// exactly as much from the 375 Hz carrier as from the 2671 Hz one, and it
	// asymptotes back towards 0 dB: set to 6 it delivers only 1.0 dB more droop
	// at 6 kHz than at 3 kHz. It cannot express "flat to 3 kHz and then
	// falling", which is the one shape that separates the two sockets. Both may
	// be set at once and they compose.
	//
	// They also overlap, at the carriers that decide the rate ladder, so a
	// result taken with both set has to say which of them is doing the work.
	// Recorded in the mode screen of 2026-08-07 and not re-measured since: a
	// microphone path cost the 375 Hz carrier 9.85 dB of MER with no tilt set
	// and 4.95 dB with PassbandTiltDB 6, so with the tilt on, the same path
	// read as half the effect. To measure what a band edge costs, leave the
	// tilt at zero; to model a path that has both, set both and name each
	// one's share by running it alone as well.
	//
	// This matters before the wide profile exists, not only after. Every mode
	// screened so far ran through a channel that passes 2671.875 Hz — the narrow
	// profile's top carrier, and a pilot — completely unattenuated, which no
	// microphone path does. If the top carriers have been flattered, the mode
	// table is optimistic in exactly the place a dense constellation is most
	// fragile. And when the wide 6 kHz profile arrives it has to be screened
	// against this rather than against the cable, because a cable passes 6 kHz
	// happily and a radio does not.
	//
	// The shape is Butterworth — maximally flat below the corner, monotonic
	// above it — six poles above PassbandHighHz and two below PassbandLowHz. The
	// orders differ because the physics differs: the top of a voice path is a
	// designed filter and falls steeply, the bottom is coupling capacitors and
	// falls gently. TestBandLimitDeliversTheShapeItClaims measures the delivered
	// curve and records it, rather than trusting these coefficients, because the
	// first attempt at PassbandTiltDB delivered 0.2 dB when asked for 12 and
	// nothing said so.
	//
	// Two things to know before reading a screening run taken through this.
	//
	// The noise is scaled to the chunk's power *after* the band limit, so
	// removing real signal energy removes noise along with it and the surviving
	// mid-band carriers come out better than SNRdB asked for — 2.9 dB better in
	// the measured case. The honest figure is the gap between carriers, not the
	// absolute; TestBandLimitCostsSignalToNoiseAtTheTop measures both.
	//
	// And a filter disperses as well as attenuates. Measured, a 300-3000 Hz path
	// spreads its group delay by 24 samples across the occupied band, which is
	// more than the narrow profile's 20-sample cyclic prefix, and nearly all of
	// that comes from the lower edge: a second-order high-pass peaks at around
	// 36 samples of delay just above its corner, which is where the 375 Hz pilot
	// sits. Real coupling networks do this and the model should, but it means a
	// screen with PassbandLowHz set is testing inter-symbol interference at the
	// bottom of the band as well as attenuation, and a failure there must not be
	// attributed to the roll-off without checking. The upper edge alone is
	// nearly dispersionless by comparison.
	// TestBandLimitDeliversGroupDelayTooAndSaysHowMuch records the curve.
	PassbandLowHz  float64
	PassbandHighHz float64

	// RxPassbandLowHz and RxPassbandHighHz are the *receiving* radio's audio
	// response, applied after the noise because that is where it sits: the
	// pair above is the transmitter's microphone amplifier, and this pair is
	// the far radio's discriminator output and audio stages.
	//
	// Modelling only one end understates a real link by half, and that error
	// has been paid for twice. The microphone-path profile was adopted after
	// simulation that filtered once, and the same single-ended model then said
	// widening the profile to 3000 Hz was free — on the air, with two
	// handhelds both set to narrow FM, that widening measured worse. A voice
	// path filters on transmit and again on receive, so a carrier near the
	// corner passes through the roll-off twice and its group delay twice.
	//
	// Left at zero the receiver is flat, which is right for a data port and
	// for a cable.
	RxPassbandLowHz  float64
	RxPassbandHighHz float64

	// PhaseNoiseDegRMS is random carrier phase jitter, in degrees RMS, as
	// distinct from the deterministic FreqOffsetHz and FreqDriftHzPerSec.
	//
	// Real oscillators jitter. The effect on a receiver is a constellation
	// that rotates slightly and randomly, and its cost depends entirely on how
	// densely the constellation is packed: BPSK tolerates tens of degrees,
	// QPSK a good many, QAM64 very few. That makes it the one impairment whose
	// signature is a clean *spectral-efficiency ceiling* — everything up to
	// some bits-per-carrier works and everything above it fails — which is
	// exactly what the bench pair shows and what nothing else modelled here
	// reproduces.
	//
	// PhaseNoiseCornerHz sets how fast the jitter wanders. Slow jitter is
	// tracked out by the pilots; fast jitter is not, so the corner matters as
	// much as the depth.
	PhaseNoiseDegRMS   float64
	PhaseNoiseCornerHz float64

	// ExcisionsPerMinute is how often the receiving host's capture chain loses
	// a run of samples outright: the stream simply jumps, with no gap, no
	// click and no level change to mark it. A USB audio buffer that was not
	// collected in time is gone, and what follows is delivered as though it
	// were contiguous.
	//
	// This is not a dropout and must not be confused with one. A dropout
	// leaves silence, which a receiver can see; an excision leaves nothing at
	// all, and every sample after it is early by the excised amount. Every
	// other timing impairment here is smooth by construction -- ClockPPM is a
	// constant ratio, FreqDriftHzPerSec a ramp, PhaseNoiseDegRMS a filtered
	// wander -- so none of them can express a step, and a receiver that tracks
	// timing with any smooth model cannot follow one.
	//
	// Measured, not invented. A 238 s bench capture
	// (debug/ofdm-longframe-undecodable-session.wav) carries 24 data-frame
	// transmissions, of which 5 contain a seamless excision of 240 to 340
	// samples. Read as a uniform rate over the transmitting time that is
	// roughly 5 per minute of audio, and it predicts the 5-in-24 hit rate that
	// was actually observed.
	//
	// It is the impairment whose signature matches the one failure this
	// project could not explain: frames lost at high signal-to-noise,
	// all-or-nothing, and at the SAME rate in every mode. BPSK-1/2 dies as
	// often as QAM16-3/4, which no signal-to-noise phenomenon does and which
	// therefore no amount of stepping down the rate ladder can fix.
	//
	// Applied last, after ClockPPM, because it belongs to the host collecting
	// from the converter rather than to the path or to the converter itself.
	ExcisionsPerMinute float64

	// ExcisionSamples is how many samples one excision removes. The measured
	// range is 240 to 340; a fixed length is enough because the damage is
	// insensitive to it. Sweeping 60, 120, 240, 300 and 340 samples through a
	// burst at 25 dB SNR loses the frame from every position but the last
	// tenth, identically, at every length from 120 up. What matters is that
	// the step happens at all, not how big it is.
	ExcisionSamples int

	// DispersionSamples and DispersionHz model group delay WITHOUT
	// attenuation: the low end of a radio's audio path smearing carriers in
	// time while delivering them at full strength. See dispersion.go for why
	// nothing else here can express that, and for the on-air measurement that
	// made it necessary.
	//
	// DispersionSamples is the extra group delay wanted at DispersionHz,
	// in samples. Compare it against the 20-sample cyclic prefix, which is the
	// only number that matters: inside the prefix, delay spread is absorbed
	// completely and costs nothing; past it, symbols overlap their neighbours
	// and the carrier is destroyed however loud it arrives. The impairment has
	// a cliff, not a slope.
	//
	// DispersionHz is where the delay is aimed — a coupling network's corner.
	// The delivered curve falls monotonically from there to the top of the
	// band, which is a coupling network's shape and not an arbitrary one.
	//
	// Check what was actually delivered with Channel.GroupDelaySamples rather
	// than trusting the request; TestDispersionDeliversTheDelayItClaims
	// records the curve.
	DispersionSamples float64
	DispersionHz      float64

	// Seed makes a run reproducible. A failure that cannot be reproduced
	// cannot be fixed, so every result should carry the seed that produced it.
	Seed int64
}

// Channel applies impairments to a sample stream.
type Channel struct {
	cfg        Config
	rng        *rand.Rand
	sampleRate int
	// rxBand is the receiving radio's audio response; band is the
	// transmitter's. See RxPassbandLowHz.
	rxBand []biquad
	// rumbleLP shapes the sub-audible noise, kept across chunks so it has no
	// per-chunk transient of its own. See applyRumble.
	rumbleLP []biquad

	phase     float64 // carrier offset phase accumulator
	pnState   float64 // phase-noise low-pass state
	tiltX1    float64 // passband shaping filter state, carried across chunks
	tiltX2    float64
	tiltZ1    float64
	tiltZ2    float64
	band      []biquad  // audio-path band limit; each section carries its own state
	disperse  []allPass // all-pass group delay; see dispersion.go
	fadePhase float64
	elapsed   float64 // seconds, for drift
	burstLeft int
	exciseNow int // samples still to be swallowed, carried across chunks

	// One transformer per user, built on first use. They were a single
	// shared field, and with both impairments configured each chunk ran two
	// process calls through it: the history the frequency offset saw on the
	// next chunk was the tail of the phase-noise-rotated signal, not of its
	// own input, so every chunk boundary carried a discontinuity. Latent
	// until something turned both on at once, and it would have looked like
	// an impairment rather than a bug.
	hilbOffset *hilbert
	hilbPhase  *hilbert
	res        resampler // clock-offset read position, carried across chunks
}

// New builds a channel. sampleRate is needed for the frequency-domain
// impairments to mean anything.
func New(cfg Config, sampleRate int) *Channel {
	if cfg.Gain == 0 {
		cfg.Gain = 1
	}
	return &Channel{
		cfg: cfg,
		// Seeded deliberately: a simulated channel has to be reproducible, or
		// a waveform measured today cannot be compared with the same waveform
		// measured tomorrow. Nothing here is protected by unpredictability.
		rng:        rand.New(rand.NewSource(cfg.Seed)), //nolint:gosec // reproducible noise, not a secret
		sampleRate: sampleRate,
		band:       buildBandLimit(cfg, sampleRate),
		disperse:   buildDispersion(cfg, sampleRate),
		rxBand: buildBandLimit(Config{
			PassbandLowHz:  cfg.RxPassbandLowHz,
			PassbandHighHz: cfg.RxPassbandHighHz,
		}, sampleRate),
		rumbleLP: []biquad{
			lowpassSection(60, 0.541, sampleRate),
			lowpassSection(60, 1.307, sampleRate),
		},
	}
}

// Apply passes samples through the channel and returns what a receiver would
// hear. It is stateful across calls, so a stream can be fed in chunks and the
// clock offset, drift and filter state carry across correctly.
//
// A frequency offset delays the output by the Hilbert transformer's group delay
// (see hilbertLen), and the first such samples of a transmission ramp in from
// silence. Both are properties of any real filtered path and of no consequence
// to a receiver that synchronises on a preamble, but they do mean the output is
// not sample-aligned with the input whenever an offset is configured.
//
// A band limit delays it too, and unequally: measured, a 300-3000 Hz path
// spreads the group delay 24 samples across the occupied carriers, most of it
// from the lower edge. A preamble absorbs a common delay but not a spread —
// beyond the cyclic prefix that spread is inter-symbol interference, which is
// the impairment PassbandLowHz mostly delivers.
func (c *Channel) Apply(in []int16) []int16 {
	work := make([]float64, len(in))
	for i, s := range in {
		work[i] = float64(s)
	}

	// Ordered as the signal meets them: the transmitter's own distortion, then
	// the path, then the receiver's level and limiter, then everything the
	// receiver's front end adds, and finally its disagreeing clock.
	if c.cfg.EVMFloorDB > 0 {
		c.applyDistortion(work)
	}
	if c.cfg.FreqOffsetHz != 0 || c.cfg.FreqDriftHzPerSec != 0 {
		c.applyFrequencyOffset(work)
	}
	if c.cfg.PhaseNoiseDegRMS > 0 {
		c.applyPhaseNoise(work)
	}
	if c.cfg.FadeDepth > 0 {
		c.applyFade(work)
	}
	// Both shaping filters go before the noise, because it is the *signal* that
	// the path attenuates. Shaping after the noise would move both together and
	// leave every carrier's signal-to-noise ratio unchanged, which is the very
	// thing they exist to stop being true.
	//
	// They are linear and time-invariant, so their order relative to each other
	// does not change the result; they are next to each other because they are
	// the same kind of thing — the path's frequency response, in two parts.
	if c.cfg.PassbandTiltDB != 0 {
		c.applyTilt(work)
	}
	//
	// Before ClipLevel, deliberately. A real transmitter's audio meets the
	// microphone amplifier's filter and then the deviation limiter, in that
	// order, so band-limiting first is the transmit chain as built. It is not
	// free of consequence: removing the top of the band lowers peak-to-average
	// ratio, so the limiter takes less off what remains than it would from an
	// unfiltered signal. That is also what happens on a radio.
	//
	// Guarded on the filter rather than the config, so a corner outside the
	// representable range is skipped here too instead of half-applied.
	if len(c.band) > 0 {
		c.applyBandLimit(work)
	}
	// With the band limit, and for the same reason: a coupling network is part
	// of the path's frequency response. It is all-pass, so it commutes with
	// the band limit in magnitude and the order between them does not change
	// the result.
	if len(c.disperse) > 0 {
		c.applyDispersion(work)
	}
	if c.cfg.Gain != 1 {
		for i := range work {
			work[i] *= c.cfg.Gain
		}
	}
	if c.cfg.ClipLevel > 0 {
		c.applyClip(work)
	}
	if !c.cfg.NoNoise && c.cfg.SNRdB != 0 {
		c.applyNoise(work)
	}
	// The receiving radio's own audio response, after the noise it added.
	for i := range c.rxBand {
		c.rxBand[i].run(work)
	}
	if c.cfg.RumbleDB != 0 {
		c.applyRumble(work)
	}
	if c.cfg.BurstProb > 0 {
		c.applyBursts(work)
	}
	if c.cfg.ClockPPM != 0 {
		work = c.res.process(work, 1.0+c.cfg.ClockPPM/1e6)
	}
	// Last, and after the clock: the host loses what the converter already
	// delivered. See ExcisionsPerMinute.
	if c.cfg.ExcisionsPerMinute > 0 && c.cfg.ExcisionSamples > 0 {
		work = c.applyExcisions(work)
	}

	out := make([]int16, len(work))
	for i, v := range work {
		out[i] = toInt16(v)
	}
	return out
}

// applyPhaseNoise rotates the signal by a slowly wandering random phase.
//
// The phase is white Gaussian noise through a one-pole low-pass at
// PhaseNoiseCornerHz, which is the standard way to give jitter a bandwidth
// rather than letting it be white — a real oscillator's phase wanders, it does
// not hop independently every sample. The filter is then rescaled so the
// delivered RMS is the number asked for, because a one-pole low-pass
// attenuates its input by a factor that depends on the corner and getting that
// wrong would make the knob quietly weaker than it claims. TestPhaseNoise
// measures the delivered deviation rather than trusting this arithmetic.
func (c *Channel) applyPhaseNoise(x []float64) {
	if c.hilbPhase == nil {
		c.hilbPhase = newHilbert(hilbertLen)
	}
	corner := c.cfg.PhaseNoiseCornerHz
	if corner <= 0 {
		corner = 20 // a few tens of hertz is where sound-card jitter lives
	}
	// One-pole low-pass, and the compensation that keeps the output RMS equal
	// to the requested RMS: a filter with coefficient a has output variance
	// (1-a)/(1+a) times its white input's.
	a := math.Exp(-2 * math.Pi * corner / float64(c.sampleRate))
	gain := math.Sqrt((1 + a) / (1 - a))
	sigma := c.cfg.PhaseNoiseDegRMS * math.Pi / 180

	re, im := c.hilbPhase.process(x)
	for i := range x {
		c.pnState = a*c.pnState + (1-a)*c.rng.NormFloat64()*gain
		th := c.pnState * sigma
		x[i] = re[i]*math.Cos(th) - im[i]*math.Sin(th)
	}
}

// Passband shaping: a peaking biquad centred in the occupied band, so the
// carriers at the edges see PassbandTiltDB less than those in the middle.
const (
	tiltCentreHz = 1000.0 // geometric centre of 375-2671 Hz, so both edges sit equally far out
	tiltQ        = 0.7    // makes the bow about as wide as the occupied band
)

// applyTilt shapes the signal across the *occupied* band.
//
// The first attempt at this was a three-tap FIR, and it was very nearly a
// no-op: a short symmetric FIR varies its response across the whole 0-24 kHz
// Nyquist range, while the carriers live in 375-2671 Hz, hard against DC where
// such a filter is flat. Asking it for 12 dB delivered about 0.2 dB where the
// signal actually is, and the mode screen it fed reported every mode surviving
// — an impairment that appears to be applied and is not is worse than no
// impairment at all, because the result looks like evidence.
//
// A peaking biquad centred in the band does the intended thing: unity at the
// edges of the audio range, +tilt at 1500 Hz, so the difference across the
// occupied carriers is the number asked for. TestTiltAttenuatesTheBandEdges
// measures the delivered shape rather than trusting the coefficients.
func (c *Channel) applyTilt(x []float64) {
	// RBJ audio EQ cookbook, peaking EQ.
	A := math.Pow(10, c.cfg.PassbandTiltDB/40)
	w0 := 2 * math.Pi * tiltCentreHz / float64(c.sampleRate)
	alpha := math.Sin(w0) / (2 * tiltQ)
	cosw := math.Cos(w0)

	b0 := 1 + alpha*A
	b1 := -2 * cosw
	b2 := 1 - alpha*A
	a0 := 1 + alpha/A
	a1 := -2 * cosw
	a2 := 1 - alpha/A

	b0, b1, b2 = b0/a0, b1/a0, b2/a0
	a1, a2 = a1/a0, a2/a0

	x1, x2 := c.tiltX1, c.tiltX2
	y1, y2 := c.tiltZ1, c.tiltZ2
	for i, v := range x {
		y := b0*v + b1*x1 + b2*x2 - a1*y1 - a2*y2
		x2, x1 = x1, v
		y2, y1 = y1, y
		x[i] = y
	}
	c.tiltX1, c.tiltX2 = x1, x2
	c.tiltZ1, c.tiltZ2 = y1, y2
}

// The audio path's own bandwidth: where it stops passing signal at the top, and
// at the bottom.
//
// Steepness is fixed rather than configurable because the knob is meant to name
// a physical thing — which socket on the radio the audio goes through — and one
// number per edge is what a radio's audio response is specified by. The two
// orders differ because the two edges are made of different parts. The top of a
// voice path is a designed filter, several poles of it: an anti-alias stage
// ahead of a codec, a splatter filter ahead of the modulator, the de-emphasis
// network on receive. The bottom is coupling capacitors and whatever high-pass
// keeps voice out of the sub-audible tone band, and falls far more gently.
//
// Six poles is 36 dB per octave, two is 12.
const (
	bandLimitPolesHigh = 6
	bandLimitPolesLow  = 2
)

// biquad is one second-order section in Direct Form I, carrying its own state
// so that chunked delivery equals one-shot delivery. Direct Form I is chosen
// for exactly that: all four state variables are ordinary input and output
// samples, so handing the stream over at a chunk boundary is exact rather than
// nearly exact.
type biquad struct {
	b0, b1, b2, a1, a2 float64
	x1, x2, y1, y2     float64
}

func (s *biquad) run(x []float64) {
	b0, b1, b2, a1, a2 := s.b0, s.b1, s.b2, s.a1, s.a2
	x1, x2, y1, y2 := s.x1, s.x2, s.y1, s.y2
	for i, v := range x {
		y := b0*v + b1*x1 + b2*x2 - a1*y1 - a2*y2
		x2, x1 = x1, v
		y2, y1 = y1, y
		x[i] = y
	}
	s.x1, s.x2, s.y1, s.y2 = x1, x2, y1, y2
}

// butterworthQs returns the pole Q of each section of a Butterworth cascade of
// the given even order. Their product is 1/sqrt(2), which is what puts the
// finished cascade exactly 3 dB down at its corner however many poles it has —
// so the knob keeps meaning "where the path is 3 dB down" if the order is ever
// revisited.
// Even orders only. An odd order would realise order-1 poles here, so the
// cascade would sit about 4.8 dB down at the corner it claims — a filter that
// quietly means something other than it says, which is the failure this
// package has already paid for once. The callers below pass constants; the
// panic is for whoever changes them.
func butterworthQs(order int) []float64 {
	if order < 2 || order%2 != 0 {
		panic(fmt.Sprintf("channel: band limit needs an even pole count, got %d", order))
	}
	qs := make([]float64, 0, order/2)
	for k := 0; k < order/2; k++ {
		theta := math.Pi * float64(2*k+1) / float64(2*order)
		qs = append(qs, 1/(2*math.Cos(theta)))
	}
	return qs
}

// lowpassSection and highpassSection are the RBJ audio EQ cookbook forms. Their
// use of sin and cos of the normalised corner is the bilinear transform's
// frequency prewarping, so the corner lands where it was asked for rather than
// where the transform would otherwise put it; the price is that the skirt is
// slightly steeper than the analogue prototype's near Nyquist, which the
// delivered-response test measures rather than predicts.
func lowpassSection(hz, q float64, rate int) biquad {
	w0 := 2 * math.Pi * hz / float64(rate)
	cosw, alpha := math.Cos(w0), math.Sin(w0)/(2*q)
	num, a0 := (1-cosw)/2, 1+alpha
	return biquad{
		b0: num / a0, b1: 2 * num / a0, b2: num / a0,
		a1: -2 * cosw / a0, a2: (1 - alpha) / a0,
	}
}

func highpassSection(hz, q float64, rate int) biquad {
	w0 := 2 * math.Pi * hz / float64(rate)
	cosw, alpha := math.Cos(w0), math.Sin(w0)/(2*q)
	num, a0 := (1+cosw)/2, 1+alpha
	return biquad{
		b0: num / a0, b1: -2 * num / a0, b2: num / a0,
		a1: -2 * cosw / a0, a2: (1 - alpha) / a0,
	}
}

// buildBandLimit turns the two corner frequencies into a cascade, once, at
// construction. Empty means no band limit.
//
// A corner at or above Nyquist is not a band limit — there is no room above it
// to roll anything off — so it is dropped rather than clamped. Clamping would
// deliver an impairment nobody asked for, and this package's standing rule is
// that an impairment which appears to be applied and is not is worse than none
// at all; the same goes for one that appears not to be applied and is.
// TestBandLimitOutsideNyquistIsNotSilentlyReshaped pins it.
// buildBandLimit returns the cascade, or nothing when no edge is configured.
//
// An inverted passband is refused rather than built. Low above High is not a
// narrower channel, it is silence — measured, -41.7 dB at 375 Hz and -60.8 at
// 1000 — and a screen run that way produces a table of zeroes that reads like
// a waveform result.
func buildBandLimit(cfg Config, rate int) []biquad {
	if lo, hi := cfg.PassbandLowHz, cfg.PassbandHighHz; lo > 0 && hi > 0 && lo >= hi {
		panic(fmt.Sprintf("channel: passband %g..%g Hz is inverted; "+
			"that is not a channel, it is silence", lo, hi))
	}
	nyquist := float64(rate) / 2
	var secs []biquad
	if hz := cfg.PassbandHighHz; hz > 0 && hz < nyquist {
		for _, q := range butterworthQs(bandLimitPolesHigh) {
			secs = append(secs, lowpassSection(hz, q, rate))
		}
	}
	if hz := cfg.PassbandLowHz; hz > 0 && hz < nyquist {
		for _, q := range butterworthQs(bandLimitPolesLow) {
			secs = append(secs, highpassSection(hz, q, rate))
		}
	}
	return secs
}

func (c *Channel) applyBandLimit(x []float64) {
	for i := range c.band {
		c.band[i].run(x)
	}
}

// applyNoise adds white Gaussian noise scaled to the requested SNR, measured
// against the signal power in this chunk.
func (c *Channel) applyNoise(x []float64) {
	var power float64
	for _, v := range x {
		power += v * v
	}
	if len(x) == 0 || power == 0 {
		return
	}
	power /= float64(len(x))
	noisePower := power / math.Pow(10, c.cfg.SNRdB/10)
	sigma := math.Sqrt(noisePower)
	for i := range x {
		x[i] += c.rng.NormFloat64() * sigma
	}
}

// applyRumble adds low-frequency noise under the signal. See RumbleDB.
//
// Two poles of low-pass at 60 Hz, which is where the measured energy sat: an
// octave below the gentlest corner any profile could high-pass at, so a
// receiver with room to filter removes essentially all of it and one without
// room keeps essentially all of it. That difference is the point.
func (c *Channel) applyRumble(x []float64) {
	var power float64
	for _, v := range x {
		power += v * v
	}
	if len(x) == 0 || power == 0 {
		return
	}
	power /= float64(len(x))
	want := power * math.Pow(10, c.cfg.RumbleDB/10)

	// White noise, then shaped down to the sub-audible.
	raw := make([]float64, len(x))
	for i := range raw {
		raw[i] = c.rng.NormFloat64()
	}
	// c.rumbleLP is built once and carries its state between chunks. Building
	// it here instead reset it ten times a second, and every reset was a step
	// discontinuity — a broadband click, with energy right across the band it
	// was supposed to keep out. That made 6 dB of "sub-audible" rumble enough
	// to stop every profile decoding, against 25 dB survived on the air, and
	// the error looked exactly like a receiver too fragile to filter.
	for i := range c.rumbleLP {
		c.rumbleLP[i].run(raw)
	}
	var got float64
	for _, v := range raw {
		got += v * v
	}
	if got == 0 {
		return
	}
	scale := math.Sqrt(want / (got / float64(len(raw))))
	for i := range x {
		x[i] += raw[i] * scale
	}

	// Then fit the sum back inside the converter, which is what the operator's
	// level control does and what makes this impairment expensive: the rumble
	// takes headroom, and the wanted signal shrinks by however much it took.
	// Skipping this step models something that cannot happen — a sum past full
	// scale — and the hard clip that follows destroys the signal nonlinearly,
	// so no amount of filtering afterwards recovers it. Measured on the air the
	// sum sat at -1.7 dBFS, just inside.
	var pk float64
	for _, v := range x {
		if a := math.Abs(v); a > pk {
			pk = a
		}
	}
	// Full scale here is 32767, as everywhere else in this file — ClipLevel and
	// BurstAmp are both fractions of it. Writing this as a bare 0.82 scaled the
	// signal down by thirty thousand and produced digital silence, which the
	// decode tests reported as "rumble defeats every profile at 6 dB".
	const headroom = 0.82 * 32767 // about -1.7 dBFS
	if pk > headroom {
		k := headroom / pk
		for i := range x {
			x[i] *= k
		}
	}
}

// applyDistortion imposes a floor on achievable error-vector magnitude.
//
// Modelled as additive noise proportional to the *instantaneous* signal rather
// than a fixed level: that is what makes it a floor. Raising transmit power
// raises the distortion with it, so the ratio never improves — which is exactly
// the behaviour of a saturating audio chain and exactly the trap a
// noise-only simulator hides.
func (c *Channel) applyDistortion(x []float64) {
	scale := math.Pow(10, -c.cfg.EVMFloorDB/20)
	for i := range x {
		x[i] += c.rng.NormFloat64() * math.Abs(x[i]) * scale
	}
}

// applyFrequencyOffset translates the spectrum, moving energy from f to f+off
// and nowhere else.
//
// Multiplying a real signal by cos(2*pi*off*t) will not do this. That produces
// both sidebands, f+off and f-off, whose sum is the original signal amplitude-
// modulated at the offset — an impairment so much more destructive than a
// frequency error that it once inverted the result of a waveform comparison.
//
// The signal is therefore taken to its analytic form first, where negative
// frequencies do not exist, rotated there, and returned to the real axis:
//
//	Re{ (x + j*H{x}) * e^(j*theta) } = x*cos(theta) - H{x}*sin(theta)
func (c *Channel) applyFrequencyOffset(x []float64) {
	if c.hilbOffset == nil {
		c.hilbOffset = newHilbert(hilbertLen)
	}
	re, im := c.hilbOffset.process(x)
	dt := 1.0 / float64(c.sampleRate)
	for i := range x {
		f := c.cfg.FreqOffsetHz + c.cfg.FreqDriftHzPerSec*c.elapsed
		c.phase += 2 * math.Pi * f * dt
		if c.phase > math.Pi {
			c.phase -= 2 * math.Pi
		} else if c.phase < -math.Pi {
			c.phase += 2 * math.Pi
		}
		x[i] = re[i]*math.Cos(c.phase) - im[i]*math.Sin(c.phase)
		c.elapsed += dt
	}
}

// applyFade scales the whole signal up and down together — the impairment the
// broken frequency offset used to deliver by accident, now available on
// purpose and under its own name.
func (c *Channel) applyFade(x []float64) {
	depth := math.Min(c.cfg.FadeDepth, 1)
	step := 2 * math.Pi * c.cfg.FadeHz / float64(c.sampleRate)
	for i := range x {
		// Envelope runs from 1 down to 1-depth and back.
		x[i] *= 1 - depth*(1-math.Cos(c.fadePhase))/2
		c.fadePhase += step
		if c.fadePhase > 2*math.Pi {
			c.fadePhase -= 2 * math.Pi
		}
	}
}

// applyClip is the transmitter's deviation limiter: everything above the limit
// is flattened, which costs a peaky waveform more than a flat one of the same
// average power. That asymmetry is the entire reason peak-to-average ratio is
// worth designing for, and without this it cannot be measured here at all.
func (c *Channel) applyClip(x []float64) {
	lim := c.cfg.ClipLevel * 32767
	for i := range x {
		if x[i] > lim {
			x[i] = lim
		} else if x[i] < -lim {
			x[i] = -lim
		}
	}
}

func (c *Channel) applyBursts(x []float64) {
	amp := c.cfg.BurstAmp * 32767
	for i := range x {
		if c.burstLeft > 0 {
			x[i] += c.rng.NormFloat64() * amp
			c.burstLeft--
			continue
		}
		if c.rng.Float64() < c.cfg.BurstProb {
			c.burstLeft = c.cfg.BurstLen
		}
	}
}

// resampler models a receiver whose sample clock differs from the
// transmitter's, by reading the incoming stream at a rate other than one
// sample per sample: step input samples for each one put out, so a step
// above 1 puts out fewer samples than came in.
//
// Linear interpolation is deliberate: it is not the most accurate resampler,
// but the error it introduces is small next to the impairments being modelled,
// and a waveform that cannot tolerate it would not tolerate a real sound card
// either.
type resampler struct {
	prev  float64 // last sample of the previous chunk
	pos   float64 // read position, where 0 is prev and 1 is x[0]
	begun bool
}

func (r *resampler) process(x []float64, step float64) []float64 {
	if len(x) == 0 {
		return nil
	}
	if !r.begun {
		// Index 0 of the notional buffer is the previous chunk's last sample,
		// which on the first call does not exist; start at the first real one.
		r.prev, r.pos, r.begun = x[0], 1, true
	}
	at := func(i int) float64 {
		if i <= 0 {
			return r.prev
		}
		return x[i-1]
	}
	n := len(x) // the highest index the notional buffer can interpolate to
	var out []float64
	for r.pos < float64(n) {
		i := int(math.Floor(r.pos))
		frac := r.pos - float64(i)
		out = append(out, at(i)*(1-frac)+at(i+1)*frac)
		r.pos += step
	}
	// Re-base: what was index n becomes index 0 of the next chunk's buffer.
	//
	// Keeping the remainder is the whole point. The previous version subtracted
	// the chunk length and then clamped a negative result to zero, which threw
	// away most of a sample every call — around 400 ppm of unintended slip at
	// 2400-sample chunks, on top of whatever the caller had configured, and
	// invisible because it looked like the clock error that was asked for.
	r.prev = x[n-1]
	r.pos -= float64(n)
	return out
}

// hilbertLen is the length of the Hilbert transformer, and so also twice its
// group delay. A Type III FIR of this kind has no response at DC or Nyquist and
// needs a transition band at each end; 511 taps at 48 kHz put that transition
// below about 350 Hz, which clears the whole voice-band passband any of these
// waveforms occupy. The cost is a 255-sample delay, about 5 ms.
const hilbertLen = 511

// hilbert produces the imaginary half of the analytic signal, plus the real
// half delayed to match it.
type hilbert struct {
	taps    []float64
	nonzero []int     // half the taps of an ideal Hilbert transformer are zero
	hist    []float64 // the previous chunk's tail, so chunked equals one-shot
	delay   int
}

func newHilbert(n int) *hilbert {
	h := &hilbert{taps: make([]float64, n), hist: make([]float64, n-1), delay: (n - 1) / 2}
	for k := range h.taps {
		m := k - h.delay
		if m%2 == 0 { // includes the centre tap
			continue
		}
		// Ideal impulse response 2/(pi*m), Hamming-windowed to keep the
		// passband ripple small enough not to masquerade as an impairment.
		window := 0.54 - 0.46*math.Cos(2*math.Pi*float64(k)/float64(n-1))
		h.taps[k] = 2 / (math.Pi * float64(m)) * window
		h.nonzero = append(h.nonzero, k)
	}
	return h
}

// process returns the input delayed by the group delay, and its Hilbert
// transform, the two aligned with each other.
func (h *hilbert) process(x []float64) (re, im []float64) {
	buf := make([]float64, 0, len(h.hist)+len(x))
	buf = append(buf, h.hist...)
	buf = append(buf, x...)
	re = make([]float64, len(x))
	im = make([]float64, len(x))
	base := len(h.hist)
	for j := range x {
		n := base + j
		re[j] = buf[n-h.delay]
		var acc float64
		for _, k := range h.nonzero {
			acc += h.taps[k] * buf[n-k]
		}
		im[j] = acc
	}
	copy(h.hist, buf[len(buf)-len(h.hist):])
	return re, im
}

func toInt16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}

// Preset channels, named for what they represent rather than their parameters,
// so a test reads as a claim about the world.
//
// These were re-checked after the frequency-offset fix. Numbers measured
// through the earlier version are not comparable with numbers measured now:
// the offsets below used to impose a full-depth fade as well, so every preset
// carrying one was harsher than its name promised, and harsher specifically
// towards multi-carrier waveforms.
var (
	// Perfect is a wire with nothing wrong with it. A waveform that fails here
	// has a bug, not a performance limit.
	Perfect = Config{NoNoise: true}

	// Cable is two stations joined by an audio cable — the bench setup. Nearly
	// clean, but the sound cards still disagree about time.
	Cable = Config{SNRdB: 45, ClockPPM: 120, EVMFloorDB: 40, Seed: 1}

	// GoodFM is a strong, fully quieting FM signal. Note the distortion floor
	// rather than the noise is what limits it — which is the central fact about
	// this channel and the reason the constellation ceiling is what it is.
	GoodFM = Config{SNRdB: 35, ClockPPM: 150, EVMFloorDB: 28, FreqOffsetHz: 3,
		ClipLevel: 0.95, Seed: 2}

	// MarginalFM is a workable but unimpressive path: the signal is up, but not
	// by much, and the radio is slightly off frequency.
	MarginalFM = Config{SNRdB: 15, ClockPPM: 180, EVMFloorDB: 26, FreqOffsetHz: 12,
		FreqDriftHzPerSec: 0.5, ClipLevel: 0.9, Seed: 3}

	// NoisyFM is near the edge of usable, with ignition-style bursts and enough
	// flutter to matter. The fade is explicit here rather than smuggled in by a
	// broken frequency offset, and at 2 Hz it models a station on the move.
	NoisyFM = Config{SNRdB: 8, ClockPPM: 200, EVMFloorDB: 25, FreqOffsetHz: 20,
		FadeHz: 2, FadeDepth: 0.5, ClipLevel: 0.85,
		BurstProb: 1e-5, BurstLen: 240, BurstAmp: 0.3, Seed: 4}

	// Hopeless should not decode. A waveform that claims frames here is
	// reporting false positives, which is worse than reporting nothing.
	Hopeless = Config{SNRdB: -12, ClockPPM: 200, EVMFloorDB: 20, Seed: 5}

	// NarrowFM is two ordinary handhelds on a 12.5 kHz channel: a microphone
	// path at each end, and the tighter audio response narrow-channel FM
	// brings with it.
	//
	// It is the configuration most of Region 1 will actually run, because
	// 12.5 kHz channels are what the 2 m band plan is built on, and it is the
	// harshest of these presets for a reason that only shows up when both ends
	// are modelled: a carrier near 2.7 kHz meets the roll-off on transmit and
	// again on receive. Single-ended simulation said carriers out to 3000 Hz
	// were free here and an on-air trial disagreed.
	NarrowFM = Config{
		SNRdB: 22, ClockPPM: 150, EVMFloorDB: 26, FreqOffsetHz: 5,
		ClipLevel:     0.9,
		PassbandLowHz: 300, PassbandHighHz: 2800,
		RxPassbandLowHz: 300, RxPassbandHighHz: 2800,
		Seed: 7,
	}

	// HandheldMic is a strong FM signal arriving through a handheld's speaker
	// and microphone jacks — an AIOC or a Digirig on an HT, which is what most
	// operators will actually have.
	//
	// It exists because every other preset above is effectively a data port:
	// none of them sets a passband at all, so none reproduces the one property
	// that decides whether a waveform works on the commonest hardware there is.
	// A microphone path is coupling capacitors at the bottom and a voice filter
	// at the top, and the bottom is what matters — a second-order high-pass
	// peaks near 36 samples of group delay just above its corner, and a
	// 300-3000 Hz path spreads 24 samples across the occupied band against the
	// narrow profile's 20-sample cyclic prefix. Dispersion past the prefix is
	// inter-symbol interference, and no amount of signal fixes it.
	//
	// The signal is deliberately strong, because the point is that this channel
	// defeats a profile by its shape rather than by its noise. That is what was
	// measured over the air in August 2026: two handhelds, two AIOCs, BPSK-1/2,
	// narrow decoded 0 frames of 4 and the mic profile decoded 4, with the
	// bottom carriers arriving 10 dB *hotter* than mid-band.
	HandheldMic = Config{
		SNRdB: 25, ClockPPM: 150, EVMFloorDB: 28, FreqOffsetHz: 3,
		ClipLevel: 0.95, PassbandLowHz: 300, PassbandHighHz: 3000, Seed: 6,
	}
)
