package ofdm

import (
	"math"
	"math/cmplx"
)

// Carrier frequency offset estimation and removal.
//
// This receiver had none, and the reason is worth recording. The prototype's
// am.go — deleted in the port, along with the AM artefact it chased — carried
// the comment "A conventional CFO estimator cannot help: there is no phase to
// rotate back." That was a true observation about the channel simulator it was
// developed against, which multiplied by a real cosine and so produced
// amplitude modulation rather than a frequency shift. Under AM there really is
// no phase to rotate. Under an actual frequency offset there is, and without
// this the waveform could not survive 3 Hz — a quarter of what a handheld is
// routinely off by.
//
// Two things were already here and simply discarded. `scMetric` computes a
// Schmidl & Cox correlation and keeps only its magnitude for timing, when the
// same correlation's angle is the classic coarse estimate. And `demod` fits a
// line to the phase difference between the two identical reference symbols,
// uses the slope for sampling-clock drift, and throws the intercept away —
// that intercept *is* the frequency offset. This file picks it up.

// cfoDeadband is the offset below which correcting costs more than it buys.
// The equaliser and the pilots absorb a fraction of a hertz without help, and
// the correction is not free: it needs the analytic signal, which is a long
// filter over the whole burst.
const cfoDeadband = 0.25 // Hz

// estimateCFO measures the carrier frequency offset from the two identical
// reference symbols, in hertz.
//
// They are one symbol period apart, so a frequency offset f advances the phase
// of every carrier by 2*pi*f*symLen/sampleRate between them — the same amount
// on each, which is what distinguishes it from a sampling-clock error, whose
// phase error grows with carrier index. Fit a line against carrier index and
// the two separate cleanly: the slope is the clock, the intercept is the
// carrier.
//
// The unambiguous range is +/- sampleRate/(2*symLen) = +/-23 Hz at this
// numerology, because beyond that the per-symbol phase advance exceeds pi and
// wraps. That covers the 20 Hz a handheld drifts to, but it is a ceiling worth
// knowing about: a longer symbol would narrow it.
func (r *Rx) estimateCFO(x []float64, start int) (float64, bool) {
	y1 := r.fftAt(x, start+symLen)
	y2 := r.fftAt(x, start+2*symLen)
	if y1 == nil || y2 == nil {
		return 0, false
	}
	nCar := r.prof.nCar
	idx := make([]float64, nCar)
	dphi := make([]float64, nCar)
	for i := 0; i < nCar; i++ {
		idx[i] = float64(r.prof.carLo + i)
		dphi[i] = cmplx.Phase(y2[i] * cmplx.Conj(y1[i]))
	}
	unwrap(dphi)
	_, intercept := theilSen(idx, dphi)
	return intercept * sampleRate / (2 * math.Pi * symLen), true
}

// derotate shifts a real signal by hz, by taking it to its analytic form,
// rotating, and returning the real part. Pass the negative of a measured
// offset to remove it.
//
// This is the same operation the channel simulator performs to *impose* an
// offset, and deliberately reuses its Hilbert transformer. Correcting only the
// per-symbol phase in the frequency domain would be cheaper and is enough for
// a small offset, but it leaves the inter-carrier interference behind — and at
// this numerology the carriers are 46.875 Hz apart, so a 20 Hz offset is 43%
// of the spacing and the interference, not the phase, is what kills it.
//
// im is the Hilbert transform of x (hilbertAligned). It does not depend on
// the offset and is nearly all of what this costs, so the caller takes it
// once for every frame start tried in the same audio.
func derotate(x, im []float64, hz float64) []float64 {
	out := make([]float64, len(x))
	w := 2 * math.Pi * hz / sampleRate
	for i := range x {
		s, c := math.Sincos(w * float64(i))
		out[i] = x[i]*c - im[i]*s
	}
	return out
}

// hilbertAligned returns the Hilbert transform of x, sample-aligned with x
// rather than delayed by the filter's group delay.
//
// The streaming transformer used by the channel simulator delays its output,
// which is correct for a channel — a real path does delay. A receiver holds
// the whole burst already and has just spent effort locating its start, so
// here the delay is only a nuisance: feeding the filter an extra tail of
// samples and dropping the first `delay` outputs puts every sample back where
// the timing estimate expects it.
func hilbertAligned(x []float64) []float64 {
	h := newHilbert(hilbertLen)
	padded := make([]float64, len(x)+h.delay)
	copy(padded, x)
	_, im := h.process(padded)
	return im[h.delay:]
}

// analytic returns x as its analytic signal, so that a frequency shift becomes
// a rotation and the sign of a frequency becomes meaningful.
func analytic(x []float64) []complex128 {
	im := hilbertAligned(x)
	z := make([]complex128, len(x))
	for i := range x {
		z[i] = complex(x[i], im[i])
	}
	return z
}

// derotateAnalytic rotates an already-computed analytic signal and returns the
// real result, so that a two-stage estimate costs one Hilbert transform rather
// than one per stage.
func derotateAnalytic(z []complex128, hz float64) []float64 {
	out := make([]float64, len(z))
	w := 2 * math.Pi * hz / sampleRate
	for i := range z {
		s, c := math.Sincos(w * float64(i))
		out[i] = real(z[i])*c - imag(z[i])*s
	}
	return out
}

// scComplex is the Schmidl & Cox correlation over the analytic signal,
// returning both the timing magnitude and the correlation itself.
//
// The existing scMetric does the same sum on real samples, and that is why
// acquisition — not estimation — is what fails first under a frequency offset.
// On real samples the product x[i]*x[i+h] keeps only the real part of the
// correlation, so an offset attenuates the metric by cos(2*pi*f*h/fs): about
// 13 dB at 20 Hz. The peak sinks into the noise and the receiver locks onto
// the wrong lag, after which nothing downstream can recover. Taken on the
// analytic signal the magnitude is unaffected by the offset, because the
// rotation lands in the angle — where it is wanted anyway.
func scComplex(z []complex128) (mag []float64, corr []complex128, energy []float64) {
	const h = fftN / 2
	n := len(z)
	if n < 2*h+1 {
		return nil, nil, nil
	}
	sq := func(c complex128) float64 { return real(c)*real(c) + imag(c)*imag(c) }
	mag = make([]float64, n-2*h)
	corr = make([]complex128, n-2*h)
	energy = make([]float64, n-2*h)
	var p complex128
	var e1, e2 float64
	for i := 0; i < h; i++ {
		p += cmplx.Conj(z[i]) * z[i+h]
		e1 += sq(z[i])
		e2 += sq(z[i+h])
	}
	for d := 0; d < len(mag); d++ {
		if e1 > 0 && e2 > 0 {
			a := cmplx.Abs(p)
			mag[d] = a * a / (e1 * e2)
		}
		corr[d] = p
		// The exported energy is the *smaller* window's, not the sum. With the
		// sum, one loud window carries a dead one: at a frame's ramp-down into
		// digital silence the leading window still holds signal while the
		// trailing one holds only the Hilbert transformer's ringing (measured
		// e2/e1 down to 1e-16), the pair passes a combined-energy gate, and
		// the "correlation coefficient" |P|^2/(e1*e2) is then unbounded —
		// measured up to 16.3, at a lag whose phase invented a 46 Hz offset,
		// one whole carrier spacing, on a channel with none. Gating on the
		// smaller window requires what the statistic's meaning requires: two
		// windows that both contain signal.
		if e1 < e2 {
			energy[d] = e1
		} else {
			energy[d] = e2
		}
		if d+1 < len(mag) {
			p += cmplx.Conj(z[d+h])*z[d+2*h] - cmplx.Conj(z[d])*z[d+h]
			e1 += sq(z[d+h]) - sq(z[d])
			e2 += sq(z[d+2*h]) - sq(z[d+h])
		}
	}
	return mag, corr, energy
}

// heldFor is the loudest level that energy, one value a lag, stays at for a
// whole preamble: the smallest of the values a symbol apart across sync,
// both references and header, at the lag where that is largest. Audio too
// short to hold a preamble past any lag gives its loudest value.
func heldFor(energy []float64) float64 {
	held, loudest := 0.0, 0.0
	for d, e := range energy {
		loudest = max(loudest, e)
		if d+(preambleSyms-1)*symLen >= len(energy) {
			continue
		}
		for j := 1; j < preambleSyms; j++ {
			e = min(e, energy[d+j*symLen])
		}
		held = max(held, e)
	}
	if held == 0 {
		return loudest
	}
	return held
}

// precorrectCFO removes the bulk of a frequency offset before the receiver's
// own acquisition runs, so that timing is found on a signal the existing real-
// valued correlators can still see.
//
// Ordering matters and is the opposite of what it looks like: the offset has
// to go before timing is measured, but the offset is measured from a timing
// lag. The magnitude peak is offset-independent, so a rough lag is available
// without knowing the frequency, and a rough lag is all the frequency estimate
// needs — it is averaged over half a symbol.
func precorrectCFO(region []float64) ([]float64, float64) {
	z := analytic(region)
	mag, corr, energy := scComplex(z)
	if mag == nil {
		return region, 0
	}
	// Only consider lags that actually contain signal.
	//
	// The metric is |P|^2 normalised by the two windows' energies, which is a
	// correlation coefficient and cannot exceed 1 — except in silence, where
	// both energies approach zero and the ratio is numerical noise. Measured, a
	// lag in the quiet tail after a transmission scored **6.36**, beat the
	// genuine sync symbol's 1.000, and contributed an angle that derotated a
	// perfectly good frame by a whole carrier spacing. Requiring real energy is
	// what makes the peak mean what it claims.
	//
	// Real energy is 13 dB under the loudest level the audio holds for a
	// preamble's length, the level syncCandidates judges by and for its
	// reason: a transmission holds its level that long and a click does not.
	// It was 13 dB under the loudest single window until 2026-12-27, which
	// let anything short and loud ahead of a frame take the frame's lags out
	// of this search: no offset was found, none was removed, and at 20 Hz
	// the real-valued correlators behind this lost the frame. Measured over
	// twenty alignments with a click 25 or 40 dB over the frames 70 ms ahead
	// of a keyup 20 Hz off, frames delivered of 40, before and after:
	//
	//	click of 10 ms   256-sample periods 21, 40   100 ms chunks 40, 40   one call 0, 40
	//	click of 40 ms   256-sample periods 39, 40   100 ms chunks 20, 40   one call 0, 40
	//
	// and 40 of 40 both ways with the click 12 dB over the frames, and with
	// the frames on frequency or 10 Hz off at any of the three. The radio's
	// own receive audio returning is such a click, 23 to 26 dB over the sync
	// symbol behind it (2026-09-25), and so is the first of the hiss coming
	// back after a keyup: in 400 ms periods, with the hiss 16 dB or more over
	// frames 20 Hz off, 20 of 40 before and 40 after.
	floor := heldFor(energy) * 0.05
	best, at := 0.0, -1
	for d := range mag {
		if energy[d] < floor {
			continue
		}
		// A correlation coefficient cannot exceed 1. A value above it is not
		// a strong peak, it is the arithmetic failing — a near-empty window —
		// and the right response is to disbelieve the lag entirely.
		if mag[d] > 1.01 {
			continue
		}
		if mag[d] > best {
			best, at = mag[d], d
		}
	}
	// Demand a convincing peak, not merely the best one present.
	//
	// This is a normalised correlation coefficient, and the sync symbol's two
	// identical halves score near 1.0 — including under a large offset, since
	// the magnitude is what the analytic form makes offset-independent. Data
	// can produce a weak accidental peak, and trusting one is expensive rather
	// than merely useless: the angle at a meaningless lag is a meaningless
	// frequency, and the signal is then derotated by it. Measured, a spurious
	// peak invented a 46 Hz offset — one whole carrier spacing — on a perfect
	// channel and destroyed frames that would otherwise have decoded.
	if at < 0 || best < 0.5 {
		return region, 0
	}
	const h = fftN / 2
	f := cmplx.Phase(corr[at]) * sampleRate / (2 * math.Pi * h)
	if math.Abs(f) <= cfoDeadband {
		return region, 0
	}
	return derotateAnalytic(z, -f), f
}
