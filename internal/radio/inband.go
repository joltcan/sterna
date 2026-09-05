package radio

import (
	"math"
	"sync/atomic"
)

// Is the audio arriving in the band the modem actually uses?
//
// A level meter answers "is audio reaching the converter". It does not answer
// "is any of it signal", and on 2026-09-05 that difference cost an afternoon.
// One station reported a healthy -15.4 dBFS peak and decoded nothing, for six
// hours, while several modem-side explanations were proposed and disproved.
// Its capture was 89% below 100 Hz and 0.5% in the profile's own band: the
// radio's audio was arriving as a 38 Hz wander with violent sample-to-sample
// steps, which is a broken connection or a failing input stage and not
// anything a modem can decode.
//
// The comparison that shows it is free, because both numbers are already
// computed. The receiver high-passes every chunk before it looks at it — see
// ofdm.HighpassCornerFor, which puts the corner at half the profile's lowest
// carrier — so the modem's own level is in-band by construction, while the
// converter's level is not. Their ratio is the fraction of arriving energy the
// modem can possibly use.
//
// On a healthy path the two are close: measured on the working station of that
// same pair, 25% of burst energy sat in the profile's band and the ratio held
// near unity through the high-pass. On the broken one it was 46 dB.
//
// This is deliberately NOT a threshold on absolute level. "Too quiet" and "too
// loud" both depend on the radio, the interface and the operator's gain
// structure, and this project has already talked itself into one wrong level
// diagnosis. A signal that is entirely outside the band the modem listens to
// is wrong on every rig, at every gain, with no judgement call.
type inbandWatch struct {
	// Both accumulate over one reporting interval and are read together.
	rawSum      float64
	bandSum     float64
	n           int
	warnedRatio atomic.Bool
}

// inbandFloorDB is how far the in-band level may sit below the converter's
// before the audio path is called broken, in decibels.
//
// Thirty is far outside anything a working path produces and far inside the 46
// measured on the failed one. De-emphasis alone tilts a received FM spectrum
// several dB towards the low end and a legitimate path can sit 10 or 15 dB
// down here without being faulty; a modem that cried wolf at that would teach
// its operator to ignore it.
const inbandFloorDB = 30

// observe folds one chunk in. raw is the converter's level for the chunk and
// band is what the receiver measured after its own high-pass.
func (w *inbandWatch) observe(raw, band float64) {
	if raw <= 0 {
		return
	}
	w.rawSum += raw
	w.bandSum += band
	w.n++
}

// verdict reports how far the in-band level sits below the converter's over
// the interval just ended, and whether that is bad enough to say so. It resets
// the accumulator.
//
// ok is false when nothing arrived worth judging: a silent interval has no
// ratio, and reporting one would accuse an idle station of a fault.
func (w *inbandWatch) verdict(quietFloor float64) (belowDB float64, bad, ok bool) {
	n, raw, band := w.n, w.rawSum, w.bandSum
	w.n, w.rawSum, w.bandSum = 0, 0, 0
	if n == 0 {
		return 0, false, false
	}
	raw /= float64(n)
	band /= float64(n)
	// Silence has no meaningful ratio. The floor is the caller's, because only
	// it knows what this station's channel sounds like when nothing is on it.
	if raw < quietFloor {
		return 0, false, false
	}
	if band <= 0 {
		return 999, true, true
	}
	belowDB = 20 * math.Log10(raw/band)
	return belowDB, belowDB >= inbandFloorDB, true
}
