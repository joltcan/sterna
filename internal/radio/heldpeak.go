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

// ClickSamples is clickSamples for the receive level meter (sterna levels),
// which asks the same question of a reading's samples over the clipping line
// that the hold asks of a chunk's loudest ones: a millisecond of them, or a
// click.
const ClickSamples = clickSamples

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
	filter interface{ Step(float64) float64 }
	mag    []float64
}

// newPeakMeter measures what the demodulator measures — the chunk after the
// profile's own receive filter, which is what Level reports for this receiver
// too, and which turns the DC step of a pop into a ring of a few samples. A
// receiver without a profile keeps its own Level in the hold.
//
// A profile whose receive filter passes everything — dataport and
// dataport-wide, whose bottom carriers a filter's group delay would disperse
// (see ofdm.HighpassCornerFor) — is measured through a highpass of the meter's
// own at the corner the same rule gives every other profile, half its lowest
// carrier. Without it the meter saw the raw capture, where a pop's DC step and
// the low thump of a carrier arriving are not clicks but tens of milliseconds
// of full-scale-ish audio, and no click test can set them aside. On air
// (2026-10-07, birch on dataport hearing alder's keyups) the hold read -8 dBFS
// on every keyup over hiss that peaks at -18, and the deaf-receiver warning
// said to reduce receive gain; through anyradio's filter the same seconds read
// -32 and -20. The meter is not the demodulator, so the group delay that keeps
// the demodulator unfiltered costs it nothing. Through this highpass the
// loudest keyup second read -16 dBFS, against hiss peaking at -18 to -19, and
// over the four August dataport session recordings no status tick of a real
// signal held more than half a decibel under its sample peak. Those ticks
// hold 0.3 dB less to 1.0 dB more than through no filter at all: the peak of
// the band, not of the rumble under it.
func newPeakMeter(rx phy.Receiver) *peakMeter {
	p, ok := rx.(interface{ Profile() *ofdm.Profile })
	if !ok {
		return nil
	}
	prof := p.Profile()
	if ofdm.HighpassCornerFor(prof) > 0 {
		return &peakMeter{filter: ofdm.NewReceiveFilter(prof)}
	}
	lo, hi, _ := prof.Carriers()
	return &peakMeter{filter: newMeterHighpass(float64(lo) * prof.TopHz() / float64(hi) / 2)}
}

// meterHighpass is the Butterworth biquad ofdm's receive filter uses, at a
// corner of the meter's choosing; see newPeakMeter.
type meterHighpass struct{ b0, b1, b2, a1, a2, x1, x2, y1, y2 float64 }

func newMeterHighpass(cornerHz float64) *meterHighpass {
	w := 2 * math.Pi * cornerHz / audio.SampleRate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / math.Sqrt2
	a0 := 1 + alpha
	return &meterHighpass{
		b0: (1 + cw) / 2 / a0,
		b1: -(1 + cw) / a0,
		b2: (1 + cw) / 2 / a0,
		a1: -2 * cw / a0,
		a2: (1 - alpha) / a0,
	}
}

// Step filters one sample.
func (h *meterHighpass) Step(x float64) float64 {
	y := h.b0*x + h.b1*h.x1 + h.b2*h.x2 - h.a1*h.y1 - h.a2*h.y2
	h.x2, h.x1 = h.x1, x
	h.y2, h.y1 = h.y1, y
	return y
}

// held returns the loudest level of chunk outside its clicks, normalised to
// full scale like Level; see HeldPeak for the rule.
func (m *peakMeter) held(chunk []int16) float64 {
	if cap(m.mag) < len(chunk) {
		m.mag = make([]float64, len(chunk))
	}
	mag := m.mag[:len(chunk)]
	for i, s := range chunk {
		mag[i] = math.Abs(m.filter.Step(float64(s)))
	}
	return HeldPeak(mag) / 32768
}

// HeldPeak returns the loudest of mag outside its clicks, in mag's own units,
// where mag is one chunk's sample magnitudes after whatever filter the caller
// measures through. A click is a loudest group of samples with fewer than
// clickSamples within 6 dB of its peak; it is set aside together with a
// millisecond either side, which is where the receive filter rings it, and
// the question is asked again of what is left. A chunk whose loudest samples
// are not a click — any signal, any channel — returns its sample peak on the
// first pass, untouched.
//
// It overwrites mag: what it sets aside reads zero afterwards. Exported for
// the receive level meter (sterna levels), which must not call a pop a level
// either, and is the hold's own rule rather than a copy of it so the two
// cannot come to disagree about what a click is.
func HeldPeak(mag []float64) float64 {
	// A chunk too short to hold a millisecond cannot tell a click from a
	// signal, and is not what any backend here delivers.
	if len(mag) < clickSamples {
		return peakOf(mag)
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
			return pk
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
