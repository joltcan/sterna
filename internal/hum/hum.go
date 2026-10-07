// Package hum finds mains hum in received audio: a comb of lines at multiples
// of the grid frequency, inside the band the modem's carriers occupy. It
// serves `sterna levels`, reading a recording or a sound card, and the radio,
// which warns from it while running.
package hum

import (
	"fmt"
	"math"
	"math/cmplx"
	"sort"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// Meter finds mains hum in received audio: a comb of lines at multiples of
// the grid frequency, inside the band the modem's carriers occupy.
//
// It exists because hum cost two stations here weeks before anything named
// it. From 2026-09-25 a 50 Hz comb came with the received audio whenever the
// far carrier was up. On one station's carrier it had two sources: mains
// field pickup on its interface lead, which stayed with every charger
// unplugged, and a ground loop through its radio charger, which added about
// 10 dB while the charger was charging. Its lines sat 6-13 Hz from the weak carriers, whose MER
// tracked them. On 2026-10-07 a QAM64-3/4 transfer with the charger charging
// lost 5 of 12 data frames, took 41 s and read 19.9 dB in-band SNR; with the
// charger out the same transfer read 26.6-29.4 dB. The SNR fell, but nothing
// named the cause, and a level meter shows nothing wrong, because the hum is
// no louder than the signal; it is merely in the wrong place.
//
// Hum shows only under a carrier. With the squelch open, an idle channel is
// hiss far louder than the lines; FM quieting removes the hiss when a station
// keys, and the comb is what is left before the modulation starts. So the
// meter scores short windows independently and reports the comb only when
// several windows show it. A transfer's quieted stretches are its leads and
// the carrier a radio holds after its audio, which longer windows mix away:
// in the prototype, at 1 s windows, a transfer capture this meter reads at
// 19 dB peaked at 4.1 dB, under any threshold that clean audio would pass.
//
// Each humWindow-sample window is Hann-weighted and zero-padded to humFFT,
// 2.93 Hz bins. A fundamental is fitted within 0.2 Hz of 50 and of 60 Hz —
// the grid is never assumed, this is a worldwide modem — and each harmonic in
// the band is scored as its line power over the median of the bins 5-20 Hz to
// either side (see combScore). The median is what keeps the modem's own
// pilots out: they are tones too, but on the 46.875 Hz carrier grid, which
// meets a 50 Hz grid only at 1500 and 2250 Hz in the band, one line in each
// half of the harmonics, and a 60 Hz grid only at 1500. A comb further
// than 0.2 Hz from both, as a conventional generator can run, is not
// reported: in review, a wider search let a single tone pull the fit off a
// real comb and an AFSK preamble pass for one, and nothing here has recorded
// a generator.
//
// On 55 recordings kept here, no window without a comb reached 10 dB: 5.9 at
// most on the 50 Hz search and 7.0 on the 60 Hz one, over the August
// recordings from other hardware and each station's own keyed capture. Every
// capture from the hum period that holds a far carrier's quieted lead was
// reported at 17-30 dB, and on none of them did the 60 Hz fit outscore the
// 50 Hz one. Two windows make a report: one cut from the hum period holds
// exactly two.
type Meter struct {
	ring  []float64 // the last humWindow samples, a ring written at next
	next  int
	fill  int // samples held, until the first window is complete
	since int // samples since the last window was scored
	fft   *humFFTPlan
	hann  []float64
	// windows counts every window, digital silence included: it is the
	// meter's clock, so "the last minute" is a minute of audio however much
	// of it a muted receiver delivered as silence. loudAt holds the index of
	// each window that was scored, the ones that were not silence.
	windows int
	loudAt  []int
	hits    []humHit // windows that showed a comb, oldest first
}

// humHit is one window's comb: the grid it fitted to, the fundamental and
// the score, and where in the audio it was.
type humHit struct {
	base  int     // 50 or 60
	f0    float64 // fitted fundamental, Hz
	score float64 // median line-over-floor of its harmonics, dB
	at    int     // window index on the meter's clock
}

const (
	humWindow = 12000 // samples, 0.25 s: a half-second lead holds several
	humHop    = 6000  // a new window every 0.125 s
	humFFT    = 16384
	// humHitDB is the score a window needs to count as showing the comb,
	// and humMinHits how many such windows make a report: one window is a
	// coincidence, two a comb that was still there an eighth of a second on.
	humHitDB   = 10.0
	humMinHits = 2
	// The modem's band, anyradio's carriers 22-57 at 46.875 Hz.
	humBandLo = 1031.0
	humBandHi = 2672.0
)

// New returns a meter that has heard nothing.
func New() *Meter {
	h := &Meter{
		ring: make([]float64, humWindow),
		fft:  newHumFFT(humFFT),
		hann: make([]float64, humWindow),
	}
	for i := range h.hann {
		h.hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(humWindow-1))
	}
	return h
}

// Add folds in one sample. The first window is scored when it is complete,
// and then one every humHop samples.
func (h *Meter) Add(s int16) {
	h.ring[h.next] = float64(s)
	h.next = (h.next + 1) % humWindow
	if h.fill < humWindow {
		h.fill++
		if h.fill == humWindow {
			h.score()
		}
		return
	}
	if h.since++; h.since == humHop {
		h.since = 0
		h.score()
	}
}

// score scores the current window for both grids and keeps the better one if
// it shows a comb.
func (h *Meter) score() {
	// A muted receiver delivers digital silence, which has no floor to stand
	// lines over.
	x := make([]complex128, humFFT)
	loud := false
	for i := range h.hann {
		v := h.ring[(h.next+i)%humWindow] // oldest first
		loud = loud || math.Abs(v) >= 2
		x[i] = complex(v*h.hann[i], 0)
	}
	idx := h.windows
	h.windows++
	if !loud {
		return
	}
	h.loudAt = append(h.loudAt, idx)
	h.fft.run(x)
	p := make([]float64, humFFT/2+1)
	for i := range p {
		re, im := real(x[i]), imag(x[i])
		p[i] = re*re + im*im
	}
	best := humHit{score: math.Inf(-1)}
	for _, base := range []int{50, 60} {
		f0 := fitFundamental(p, float64(base))
		if s := combScore(p, f0); s > best.score {
			best = humHit{base: base, f0: f0, score: s, at: idx}
		}
	}
	if best.score >= humHitDB {
		h.hits = append(h.hits, best)
	}
}

// Report is what the meter heard over a span of its clock.
type Report struct {
	Grid   int     // 50 or 60: the grid with the most windows showing a comb
	F0     float64 // the median fundamental fitted in those windows, Hz
	Score  float64 // the median of their scores: line over floor, dB
	Hits   int     // windows that showed the comb
	Scored int     // windows scored in the span, digital silence excluded
}

// Report summarises the windows from index from on the meter's clock. ok is
// false when fewer than humMinHits windows showed a comb.
func (h *Meter) Report(from int) (rep Report, ok bool) {
	n := map[int][]humHit{}
	for _, x := range h.hits {
		if x.at >= from {
			n[x.base] = append(n[x.base], x)
		}
	}
	rep.Scored = len(h.loudAt) - sort.SearchInts(h.loudAt, from)
	for _, b := range []int{50, 60} {
		if len(n[b]) > rep.Hits {
			rep.Grid, rep.Hits = b, len(n[b])
		}
	}
	if rep.Hits < humMinHits {
		return Report{Hits: rep.Hits, Scored: rep.Scored}, false
	}
	fs := make([]float64, rep.Hits)
	ss := make([]float64, rep.Hits)
	for i, x := range n[rep.Grid] {
		fs[i], ss[i] = x.f0, x.score
	}
	rep.F0, rep.Score = humMedian(fs), humMedian(ss)
	return rep, true
}

// Windows is the meter's clock: every window it has passed, silence included.
func (h *Meter) Windows() int { return h.windows }

// Since is the window index d of audio ago on the meter's clock, for asking
// Report about the last minute, say.
func (h *Meter) Since(d time.Duration) int { return max(0, h.windows-WindowsIn(d)) }

// Forget drops what the meter holds about windows before index before. A
// meter that runs for days, as the radio's does, would otherwise keep every
// window it ever scored: eight a second of audio. A Report about a span that
// starts earlier counts only what is left.
func (h *Meter) Forget(before int) {
	i := sort.SearchInts(h.loudAt, before)
	h.loudAt = append(h.loudAt[:0], h.loudAt[i:]...)
	j := sort.Search(len(h.hits), func(k int) bool { return h.hits[k].at >= before })
	h.hits = append(h.hits[:0], h.hits[j:]...)
}

// Held is how many scored windows the meter holds, for checking that a meter
// asked to forget did.
func (h *Meter) Held() int { return len(h.loudAt) }

// WindowsIn is how many windows the meter's clock counts in d of audio.
func WindowsIn(d time.Duration) int { return int(d / (time.Second * humHop / audio.SampleRate)) }

// String renders a report for the operator.
func (r Report) String() string {
	return fmt.Sprintf("hum: a %.2f Hz mains comb (%d Hz grid) stands %.0f dB over the noise in the "+
		"modem's band, in %d of %d quarter-second windows. It costs the carriers its lines fall next to, "+
		"and the usual cause is a ground loop at either station: a charger, a USB lead or a "+
		"supply shared with the radio. Unplug them one at a time while the far station keys.",
		r.F0, r.Grid, r.Score, r.Hits, r.Scored)
}

// humHarmonics lists the multiples of f0 inside the band.
func humHarmonics(f0 float64) []float64 {
	var out []float64
	for k := math.Ceil(humBandLo / f0); k*f0 <= humBandHi; k++ {
		out = append(out, k*f0)
	}
	return out
}

// fitFundamental finds the fundamental within 0.2 Hz of base, in 0.02 Hz
// steps, whose harmonics carry the most power — summed as logarithms, so that
// thirty weak lines outvote one loud tone. Summed as powers, a single tone in
// the lead (a DTMF ID, a beep, a spur) pulled the fit to whichever
// fundamental put one harmonic on it, moving the real comb's lines into the
// floor it is measured against: in review, a 2390 Hz tone took a recording
// with the comb from 42 windows showing it to none. At the 53rd harmonic a
// 0.02 Hz step moves the line about 1 Hz, inside one bin.
func fitFundamental(p []float64, base float64) float64 {
	df := float64(audio.SampleRate) / humFFT
	best, bestSum := base, math.Inf(-1)
	for c := base - 0.2; c <= base+0.2+1e-9; c += 0.02 {
		var sum float64
		for _, f := range humHarmonics(c) {
			sum += math.Log(p[int(math.Round(f/df))] + 1e-30)
		}
		if sum > bestSum {
			best, bestSum = c, sum
		}
	}
	return best
}

// combScore scores each harmonic of f0 as its line's power, the three bins
// around it, over three times the median bin 5-20 Hz to either side, in dB,
// and returns the median over the even harmonics or over the odd ones,
// whichever is higher. The halves are judged apart because a supply's hum
// often lives in one of them: a full-wave rectifier's ripple is a 100 Hz comb,
// the even harmonics of 50, and the charger loop measured here put its
// strongest lines there (18-30 dB, with the odd ones at 8-19). A median over
// all of them falls among the empty half and reads such a comb as nothing; in
// review, every recording of this hum, filtered to its 100 Hz lines, went
// unreported.
func combScore(p []float64, f0 float64) float64 {
	df := float64(audio.SampleRate) / humFFT
	lo, hi := int(math.Ceil(5/df)), int(20/df)
	var even, odd []float64
	for _, f := range humHarmonics(f0) {
		i := int(math.Round(f / df))
		line := p[i-1] + p[i] + p[i+1]
		var ring []float64
		for d := lo; d <= hi; d++ {
			ring = append(ring, p[i-d], p[i+d])
		}
		db := 10 * math.Log10(line/(3*humMedian(ring)+1e-30)+1e-30)
		if int(math.Round(f/f0))%2 == 0 {
			even = append(even, db)
		} else {
			odd = append(odd, db)
		}
	}
	if len(even) == 0 || len(odd) == 0 {
		return math.Inf(-1)
	}
	return math.Max(humMedian(even), humMedian(odd))
}

func humMedian(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// humFFTPlan is a radix-2 FFT for the meter. phy/ofdm has one, unexported,
// and a diagnostic is no reason to widen that package's public surface.
type humFFTPlan struct {
	n   int
	rev []int
	tw  []complex128
}

func newHumFFT(n int) *humFFTPlan {
	p := &humFFTPlan{n: n, rev: make([]int, n), tw: make([]complex128, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := range p.rev {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		p.rev[i] = r
	}
	for i := range p.tw {
		p.tw[i] = cmplx.Exp(complex(0, -2*math.Pi*float64(i)/float64(n)))
	}
	return p
}

func (p *humFFTPlan) run(x []complex128) {
	for i, j := range p.rev {
		if j > i {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= p.n; size <<= 1 {
		half, step := size/2, p.n/size
		for i := 0; i < p.n; i += size {
			for j, k := i, 0; j < i+half; j, k = j+1, k+step {
				b := x[j+half] * p.tw[k]
				x[j], x[j+half] = x[j]+b, x[j]-b
			}
		}
	}
}
