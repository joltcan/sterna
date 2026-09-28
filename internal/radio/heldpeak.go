package radio

import (
	"math"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// clickSamples is how many samples within 6 dB of a chunk's loudest one that
// loudest one needs before the peak hold believes it, and how far either side
// of a click its ring is set aside: a millisecond of audio.
//
// Not a tuned number. A switching pop, measured on birch's Digirig capture on
// 2026-09-28 at every turnover from transmit to receive and at every end of
// the radio's receive mute, is two samples at full scale and a DC step; after
// the receive filter it is those two samples and a ring that has died within
// half a millisecond — 13 samples over the crest guard in its whole 100 ms
// chunk, 2 of them within 6 dB of its peak. Anything the modem can hear holds
// its level far longer: a chunk of signal or hiss has hundreds of samples
// within 6 dB of its peak, and one cycle of the lowest carrier of any profile
// is about a millisecond on its own. Over 289 kept captures, 6,769 status
// ticks, the plain sample peak read over the crest guard in 544; the held
// peak in 61 whether this is 32, 48 or 96 samples (62 at 16), and all 61
// were genuinely hot signals in the August evidence recordings, whose held
// and sample peaks were identical.
const clickSamples = audio.SampleRate / 1000

// peakMeter measures, for the peak hold, the loudest level a chunk HELD
// rather than the loudest sample in it.
//
// The two are the same number for anything that is a signal or a channel: by
// construction the result is the sample peak whenever clickSamples samples
// sit within 6 dB of it. They part only where the loudest samples are a
// click. That matters because the hold is the number receive gain is set by
// and the one every level verdict reads — the deaf-receiver warning's
// headroom and gate margin, the path report's converter headroom, the
// headroom a probe answer states on the air, contrib/link-asymmetry.sh — and
// a click is not the signal: on 2026-09-28 every tick in which a transmission
// ended read 0 dBFS on birch, decoded or not, while alder's signal arrived near
// -50 dBFS under -28 dBFS of hiss.
// Replayed with the deaf-receiver warning re-armed, the kept runs drew
// "reduce receive gain" seven times on birch — once from the live code as
// well — every one from a pop, and advice that would have buried a signal
// the station was already struggling to hear. Amplified until it truly
// clips, a real signal reads exactly as loud as before.
//
// The carrier-sense level (Level) is left as the sample peak: a click that
// reads busy for one chunk costs a hundred milliseconds of waiting, and
// carrier sense errs busy by design.
type peakMeter struct {
	filter *ofdm.ReceiveFilter
	mag    []float64
}

// newPeakMeter measures what the demodulator measures — the chunk after the
// profile's own receive filter, which is what Level reports for this receiver
// too, and which turns the DC step of a pop into a ring of a few samples. A
// receiver without a profile keeps its own Level in the hold.
func newPeakMeter(rx phy.Receiver) *peakMeter {
	p, ok := rx.(interface{ Profile() *ofdm.Profile })
	if !ok {
		return nil
	}
	return &peakMeter{filter: ofdm.NewReceiveFilter(p.Profile())}
}

// held returns the loudest level of chunk outside its clicks, normalised to
// full scale like Level. A click is a loudest group of samples with fewer
// than clickSamples within 6 dB of its peak; it is set aside together with a
// millisecond either side, which is where the receive filter rings it, and
// the question is asked again of what is left. A chunk whose loudest samples
// are not a click — any signal, any channel — returns its sample peak on the
// first pass, untouched.
func (m *peakMeter) held(chunk []int16) float64 {
	if cap(m.mag) < len(chunk) {
		m.mag = make([]float64, len(chunk))
	}
	mag := m.mag[:len(chunk)]
	for i, s := range chunk {
		mag[i] = math.Abs(m.filter.Step(float64(s)))
	}
	// A chunk too short to hold a millisecond cannot tell a click from a
	// signal, and is not what any backend here delivers.
	if len(mag) < clickSamples {
		return peakOf(mag) / 32768
	}
	for {
		pk := peakOf(mag)
		near := 0
		for _, v := range mag {
			if v >= pk/2 {
				near++
			}
		}
		if near >= clickSamples || pk == 0 {
			return pk / 32768
		}
		// Set-aside samples read as zero, which no later pass can mistake for
		// a peak. Blanking by value first and then by position keeps a ring
		// from being blanked around its own already-blanked samples.
		var at []int
		for i, v := range mag {
			if v >= pk/2 {
				at = append(at, i)
			}
		}
		for _, i := range at {
			for j := max(0, i-clickSamples); j < min(len(mag), i+clickSamples+1); j++ {
				mag[j] = 0
			}
		}
	}
}

func peakOf(mag []float64) float64 {
	pk := 0.0
	for _, v := range mag {
		pk = math.Max(pk, v)
	}
	return pk
}
