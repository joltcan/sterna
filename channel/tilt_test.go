package channel

import (
	"math"
	"testing"
)

// An impairment that appears to be applied and is not is worse than none at
// all, because every measurement taken through it looks like evidence. The
// first version of PassbandTiltDB was a three-tap FIR that delivered about
// 0.2 dB where it claimed 12, because a short FIR is flat next to DC and the
// carriers sit at 375-2671 Hz. So measure the shape it actually delivers.
func TestTiltAttenuatesTheBandEdges(t *testing.T) {
	const rate = 48000
	// The occupied band: carrier 8 to carrier 57 of a 1024-point FFT at 48 kHz.
	const loHz, midHz, hiHz = 375.0, 1500.0, 2671.0

	response := func(tilt, hz float64) float64 {
		ch := New(Config{PassbandTiltDB: tilt, NoNoise: true}, rate)
		const n = 48000
		in := make([]int16, n)
		for i := range in {
			in[i] = int16(8000 * math.Sin(2*math.Pi*hz*float64(i)/rate))
		}
		out := ch.Apply(in)
		// Skip the filter's settling transient.
		var pin, pout float64
		for i := rate / 10; i < n; i++ {
			pin += float64(in[i]) * float64(in[i])
			pout += float64(out[i]) * float64(out[i])
		}
		return 10 * math.Log10(pout/pin)
	}

	for _, tilt := range []float64{6, 12} {
		mid := response(tilt, midHz)
		lo := response(tilt, loHz)
		hi := response(tilt, hiHz)
		t.Logf("tilt %.0f dB: %.0f Hz %+.1f dB, %.0f Hz %+.1f dB, %.0f Hz %+.1f dB "+
			"(edge-to-centre %.1f and %.1f dB)",
			tilt, loHz, lo, midHz, mid, hiHz, hi, mid-lo, mid-hi)
		// A third of the setting has to reach the band edges. A smooth bow
		// cannot be flat in the middle and square at the edges, so the test is
		// that the shape is real and substantial, not that it matches the
		// number exactly — the failure this guards against is a knob that
		// delivers 0.2 dB when asked for 12.
		if mid-lo < tilt/3 {
			t.Errorf("tilt %.0f dB: only %.1f dB between %.0f Hz and the centre", tilt, mid-lo, loHz)
		}
		if mid-hi < tilt/3 {
			t.Errorf("tilt %.0f dB: only %.1f dB between %.0f Hz and the centre", tilt, mid-hi, hiHz)
		}
		// Symmetric, because the filter is centred on the band's geometric
		// mean. An asymmetric bow would attenuate one edge far harder than the
		// other and quietly become a different experiment.
		if d := math.Abs((mid - lo) - (mid - hi)); d > 1.0 {
			t.Errorf("tilt %.0f dB: edges differ by %.1f dB; the bow is not centred", tilt, d)
		}
	}
}

// Zero must be exactly a wire, or every existing result changes meaning.
func TestTiltZeroIsATransparentPath(t *testing.T) {
	ch := New(Config{NoNoise: true}, 48000)
	in := make([]int16, 4800)
	for i := range in {
		in[i] = int16(6000 * math.Sin(2*math.Pi*1000*float64(i)/48000))
	}
	out := ch.Apply(in)
	for i := range in {
		if in[i] != out[i] {
			t.Fatalf("zero tilt changed sample %d: %d -> %d", i, in[i], out[i])
		}
	}
}
