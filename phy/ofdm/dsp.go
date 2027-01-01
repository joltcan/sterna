package ofdm

import (
	"math"
	"math/cmplx"
	"sort"
)

// ---- radix-2 FFT ----

type fftPlan struct {
	n    int
	rev  []int
	tw   []complex128 // twiddles per stage, flattened
	twIn []complex128
}

func newFFT(n int) *fftPlan {
	p := &fftPlan{n: n}
	p.rev = make([]int, n)
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := 0; i < n; i++ {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		p.rev[i] = r
	}
	p.tw = make([]complex128, n/2)
	p.twIn = make([]complex128, n/2)
	for i := 0; i < n/2; i++ {
		a := -2 * math.Pi * float64(i) / float64(n)
		p.tw[i] = cmplx.Exp(complex(0, a))
		p.twIn[i] = cmplx.Exp(complex(0, -a))
	}
	return p
}

func (p *fftPlan) run(x []complex128, inverse bool) {
	n := p.n
	for i := 0; i < n; i++ {
		j := p.rev[i]
		if j > i {
			x[i], x[j] = x[j], x[i]
		}
	}
	tw := p.tw
	if inverse {
		tw = p.twIn
	}
	for size := 2; size <= n; size <<= 1 {
		half := size / 2
		step := n / size
		for i := 0; i < n; i += size {
			k := 0
			for j := i; j < i+half; j++ {
				a := x[j]
				b := x[j+half] * tw[k]
				x[j] = a + b
				x[j+half] = a - b
				k += step
			}
		}
	}
	if inverse {
		s := complex(1/float64(n), 0)
		for i := range x {
			x[i] *= s
		}
	}
}

// ---- Theil-Sen ----
//
// Reimplemented from the technique in aicodix's theil_sen.hh: the median of
// all pairwise slopes, then the median intercept. Used here for two jobs, both
// of which are "fit a line to phases that a burst or a deep fade may have
// wrecked": the per-symbol phase ramp across pilot carriers (which is the
// sample-timing error) and the growth of that ramp across symbols (which is
// the sample-clock offset in ppm). An ordinary least-squares fit lets one
// destroyed pilot drag the answer; the median of pairwise slopes does not.
func theilSen(x, y []float64) (slope, intercept float64) {
	n := len(x)
	if n < 2 {
		return 0, 0
	}
	slopes := make([]float64, 0, n*(n-1)/2)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if x[j] != x[i] {
				slopes = append(slopes, (y[j]-y[i])/(x[j]-x[i]))
			}
		}
	}
	if len(slopes) == 0 {
		return 0, 0
	}
	sort.Float64s(slopes)
	slope = slopes[len(slopes)/2]
	ints := make([]float64, n)
	for i := range x {
		ints[i] = y[i] - slope*x[i]
	}
	sort.Float64s(ints)
	intercept = ints[len(ints)/2]
	return
}

func unwrap(p []float64) {
	for i := 1; i < len(p); i++ {
		for p[i]-p[i-1] > math.Pi {
			p[i] -= 2 * math.Pi
		}
		for p[i]-p[i-1] < -math.Pi {
			p[i] += 2 * math.Pi
		}
	}
}

// A Hilbert transformer, for taking the received signal to its analytic form.
//
// The channel simulator has one too, and this is deliberately a separate copy
// rather than a shared dependency: a waveform that imports the simulator would
// make every station carry the test harness, and would invite the two to drift
// into agreeing with each other rather than with the physics. They are both
// small, and being able to change one without the other is the point.
//
// hilbertLen is the tap count and so twice the group delay. A Type III FIR has
// no response at DC or Nyquist and needs a transition band at each end; 511
// taps at 48 kHz put that below about 350 Hz, clearing the occupied band.
const hilbertLen = 511

type hilbert struct {
	taps    []float64
	nonzero []int     // half an ideal Hilbert transformer's taps are zero
	hist    []float64 // previous chunk's tail, so chunked equals one-shot
	delay   int
}

func newHilbert(n int) *hilbert {
	h := &hilbert{taps: make([]float64, n), hist: make([]float64, n-1), delay: (n - 1) / 2}
	for k := range h.taps {
		m := k - h.delay
		if m%2 == 0 { // includes the centre tap
			continue
		}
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

// A high-pass on the way in, below the lowest carrier.
//
// Some radios deliver enormous sub-audible energy. Measured off a Baofeng
// handheld through an AIOC: 96.1% of the received power sat below 100 Hz,
// peaking at -1.7 dBFS while the profile's own band held 0.3% of it. Nothing
// in the band was wrong — the converter's headroom was simply being spent on
// rumble, and acquisition is a time-domain correlation, so a component that
// large swamps the sync peak long before the FFT gets a chance to separate it.
//
// Filtering the same recording at 300 Hz took it from 1 frame decoded to 4 of
// 4. This is not the channel simulator's band limit under another name: that
// one models what a radio does TO a signal, and this undoes what a radio adds
// UNDER it.
//
// The corner sits at half the lowest carrier, so it is well clear of anything
// the profile uses while still removing the rumble: 515 Hz for anyradio, 187
// for dataport. Two poles is enough — the offending energy is an octave or
// more below the corner, where even a gentle slope has taken it out.
// HighpassCornerFor picks the corner, or zero for profiles that must not have
// one at all.
//
// This is the catch, and it is the same physics the mic path taught us: a
// two-pole high-pass has its own group delay, peaking near the corner at about
// Q/(pi*fc) — some 22 samples at 500 Hz against a cyclic prefix of 20. Put the
// corner far enough below a profile's lowest carrier and that peak lands
// harmlessly below the band; put it close and the filter disperses the very
// carriers it was meant to protect, which is precisely the fault it is here to
// undo.
//
// So it is applied only where there is room. anyradio starts at 1031 Hz, so a
// 500 Hz corner sits an octave below its lowest carrier and the delay has
// fallen away by the time the band starts. dataport starts at 375 Hz and has
// no such room: any corner steep enough to remove sub-audible rumble would
// smear its bottom carriers, so it gets nothing and keeps its low end intact.
// Four decoder tests failed on exactly that before this function existed.
//
// One more reason the default profile is the one that starts high up.
func HighpassCornerFor(p *Profile) float64 {
	lo, _, _ := p.Carriers()
	lowest := float64(lo) * sampleRate / fftN
	if lowest < 1000 {
		return 0
	}
	return lowest / 2
}

// ReceiveFilter conditions captured audio the way this profile's demodulator
// does. Exported so a level meter can measure what the modem actually sees
// rather than what the converter received — the two differed by 33 dB on a
// handheld whose audio was almost entirely sub-audible rumble, and a meter
// reporting the converter's figure called that a healthy signal.
type ReceiveFilter = highpass

// NewReceiveFilter returns the conditioning for a profile, or one that passes
// samples through unchanged where a filter would do more harm than good.
func NewReceiveFilter(p *Profile) *ReceiveFilter { return newHighpass(HighpassCornerFor(p)) } //nolint:revive // ReceiveFilter is the exported name of this type

// Step filters one sample.
func (h *highpass) Step(x float64) float64 { return h.step(x) }

type highpass struct{ b0, b1, b2, a1, a2, x1, x2, y1, y2 float64 }

func newHighpass(cornerHz float64) *highpass {
	if cornerHz <= 0 {
		return nil // no filtering; step passes samples through
	}
	// Butterworth biquad, Q = 1/sqrt(2), by the bilinear transform.
	w := 2 * math.Pi * cornerHz / sampleRate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / math.Sqrt2
	a0 := 1 + alpha
	return &highpass{
		b0: (1 + cw) / 2 / a0,
		b1: -(1 + cw) / a0,
		b2: (1 + cw) / 2 / a0,
		a1: -2 * cw / a0,
		a2: (1 - alpha) / a0,
	}
}

func (h *highpass) step(x float64) float64 {
	if h == nil {
		return x
	}
	y := h.b0*x + h.b1*h.x1 + h.b2*h.x2 - h.a1*h.y1 - h.a2*h.y2
	h.x2, h.x1 = h.x1, x
	h.y2, h.y1 = h.y1, y
	return y
}
