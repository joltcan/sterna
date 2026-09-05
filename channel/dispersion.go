package channel

import (
	"math"
)

// Group delay without attenuation.
//
// # Why this had to exist
//
// Every filter in this package is minimum-phase — Butterworth sections, built
// by buildBandLimit — and in a minimum-phase filter delay and attenuation are
// two views of one thing. Ask for dispersion and you get roll-off with it.
// That made one real channel inexpressible, and it happened to be the one
// limiting an actual link.
//
// The modem's own path diagnosis separates the two cases and names them
// differently, because the operator's remedy differs:
//
//	quiet and unusable  -> ROLLOFF     (the path is losing those carriers)
//	LOUD and unusable   -> GROUPDELAY  (the path is smearing them)
//
// Measured on the air, two radios: the two lowest carriers of the anyradio
// profile arrived at +2.5 and +2.4 dB relative to mid-band — *hotter* than the
// middle of the band — and carried nothing at all, at -9.1 and -6.4 dB MER.
// The receiver called it GROUPDELAY and was right.
//
// Simulating the same profile through PassbandLowHz = 1000 reproduces the MER
// shape almost exactly (-10.9 and -9.2 dB relative) and gets the level wrong
// in the one way that matters: those carriers come out *quieter*, because a
// high-pass cannot do otherwise. The simulator was modelling roll-off and
// calling it dispersion, and a receiver screened against it was never tested
// on the channel it actually meets.
//
// # What this models
//
// A cascade of first-order all-pass sections. Each has unit magnitude at every
// frequency — carriers arrive at full strength — and a group delay that falls
// monotonically from the bottom of the band to the top:
//
//	H(z) = (a + z^-1) / (1 + a z^-1),  a = -k
//	tau(w) = (1 - k^2) / (1 - 2k cos w + k^2)   samples
//
// That shape is a coupling network's, which is the thing being modelled: the
// capacitors and transformer at the bottom of a radio's audio path delay low
// frequencies and leave the middle of the band alone. It is deliberately NOT a
// resonant bump at a chosen frequency; real coupling dispersion is monotonic,
// and a knob that can put the delay anywhere invites fitting the model to the
// answer.
//
// # Why it matters at all
//
// The cyclic prefix is 20 samples. Delay spread inside it is absorbed
// completely and costs nothing; past it, symbols overlap their neighbours and
// the carrier is destroyed however loud it arrives. So this is an impairment
// with a cliff rather than a slope, and a channel that cannot cross the cliff
// cannot screen a waveform against it.
type allPass struct {
	a          float64
	x1, y1     float64
	haveSample bool
}

func (s *allPass) run(x []float64) {
	a := s.a
	x1, y1 := s.x1, s.y1
	for i, v := range x {
		// y[n] = a*x[n] + x[n-1] - a*y[n-1]
		y := a*v + x1 - a*y1
		x1, y1 = v, y
		x[i] = y
	}
	s.x1, s.y1 = x1, y1
	s.haveSample = true
}

// maxDelayK returns the section coefficient that puts the most group delay at
// hz, and the delay it achieves there.
//
// A first-order all-pass has its delay peak at DC, so pushing k towards 1
// raises the peak and narrows it at the same time: k = 0.9 gives 19 samples at
// DC and 7.2 at 1031 Hz, while k = 0.95 gives 39 at DC and only 4.9 at 1031.
// More is not better, and the coefficient has to be solved for rather than
// guessed. Differentiating tau(w) with respect to k and setting it to zero
// gives k = (1 - sin w) / cos w.
func maxDelayK(hz float64, sampleRate int) (k, delay float64) {
	w := 2 * math.Pi * hz / float64(sampleRate)
	if w <= 0 || w >= math.Pi {
		return 0, 0
	}
	k = (1 - math.Sin(w)) / math.Cos(w)
	return k, allPassDelay(k, w)
}

// allPassDelay is the group delay of one section at w radians per sample.
func allPassDelay(k, w float64) float64 {
	den := 1 - 2*k*math.Cos(w) + k*k
	if den <= 0 {
		return 0
	}
	return (1 - k*k) / den
}

// buildDispersion returns the all-pass cascade for a config, or nil.
//
// The knob is expressed as the delay wanted at DispersionHz, and the number of
// sections is solved for, because one section cannot deliver more than about
// 7.4 samples at 1031 Hz however it is tuned — well inside a 20-sample cyclic
// prefix, which is to say harmless. Getting past the prefix takes a cascade,
// and making the caller discover that by trying coefficients is how a knob
// ends up quietly meaning something other than what it says.
func buildDispersion(cfg Config, sampleRate int) []allPass {
	if cfg.DispersionSamples <= 0 || cfg.DispersionHz <= 0 {
		return nil
	}
	k, per := maxDelayK(cfg.DispersionHz, sampleRate)
	if per <= 0 {
		return nil
	}
	n := int(math.Ceil(cfg.DispersionSamples / per))
	if n < 1 {
		n = 1
	}
	// A ceiling, not a budget. Fifty sections at 1031 Hz is roughly 370
	// samples of delay — eighteen cyclic prefixes, far past any real audio
	// path — and past that the cascade is modelling nothing and only costs
	// time.
	if n > 50 {
		n = 50
	}
	out := make([]allPass, n)
	for i := range out {
		out[i].a = -k
	}
	return out
}

// applyDispersion runs the cascade. It is placed with the transmit band limit,
// because a coupling network is part of the path's frequency response and not
// something the receiver adds.
func (c *Channel) applyDispersion(x []float64) {
	for i := range c.disperse {
		c.disperse[i].run(x)
	}
}

// GroupDelaySamples reports the delay this configuration puts at hz, so a test
// or a caller can check what it actually asked for rather than trusting the
// arithmetic above. Zero when no dispersion is configured.
//
// Exported because the lesson that produced it is in PassbandTiltDB's comment:
// the first attempt at that knob delivered 0.2 dB when asked for 12, and
// nothing said so.
func (c *Channel) GroupDelaySamples(hz float64) float64 {
	if len(c.disperse) == 0 {
		return 0
	}
	w := 2 * math.Pi * hz / float64(c.sampleRate)
	if w <= 0 || w >= math.Pi {
		return 0
	}
	total := 0.0
	for i := range c.disperse {
		total += allPassDelay(-c.disperse[i].a, w)
	}
	return total
}
