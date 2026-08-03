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
//   - burst noise, since ignition and switching supplies do not politely
//     spread their energy
package channel

import (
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
	// NoNoise forces a noiseless channel even when SNRdB is zero-valued,
	// distinguishing "0 dB SNR" from "unset".
	NoNoise bool

	// ClockPPM is the receiver's sample-clock error relative to the
	// transmitter, in parts per million. Positive means the receiver's clock
	// runs fast, so it consumes the signal quicker than it arrived. Two
	// independent USB sound cards were measured up to 200 ppm apart, so a
	// waveform must tolerate at least that.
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
	FreqOffsetHz      float64
	FreqDriftHzPerSec float64

	// BurstProb is the probability per sample of a noise burst starting;
	// BurstLen is its length in samples and BurstAmp its amplitude relative to
	// full scale. Models ignition noise and switching supplies.
	BurstProb float64
	BurstLen  int
	BurstAmp  float64

	// Gain scales the signal, modelling a receiver whose level is wrong. The
	// zero value means unity.
	Gain float64

	// Seed makes a run reproducible. A failure that cannot be reproduced
	// cannot be fixed, so every result should carry the seed that produced it.
	Seed int64
}

// Channel applies impairments to a sample stream.
type Channel struct {
	cfg        Config
	rng        *rand.Rand
	sampleRate int

	phase      float64 // carrier offset phase accumulator
	elapsed    float64 // seconds, for drift
	burstLeft  int
	resampleAt float64 // fractional read position for clock offset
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
	}
}

// Apply passes samples through the channel and returns what a receiver would
// hear. It is stateful across calls, so a stream can be fed in chunks and the
// clock offset and drift accumulate correctly.
func (c *Channel) Apply(in []int16) []int16 {
	work := make([]float64, len(in))
	for i, s := range in {
		work[i] = float64(s)
	}

	if c.cfg.EVMFloorDB > 0 {
		c.applyDistortion(work)
	}
	if c.cfg.FreqOffsetHz != 0 || c.cfg.FreqDriftHzPerSec != 0 {
		c.applyFrequencyOffset(work)
	}
	if c.cfg.Gain != 1 {
		for i := range work {
			work[i] *= c.cfg.Gain
		}
	}
	if !c.cfg.NoNoise && c.cfg.SNRdB != 0 {
		c.applyNoise(work)
	}
	if c.cfg.BurstProb > 0 {
		c.applyBursts(work)
	}
	if c.cfg.ClockPPM != 0 {
		work = c.applyClockOffset(work)
	}

	out := make([]int16, len(work))
	for i, v := range work {
		out[i] = clip(v)
	}
	return out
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

func (c *Channel) applyFrequencyOffset(x []float64) {
	dt := 1.0 / float64(c.sampleRate)
	for i := range x {
		f := c.cfg.FreqOffsetHz + c.cfg.FreqDriftHzPerSec*c.elapsed
		c.phase += 2 * math.Pi * f * dt
		if c.phase > 2*math.Pi {
			c.phase -= 2 * math.Pi
		}
		// A real-valued mixer: adequate for a modem whose passband sits well
		// away from zero, which every audio-band waveform's does.
		x[i] *= math.Cos(c.phase)
		x[i] *= 2 // compensate the average halving from the real mixer
		c.elapsed += dt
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

// applyClockOffset resamples to model a receiver whose sample clock differs
// from the transmitter's.
//
// Linear interpolation is deliberate: it is not the most accurate resampler,
// but the error it introduces is small next to the impairments being modelled,
// and a waveform that cannot tolerate it would not tolerate a real sound card
// either.
func (c *Channel) applyClockOffset(x []float64) []float64 {
	step := 1.0 + c.cfg.ClockPPM/1e6
	var out []float64
	for c.resampleAt < float64(len(x)-1) {
		i := int(c.resampleAt)
		frac := c.resampleAt - float64(i)
		out = append(out, x[i]*(1-frac)+x[i+1]*frac)
		c.resampleAt += step
	}
	// Carry the fractional remainder into the next chunk so the offset
	// accumulates across a whole transmission rather than resetting.
	c.resampleAt -= float64(len(x))
	if c.resampleAt < 0 {
		c.resampleAt = 0
	}
	return out
}

func clip(v float64) int16 {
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
	GoodFM = Config{SNRdB: 35, ClockPPM: 150, EVMFloorDB: 28, FreqOffsetHz: 3, Seed: 2}

	// MarginalFM is a workable but unimpressive path: the signal is up, but not
	// by much, and the radio is slightly off frequency.
	MarginalFM = Config{SNRdB: 15, ClockPPM: 180, EVMFloorDB: 26, FreqOffsetHz: 12,
		FreqDriftHzPerSec: 0.5, Seed: 3}

	// NoisyFM is near the edge of usable, with ignition-style bursts.
	NoisyFM = Config{SNRdB: 8, ClockPPM: 200, EVMFloorDB: 25, FreqOffsetHz: 20,
		BurstProb: 1e-5, BurstLen: 240, BurstAmp: 0.3, Seed: 4}

	// Hopeless should not decode. A waveform that claims frames here is
	// reporting false positives, which is worse than reporting nothing.
	Hopeless = Config{SNRdB: -12, ClockPPM: 200, EVMFloorDB: 20, Seed: 5}
)
