// Package hum finds hum in received audio: a comb of lines at multiples of a
// mains grid's frequency, or of a generator's, inside the band the modem's
// carriers occupy. It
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
// half of the harmonics, and a 60 Hz grid only at 1500.
//
// A comb on neither grid can be a generator's. A conventional generator's
// governor droops with load: one maker's bulletin, for its 717 and 754 cc
// engines, sets 62.5 Hz at no load and 4 +- 1 Hz less at full load (Champion
// Power Equipment, CPETB7070001, 2015-11-17), so those sets run from about
// 57.5 to 62.5 Hz; a 50 Hz set is assumed to run in proportion, about 48 to
// 52. No generator
// has been recorded here: what follows is measured on synthetic combs, and on
// the recordings kept here, which hold none.
//
// Widening the grid fit to reach one was tried in review and rejected: one
// strong tone hijacked the wider search off a real 50 Hz comb, and a
// 1200-baud AFSK flag preamble read as a comb. So the grid fit stays as it
// is, and every window is fitted a second time, from 44 to 66 Hz, by the mean
// of the harmonics' log power (the number of harmonics in the band changes
// across so wide a span). It names a comb only inside humOffRanges, which
// start at 48 Hz, clear of the modem's own symbol rate (45.98 Hz) and carrier
// spacing (46.875 Hz), and searches wider so that a comb outside them fits to
// itself: searched only inside them, a 42.5 Hz comb was named a 63.08 Hz
// generator's, and searched from 44 Hz no comb from 40 to 47.9 Hz was named
// off the grid in 3200 trials. Close to the grid the grid fit catches part
// of a loud generator comb at its edge, so the second fit takes a window the
// grid fit calls a comb only by offMargin.
//
// The grid fit, for its part, takes a score from any comb that lines up with
// part of the grid, so a window it calls a comb is set aside when the band
// holds as many lines the grid does not account for as lines it does (see
// anotherComb). What still reads as mains and is not: a vowel held steady at
// 102 Hz, and anything even-only within about 0.4 Hz of 100 or 120 Hz, a
// vowel at 100 Hz included, which is a rectifier's ripple to this meter
// (TestHumMeterKnownMisreads).
//
// An off-grid comb is held to more than the grid's rule, because more can
// pass for one:
//   - it must light most harmonics of its half, not just the median: an AFSK
//     flag preamble at a frame's level, fitted at 50.7 Hz, lit only 50-69% of
//     that half in review (its lower quartile -0.9 to 3.9 dB), and from 0.4 s
//     of flags it does so in neighbouring windows;
//   - its odd harmonics must stand too: even ones alone are equally a comb at
//     2*f0, which a vowel held steady near 98-126 Hz is, so a generator's
//     rectifier ripple goes unnamed with it;
//   - it must not be a lower comb seen through its harmonics (lowerComb);
//   - and a window counts only beside another within humOffPairHz.
//
// A report names one comb: two far stations in one span, one on mains and
// one on a generator, are two combs, not one between them (see oneComb).
//
// Measured, against the meter without the second fit: swept from 30 to 130
// Hz in 0.1 Hz steps, two trials at each of three levels, it added no report
// at a fundamental the comb did not have, and the old meter's misnamings went
// entirely at 9, 36 and 55 frequencies, quietest to loudest. At each level it
// named every one of the 206 trials with a comb inside the ranges and more
// than 0.25 Hz from 50 or 60 off the grid at its own fundamental, where the
// old meter named none and misnamed 18, 66 and 106 as mains; combs 0.26-0.42
// Hz off nominal, at four levels, likewise, and combs within 0.2 Hz of it
// stayed mains. 1200-baud AFSK bursts peaking at 3000 to 20000 with 0.25-2.5 s
// of flags, vowels held at 96-130 Hz, a loud tone over a 50 Hz comb and combs
// at 46.875-47.8 Hz gave no off-grid report, and on the 56 recordings kept
// here no window was even a candidate. What it cannot tell from a generator
// is anything else that is a comb: a synthetic chord held in exact tune over
// a root inside the ranges was named as one at that root in review (a
// 2:3:4:5:6 chord over 18 of the 24 roots tried).
//
// On the 55 recordings the grid fit was measured on, 2026-10-07, no window
// without a comb reached 10 dB: 5.9 at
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
	// offs are the windows whose second fit showed a comb on neither grid,
	// oldest first: candidates until a neighbour agrees (see Report).
	offs []humHit
}

// humHit is one window's comb: the grid it fitted to, the fundamental and
// the score, and where in the audio it was.
type humHit struct {
	base  int     // 50 or 60: the grid, or the one an off-grid fit was near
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
	// humOffPairHz is how far apart two neighbouring windows' off-grid
	// fundamentals may lie and still be one comb.
	humOffPairHz = 0.3
	// humOffOverGridDB is how much better an off-grid fit must score to
	// take a window the grid fit also calls a comb (but see offMargin). The
	// grid fit catches part of a generator's comb: 0.5-2 Hz off nominal, at
	// line amplitudes 45-1000, it caught 10-25 dB in review where the comb's
	// own fit scored 27-42.
	humOffOverGridDB = 6.0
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

// score scores the current window on both grids, keeping the better fit if it
// shows a comb, and fits it again off the grid (offGridComb). An off-grid comb
// takes the window instead when the grid fit shows none, or scores
// offMargin below it.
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
	if off, ok := offGridComb(p, idx); ok && (best.score < humHitDB || off.score >= best.score+offMargin(best, off)) {
		h.offs = append(h.offs, off)
		return
	}
	if best.score >= humHitDB && !anotherComb(p, best.f0) {
		h.hits = append(h.hits, best)
	}
}

// anotherComb reports whether a window the grid fit scores as a comb at f0
// holds some other comb instead: whether the lines in the band that no
// harmonic of f0 accounts for are at least as many as the harmonics of f0
// that are lines.
//
// The grid fit takes a score from any comb that lines up with part of the
// grid. One at two thirds of the fundamental has every even harmonic of it,
// one at four thirds every other even one, and one of closely spaced lines
// puts enough of them inside the three bins a harmonic is scored over: before
// this, of true combs swept from 30 to 130 Hz in 0.1 Hz steps
// (TestHumAliasSweep, which prints these counts), 116, 175 and 248 were
// reported as mains at a fundamental they did not have, quietest level to
// loudest (33.3 Hz as 49.94, 40 as 59.98, 47.7 as 59.96, 66.7 as 50.02, 80
// as 59.96), and two combs at once off the grid as a third between them (51
// with 52.5 Hz as 49.90). Such a comb's other lines are still there. In
// those windows the lines left over ran 8 to 38 against 7 to 27 harmonics
// lit; under a comb that is the grid's, 0 to 3 against 14 to 33, even ones
// alone included. Those four ranges were read off with code that was not
// kept, and the sweep does not print them: measure them again before
// leaning on them.
//
// Real hum is less tidy than a synthetic comb, which is why the rule is a
// comparison and not a count: over the 398 recordings kept on 2026-12-27,
// 6,964 windows showed a grid comb, and some of them had a dozen lines over
// and more beside thirty of the grid's. This rule sets aside 7 of them, in
// four recordings, and no recording gained a report, lost one or changed its
// grid. After it the sweep misnames 6, 11 and 12, all of them even-only combs
// a little outside the 0.4 Hz the grid's doubled fundamental reaches, and one
// at 101.9 to 102.0 Hz; all 20 of its combs that are on a grid are named
// right, before and after.
//
// What the rule cost real hum is margin, and in one place a report. A
// report takes two windows, and two kept recordings of a real 50 Hz comb now
// stand at exactly two where they had more:
// hum/2026-11-02-charging/t8/ptt/1-birch-keys-far.wav, from 4 of 79 windows
// to 2, and hum/2026-11-02-charger-out/runs/cout-01/tx-capture-alder.wav, from
// 5 of 697 to 2. Neither lost its report over the whole file. But the radio
// and `sterna levels -detail` ask about a recent span, not the whole file,
// and of the eight hum lines levels prints through the second recording the
// seventh, which read the comb in 3 of 480 windows before the rule, reads
// "hum: none in the last 1m0s" after it; the other seven still name the
// comb, in 2 windows where six of them had 5. A change to the rule is to
// be measured against those two recordings line by line, not per file.
func anotherComb(p []float64, f0 float64) bool {
	df := float64(audio.SampleRate) / humFFT
	lo, hi := int(math.Ceil(5/df)), int(20/df)
	// A line as combHalves scores one: three bins over three times the
	// median bin 5-20 Hz to either side, by humHitDB.
	line := func(i int) bool {
		var ring []float64
		for d := lo; d <= hi; d++ {
			ring = append(ring, p[i-d], p[i+d])
		}
		return 10*math.Log10((p[i-1]+p[i]+p[i+1])/(3*humMedian(ring)+1e-30)+1e-30) >= humHitDB
	}
	// A harmonic owns its bin and two either side: the three it is scored
	// over, and one more for the skirt of a line that is not centred.
	own := map[int]bool{}
	lit, stray := 0, 0
	for _, f := range humHarmonics(f0) {
		i := int(math.Round(f / df))
		if line(i) {
			lit++
		}
		for d := -2; d <= 2; d++ {
			own[i+d] = true
		}
	}
	for i := int(humBandLo / df); i <= int(humBandHi/df); i++ {
		// Local peaks only, so a line is counted once and not at each of
		// the bins it spreads over.
		if !own[i] && p[i] >= p[i-1] && p[i] > p[i+1] && line(i) {
			stray++
		}
	}
	return stray >= lit
}

// offMargin is how much better the off-grid fit off must score to take a
// window the grid fit, best, calls a comb: humOffOverGridDB, or nothing when
// the grid fit stopped at the edge of its search and off lies beyond it on the
// same side, because the grid fit then holds only the near part of a comb
// that is not on the grid. A comb 0.26-0.34 Hz off nominal was named mains at
// that edge in every review trial, its own fit winning by only 1.3-3.1 dB at
// 0.30 Hz off (and by 7.1-8.9 at 0.38).
func offMargin(best, off humHit) float64 {
	d, e := best.f0-float64(best.base), off.f0-float64(best.base)
	if off.base == best.base && math.Abs(d) >= humGridHz-0.01 && d*e > 0 && math.Abs(e) >= humGridHz+0.04-1e-6 {
		return 0
	}
	return humOffOverGridDB
}

// offGridComb fits the window's spectrum p over humOffFit and reports the
// comb it holds on neither grid, if it holds one by every test below.
func offGridComb(p []float64, idx int) (humHit, bool) {
	f0 := fitOffGrid(p, humOffFit)
	base := 50 // the nearer nominal, which the report names it off
	if f0 > 55 {
		base = 60
	}
	if !inOffRanges(f0) || onGrid(f0, base) {
		return humHit{}, false // outside the ranges, or the grid fit's own ground
	}
	even, odd := combHalves(p, f0)
	s := math.Max(humMedian(even), humMedian(odd))
	lit := even
	if humMedian(odd) > humMedian(even) {
		lit = odd
	}
	switch {
	case s < humHitDB:
		return humHit{}, false
	case humQuartile(lit) < humHitDB/2:
		// A comb lights nearly every harmonic in its half; a 1200-baud
		// AFSK flag preamble fitted at 50.7 Hz lit 50-69% of it in review,
		// enough to carry the half's median.
		return humHit{}, false
	case humMedian(odd) < humHitDB/2:
		// Even harmonics alone are equally a comb at 2*f0: a voice held
		// steady near 98-126 Hz is one. A generator's rectifier ripple goes
		// unnamed with it, because nothing here tells the two apart.
		return humHit{}, false
	case lowerComb(p, f0):
		return humHit{}, false
	}
	return humHit{base: base, f0: f0, score: s, at: idx}, true
}

// humQuartile is the lower quartile of v.
func humQuartile(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/4]
}

// lowerComb reports whether a comb fitted at f0 is really one at a lower
// fundamental, f0/2 or 2*f0/3, seen through its harmonics: a comb at f lines
// up with every harmonic of 2f, and with the even ones of 1.5f, which is
// enough for combScore. Each lower comb also has lines that no comb at f0
// has, the harmonics of g = f0/2 or 2*f0/3 that are not harmonics of f0, and
// it is those that decide. A comb at f0 has nothing there, a rectifier's
// even-only one included.
func lowerComb(p []float64, f0 float64) bool {
	df := float64(audio.SampleRate) / humFFT
	lo, hi := int(math.Ceil(5/df)), int(20/df)
	for _, q := range [][2]int{{1, 2}, {2, 3}} { // g = f0*q[0]/q[1]
		g := f0 * float64(q[0]) / float64(q[1])
		var own []float64
		for _, f := range humHarmonics(g) {
			if int(math.Round(f/g))%q[1] == 0 {
				continue // a harmonic of f0 as well: no evidence either way
			}
			i := int(math.Round(f / df))
			var ring []float64
			for d := lo; d <= hi; d++ {
				ring = append(ring, p[i-d], p[i+d])
			}
			own = append(own, 10*math.Log10((p[i-1]+p[i]+p[i+1])/(3*humMedian(ring)+1e-30)+1e-30))
		}
		if len(own) > 0 && humMedian(own) >= humHitDB {
			return true
		}
	}
	return false
}

// humOffFit is the span the second fit searches: wider than humOffRanges, so
// that a comb outside them fits to its own fundamental rather than to a
// partial match inside them.
var humOffFit = [2]float64{44.0, 66.0}

func inOffRanges(f float64) bool {
	for _, r := range humOffRanges {
		if f >= r[0]-1e-9 && f <= r[1]+1e-9 {
			return true
		}
	}
	return false
}

// humGridHz is how far from 50 or 60 Hz the grid fit looks.
const humGridHz = 0.2

// onGrid reports whether f lies on the grid fit's ground around base. The
// fits step in hundredths that floating point does not hold exactly, and a
// fundamental of 59.80 must not read as off the grid it is the edge of.
func onGrid(f float64, base int) bool { return math.Abs(f-float64(base)) <= humGridHz+1e-6 }

// humOffRanges are where the second fit names a comb (it searches humOffFit).
// The 60 Hz range holds the cited bulletin's 57.5-62.5 Hz with about a hertz
// of margin above, and the 50 Hz range is the same assumed in proportion, its
// floor at 48 Hz to stay clear of the modem's own grids. The margin and the
// scaling were chosen in review, not measured or sourced: the bulletin covers
// one maker's 717 and 754 cc engines.
var humOffRanges = [2][2]float64{{48.0, 53.0}, {57.5, 63.6}}

// Report is what the meter heard over a span of its clock.
type Report struct {
	Grid   int     // 50 or 60: the grid with the most windows showing a comb, or the one nearest it
	F0     float64 // the median fundamental fitted in those windows, Hz
	Score  float64 // the median of their scores: line over floor, dB
	Hits   int     // windows that showed the comb
	Scored int     // windows scored in the span, digital silence excluded
	// OffGrid says the comb is on neither mains grid: F0 lies further than
	// humGridHz from Grid, as a generator's does.
	OffGrid bool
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
	for i, x := range h.offs {
		if x.at < from {
			continue
		}
		// Neighbours within the span only, so that what Forget drops
		// before it cannot change the report.
		paired := i > 0 && h.offs[i-1].at == x.at-1 && x.at-1 >= from && math.Abs(h.offs[i-1].f0-x.f0) <= humOffPairHz ||
			i+1 < len(h.offs) && h.offs[i+1].at == x.at+1 && math.Abs(h.offs[i+1].f0-x.f0) <= humOffPairHz
		if paired {
			n[x.base] = append(n[x.base], x)
		}
	}
	for b, xs := range n {
		n[b] = oneComb(xs)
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
	rep.OffGrid = !onGrid(rep.F0, rep.Grid)
	return rep, true
}

// oneComb keeps the largest group of hits whose fundamentals lie within
// 2*humGridHz of the next. Two far stations heard in one minute, one with
// mains hum and one on a generator, are two combs, and a median over both
// named one at a fundamental neither had. Grid hits never lie further apart
// than that, so the group they make is never split.
func oneComb(xs []humHit) []humHit {
	s := append([]humHit(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i].f0 < s[j].f0 })
	var best []humHit
	for i := 0; i < len(s); {
		j := i + 1
		for j < len(s) && s[j].f0-s[j-1].f0 <= 2*humGridHz+1e-6 {
			j++
		}
		if j-i > len(best) {
			best = s[i:j]
		}
		i = j
	}
	return best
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
	k := sort.Search(len(h.offs), func(k int) bool { return h.offs[k].at >= before })
	h.offs = append(h.offs[:0], h.offs[k:]...)
}

// Held is how many scored windows the meter holds, for checking that a meter
// asked to forget did.
func (h *Meter) Held() int { return len(h.loudAt) }

// WindowsIn is how many windows the meter's clock counts in d of audio.
func WindowsIn(d time.Duration) int { return int(d / (time.Second * humHop / audio.SampleRate)) }

// String renders a report for the operator.
func (r Report) String() string {
	if r.OffGrid {
		return fmt.Sprintf("hum: a %.2f Hz comb, on neither mains grid, stands %.0f dB over the noise in the "+
			"modem's band, in %d of %d quarter-second windows. A generator's governor can run that far off "+
			"50 or 60 Hz, so if either station runs from one, start there. It costs the carriers its lines "+
			"fall next to, and it reaches the audio as mains hum does: a charger, a USB lead or a supply "+
			"shared with the radio.",
			r.F0, r.Score, r.Hits, r.Scored)
	}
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

// fitOffGrid finds the fundamental in r, in 0.02 Hz steps, whose harmonics
// carry the most power by the mean of their logarithms. The logarithms are
// taken once, for the bins the band's harmonics can reach: there are a
// thousand candidates and thirty-odd harmonics each.
func fitOffGrid(p []float64, r [2]float64) float64 {
	df := float64(audio.SampleRate) / humFFT
	lp := make([]float64, int(math.Round(humBandHi/df))+1)
	for i := int(humBandLo/df) - 1; i < len(lp); i++ {
		lp[i] = math.Log(p[i] + 1e-30)
	}
	best, bestMean := r[0], math.Inf(-1)
	for i := 0; ; i++ {
		c := r[0] + 0.02*float64(i)
		if c > r[1]+1e-9 {
			break
		}
		var sum float64
		n := 0
		for k := math.Ceil(humBandLo / c); k*c <= humBandHi; k++ { // humHarmonics, unallocated
			sum += lp[int(math.Round(k*c/df))]
			n++
		}
		if m := sum / float64(n); m > bestMean {
			best, bestMean = c, m
		}
	}
	return best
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
	for c := base - humGridHz; c <= base+humGridHz+1e-9; c += 0.02 {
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
	even, odd := combHalves(p, f0)
	if len(even) == 0 || len(odd) == 0 {
		return math.Inf(-1)
	}
	return math.Max(humMedian(even), humMedian(odd))
}

// combHalves is each harmonic's line over its floor, in dB, as combScore
// takes it, the even harmonics and the odd ones apart.
func combHalves(p []float64, f0 float64) (even, odd []float64) {
	df := float64(audio.SampleRate) / humFFT
	lo, hi := int(math.Ceil(5/df)), int(20/df)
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
	return even, odd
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
