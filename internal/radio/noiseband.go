package radio

import (
	"math"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// noiseBand measures how much hiss a receiver's audio carries where the
// waveform puts nothing, for carrier sense through an open squelch; see
// squelchBandRatio.
//
// Two cascaded bandpass biquads, the textbook constant-peak-gain form: enough
// to keep the waveform's lowest carrier and the rumble under the receive
// highpass out of the measurement. Sharper was tried — three and four
// sections, and the band moved about — and changed the gap between hiss and
// a quieted station's frames by under a decibel, so the frames' own residue,
// not the filter's skirt, is what sits in the band.
type noiseBand struct {
	b0, a1, a2 float64 // b1 is zero and b2 is -b0 for this form
	st         [2]struct{ x1, x2, y1, y2 float64 }
}

// NoiseBand is noiseBand for the receive level meter (sterna levels), which
// tells a modem's frame from hiss by the same band carrier sense does.
type NoiseBand = noiseBand

// noiseBandFor builds the meter for a receiver, or nil where there is no band
// to measure.
func noiseBandFor(rx phy.Receiver, sampleRate int) *noiseBand {
	pr, ok := rx.(interface{ Profile() *ofdm.Profile })
	if !ok {
		return nil
	}
	return NoiseBandOf(pr.Profile(), sampleRate)
}

// NoiseBandOf builds the meter for a profile, or nil where there is no band
// to measure.
//
// The band is the gap between the profile's receive highpass and its lowest
// carrier, with a tenth of the corner and fifteen percent of the carrier kept
// clear at the edges: 567 to 877 Hz on anyradio. Only a profile with a
// highpass has such a gap. The data-port profiles start their carriers at
// 375 Hz, and under that is where subaudible tones sit; above their top
// carrier a band would depend on a radio's audio response there, and no
// data-port radio has been measured. Those profiles have the level alone.
func NoiseBandOf(p *ofdm.Profile, sampleRate int) *NoiseBand { //nolint:revive // NoiseBand is the exported name of this type
	corner := ofdm.HighpassCornerFor(p)
	if corner <= 0 {
		return nil
	}
	lo, hi := 1.1*corner, 0.85*(p.TopHz()-p.OccupiedHz())
	if hi <= lo || sampleRate <= 0 {
		return nil
	}
	f0 := math.Sqrt(lo * hi)
	w := 2 * math.Pi * f0 / float64(sampleRate)
	alpha := math.Sin(w) / (2 * f0 / (hi - lo))
	a0 := 1 + alpha
	return &noiseBand{b0: alpha / a0, a1: -2 * math.Cos(w) / a0, a2: (1 - alpha) / a0}
}

// power is the band's mean square over a chunk, full scale being 1; noBand
// on a nil meter or an empty chunk.
func (n *noiseBand) power(chunk []int16) float64 {
	if n == nil || len(chunk) == 0 {
		return noBand
	}
	var acc float64
	for _, s := range chunk {
		v := float64(s) / 32768
		for i := range n.st {
			st := &n.st[i]
			y := n.b0*(v-st.x2) - n.a1*st.y1 - n.a2*st.y2
			st.x2, st.x1 = st.x1, v
			st.y2, st.y1 = st.y1, y
			v = y
		}
		acc += v * v
	}
	return acc / float64(len(chunk))
}

// Power is power for a caller outside this package: negative, never zero,
// where there was nothing to measure.
func (n *noiseBand) Power(chunk []int16) float64 { return n.power(chunk) }
