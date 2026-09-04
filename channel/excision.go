package channel

// A capture chain that seamlessly loses samples.
//
// The output is SHORTER than the input, which no other impairment here does
// except the clock resampler, and it is shorter by an amount no receiver is
// told about. That is the whole point: the samples are not zeroed, not
// attenuated and not marked. They are gone, and everything after them arrives
// early by exactly that much.
//
// Why it lives here rather than in a test helper: it is a property of the
// receiving station's audio chain, exactly like RumbleDB, and the waveform has
// to be screened against it. Modelling it in a test only proves a waveform can
// be broken on purpose; modelling it in the channel lets `sterna eval` measure
// how often it breaks by accident.
func (c *Channel) applyExcisions(x []float64) []float64 {
	// Per-sample probability from the per-minute rate. The rate is expressed
	// per minute because that is how the datum was gathered -- a count of
	// excisions in a recording of known length -- and a per-sample probability
	// of 2e-6 is a number nobody can sanity-check against a capture.
	p := c.cfg.ExcisionsPerMinute / (60 * float64(c.sampleRate))

	w := 0
	for i := range x {
		if c.exciseNow > 0 {
			c.exciseNow--
			continue
		}
		// Drawn before the sample is kept, so an excision starting here
		// swallows this sample too and removes exactly ExcisionSamples of
		// them. The counter is on the Channel rather than local because an
		// excision that begins near the end of a chunk must carry into the
		// next one; a real buffer loss does not respect the block size the
		// caller happens to be using.
		if c.rng.Float64() < p {
			c.exciseNow = c.cfg.ExcisionSamples - 1
			continue
		}
		x[w] = x[i]
		w++
	}
	return x[:w]
}
