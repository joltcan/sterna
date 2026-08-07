package link

import "math"

// resampler models a receiver whose sample clock differs from the
// transmitter's, by reading the incoming stream at a rate other than one
// sample per sample. Linear interpolation is deliberate: its error is small
// next to the impairments being modelled, and a waveform that cannot
// tolerate it would not tolerate a real sound card either.
//
// This is a credited copy of channel.resampler (channel/channel.go). It is
// copied, not exported or relocated: exporting would widen channel's public
// API for a test-only consumer, and relocating would refactor a shipping
// package for the same reason. The drift risk of a copy is neutralised by
// TestResamplerMatchesChannelApplyExactly, which fails the moment the two
// implementations diverge by one sample.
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
	// Keeping the remainder is the whole point. The version this was copied
	// from once clamped a negative remainder to zero, which threw away most
	// of a sample every call — about 400 ppm of unintended slip at
	// 2400-sample chunks, invisible because it looked like the clock error
	// that was asked for. The regression test is duplicated here with it.
	r.prev = x[n-1]
	r.pos -= float64(n)
	return out
}

// clamp16 converts back to a sample the way channel.toInt16 does, so the
// resampler equivalence test can compare streams bit for bit. In the cable
// it is also the ADC saturating, as real converters do when collision plus
// leak overranges.
func clamp16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}
