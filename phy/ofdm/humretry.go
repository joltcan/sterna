package ofdm

// The hum retry: a frame whose header decoded and whose payload did not is
// demodulated again with the mains hum taken out of its audio.
//
// Mains hum reaches a receiver through a ground loop or a cable that picks up
// the field, as a comb of 50 or 60 Hz harmonics that sits under every symbol
// and inside the occupied band, where no filter ahead of the FFT can take it
// without the carriers. On 2026-10-07 one station's charging radio and AIOC
// lead put such a comb under the far carrier, and QAM64-3/4 lost five of its
// twelve data frames to it.
//
// Fitting the comb needs the modem's own signal out of the way first, or the
// fit takes the carriers' energy at the harmonics for hum. After a payload
// failure everything the transmitter sent is known or nearly known: the
// preamble and the pilots outright, every block whose CRC passed exactly, and
// the failed blocks as the Viterbi decoder's best guess, re-encoded. The frame
// is rebuilt from that through the modulator's own interleaver and
// clip-and-refilter, put through the channel, timing and gain the demodulator
// measured, and taken away from the audio. What is left is noise and whatever
// does not belong to the modem. The comb is coherent across the whole frame
// and the decision errors are not, so a comb fitted to that residual is the
// hum, and it is subtracted from the audio the demodulator then reads again.
// A frame is delivered only on its block CRCs, as every frame is; the retry is
// one more look of the kind the scan already takes whenever it re-reads a
// frame.
//
// Chosen on 2026-10-07 from four cancellers, scored on 25 of the stations'
// recordings read at the anyradio profile (20 of them carry its frames) and
// five at the dataport profile. At anyradio undecodable frames went from 26
// to 7 and frames delivered from 150 to 169, nothing decoded before was lost
// on any recording, and the dataport five kept their counts. A blind fit to
// the raw audio did as well on that corpus (170 and 8); this one costs
// nothing until a frame has already died.

import (
	"bytes"
	"math"
	"math/cmplx"
	"slices"
	"sort"

	"github.com/joltcan/sterna/phy"
)

const (
	// humGate is the comb score, in dB, a residual must reach before the
	// frame is demodulated again. Below it there is no hum worth the re-run:
	// the frame died of something else. Measured: 299 frames that white noise
	// alone killed, QPSK-, QAM16- and QAM64-3/4, scored -0.4 to 5.8 dB, and
	// the passes that recovered frames on the stations' recordings scored 9.8
	// to 25.4. A noise-only frame that does reach the gate, about one in a
	// thousand on synthetic noise, costs a wasted pass and nothing else.
	humGate = 8.0
	// humPasses bounds the refits. Each pass rebuilds the frame from the
	// decisions the one before it made, so a pass that turns no failed block
	// into a passing one ends the retry: neither the decisions nor the comb
	// fitted through them will get any better.
	humPasses = 3
	// humSearchHz is how far either side of 50 or 60 Hz the fundamental is
	// looked for. The frames recovered on the stations' recordings fitted
	// fundamentals from 49.84 to 50.05 Hz.
	humSearchHz = 0.24
)

// humGrids are the mains frequencies the fit chooses between.
var humGrids = [...]float64{50, 60}

// humState is the receiver's retry state.
type humState struct {
	// off, set only by tests, makes the receiver behave as if the retry did
	// not exist.
	off bool
	// last is the attempt demod has just failed, kept for decodeBurst to
	// retry; again is the first look at the frame being re-read, while it is.
	last, again *humFrame
	// tried holds the absolute starts of frames retried in vain, so the scan's
	// later looks at the same frame do not pay for the retry again.
	tried []int64
	// reruns counts the demodulator's second looks, and peek is shown each
	// first look before its retry; both for the tests.
	reruns int
	peek   func(*humFrame)
	// tx is the modulator the reconstruction runs, made on first use, and
	// buf its FFT workspace.
	tx  *Waveform
	buf []complex128
}

// humSym is what demod's second data pass measured on one symbol.
type humSym struct {
	p      int     // where the symbol's cyclic prefix was taken to start
	sl, ic float64 // the residual timing slope and common phase, as demod rotated by them
	gain   complex128
}

// humFrame is a failed attempt: what the reconstruction needs, and what the
// attempt measured, which stands as the frame's measurement whatever the
// retry does (see humRetry).
type humFrame struct {
	start, hdrNudge  int
	h                []complex128
	mode             int // the header's index into Modes
	md               Mode
	length, nb, nsym int
	sym              []humSym
	coded            []float64 // deinterleaved, descrambled LLRs
	payload          []byte    // passing blocks in place, zeros elsewhere
	ok               []bool

	snd                  phy.Sounding
	ppm, ppmCoarse, step float64
	mer                  []float64
	snrDB                float64
	blocks               BlockStatus
}

// humRetry is called by decodeBurst after demod has read a frame's header and
// failed its payload. x is the audio demod read, with the carrier offset cfo
// already taken out (see fitComb for what that does to the hum).
//
// Whatever the retry decides, the frame's measurements are the first look's:
// the hum is part of the path the frame crossed, and the path report and the
// probe answer are where an operator learns that a lead needs fixing. A
// cleaned figure would hide what the hum warning names. The retry contributes
// only its verdict — a delivered frame, its blocks — and no sounding of its
// own when it fails (see emitSounding).
func (r *Rx) humRetry(x []float64, cfo float64) []byte {
	first := r.hum.last
	r.hum.last = nil
	at := r.attemptAt
	if slices.ContainsFunc(r.hum.tried, func(f int64) bool { return f > at-symLen && f < at+symLen }) {
		return nil
	}
	if r.hum.peek != nil {
		r.hum.peek(first)
	}
	needRel, needBody, notYet, hdrRead, refBuried := r.needRel, r.needBody, r.notYet, r.hdrRead, r.refBuried

	c := first
	best := countOK(c.ok)
	var p []byte
	r.hum.again = first
	for pass := 0; pass < humPasses; pass++ {
		cb := r.fitComb(r.humResidual(x, c), cfo)
		if cb.amps == nil || cb.score < humGate {
			break
		}
		lo := max(0, c.start-symLen)
		hi := min(len(x), c.start+(4+c.nsym+1)*symLen)
		r.hum.reruns++
		p = r.demod(subtractComb(x, lo, hi, cb.freqs, cb.amps), first.start, cfo)
		if p != nil || r.hum.last == nil {
			break
		}
		n := countOK(r.hum.last.ok)
		if n <= best {
			break
		}
		best, c = n, r.hum.last
	}
	r.hum.again, r.hum.last = nil, nil

	r.ppm, r.ppmCoarse, r.timingStep = first.ppm, first.ppmCoarse, first.step
	r.mer, r.snrDB = first.mer, first.snrDB
	if p == nil {
		// The same header over the same audio: the scan's books stand as the
		// first look left them.
		r.needRel, r.needBody, r.notYet, r.hdrRead, r.refBuried = needRel, needBody, notYet, hdrRead, refBuried
		r.blocks = first.blocks
		r.hum.tried = append(r.hum.tried, at)
	}
	return p
}

// agrees reports whether a payload the retry decoded is this frame's: every
// block that passed the first look must decode to the same bytes. A retry
// that passes its block CRCs with a block read differently has passed one by
// chance, which is rare at CRC-16 but costs nothing to refuse; the header is
// held to the same rule in demod. A bad decode must be silent, never wrong.
func (c *humFrame) agrees(payload []byte) bool {
	for b, ok := range c.ok {
		if ok && !bytes.Equal(payload[b*blockBytes:(b+1)*blockBytes], c.payload[b*blockBytes:(b+1)*blockBytes]) {
			return false
		}
	}
	return true
}

func countOK(ok []bool) int {
	n := 0
	for _, v := range ok {
		if v {
			n++
		}
	}
	return n
}

// humCodedBits rebuilds the frame's coded bit stream: a passing block exactly,
// a failed one as the Viterbi decoder's decision re-encoded, which is right
// wherever the decoder corrected the channel and wrong in bursts where it did
// not.
func humCodedBits(c *humFrame) []uint8 {
	md := c.md
	cpb := codedBitsPerBlock(md.Rate34)
	ib := infoBitsPadded(md.Rate34)
	out := make([]uint8, 0, c.nb*cpb)
	for b := 0; b < c.nb; b++ {
		if c.ok[b] {
			out = append(out, encodeBlock(c.payload[b*blockBytes:(b+1)*blockBytes], md.Rate34)...)
			continue
		}
		llr := c.coded[b*cpb : (b+1)*cpb]
		info := viterbi(depuncture(llr, motherBits(md.Rate34), md.Rate34))
		bits := make([]uint8, ib)
		copy(bits[:(blockBytes+2)*8], info)
		out = append(out, puncture(convEncode(bits), md.Rate34)...)
	}
	return out
}

// humTxCarriers returns the carriers the transmitter put on the air for one
// frequency-domain symbol: what the modulator's clip-and-refilter left of it,
// read back. At the dense modes' thresholds the clipping is a measurable part
// of what the receiver hears, and leaving it out leaves it in the residual.
func (r *Rx) humTxCarriers(fd []complex128, clipThr float64) []complex128 {
	t := r.hum.tx.symbolTime(fd, clipThr)
	b := r.hum.buf
	for i := 0; i < fftN; i++ {
		b[i] = complex(t[cpLen+i], 0)
	}
	r.plan.run(b, false)
	out := make([]complex128, r.prof.nCar)
	copy(out, b[r.prof.carLo:r.prof.carHi+1])
	return out
}

// humWin is the residual over one FFT window of the frame.
type humWin struct {
	at  int       // the window's first sample in x
	res []float64 // the received audio less the reconstruction
}

// humResidual rebuilds every symbol of the frame as it was received and
// returns the residual over each FFT window.
func (r *Rx) humResidual(x []float64, c *humFrame) []humWin {
	if r.hum.tx == nil {
		r.hum.tx = &Waveform{prof: r.prof, plan: newFFT(fftN)}
		r.hum.buf = make([]complex128, fftN)
	}
	md := c.md
	r.hum.tx.mode = md
	clipThr := clipThreshold(md.Bits)
	per := r.prof.nData * md.Bits
	grid := interleaveGrid(humCodedBits(c), c.nsym, per)

	var wins []humWin
	// window takes the expected carriers at the window whose cyclic prefix
	// starts at p, scales them by the one complex gain that best fits the
	// received carriers — which absorbs what the per-symbol measurements
	// left over, and is all the preamble symbols have — and keeps the audio
	// less their waveform.
	window := func(p int, exp []complex128) {
		s := p + cpLen/2
		if s < 0 || s+fftN > len(x) {
			return
		}
		b := r.hum.buf
		for i := 0; i < fftN; i++ {
			b[i] = complex(x[s+i], 0)
		}
		r.plan.run(b, false)
		var num complex128
		var den float64
		for i, e := range exp {
			num += b[r.prof.carLo+i] * cmplx.Conj(e)
			den += real(e)*real(e) + imag(e)*imag(e)
		}
		if den > 0 {
			g := num / complex(den, 0)
			for i := range exp {
				exp[i] *= g
			}
		}
		clear(b)
		for i, e := range exp {
			k := r.prof.carLo + i
			b[k] = e
			b[fftN-k] = cmplx.Conj(e)
		}
		r.plan.run(b, true)
		res := make([]float64, fftN)
		for i := range res {
			res[i] = x[s+i] - real(b[i])
		}
		wins = append(wins, humWin{at: s, res: res})
	}
	through := func(tx []complex128) []complex128 {
		for i := range tx {
			tx[i] *= c.h[i]
		}
		return tx
	}

	// The preamble: sync, the reference pair and the header, all known.
	window(c.start, through(r.humTxCarriers(r.prof.syncFD, clipThr)))
	ref := r.humTxCarriers(r.prof.refFD, clipThr)
	window(c.start+symLen, through(slices.Clone(ref)))
	window(c.start+2*symLen, through(ref))
	window(c.start+3*symLen+c.hdrNudge, through(r.humTxCarriers(r.hum.tx.headerSymbol(c.length), clipThr)))

	fd := make([]complex128, fftN)
	for s := 0; s < c.nsym; s++ {
		fillDataSymbol(fd, r.prof, md, grid, s)
		exp := r.humTxCarriers(fd, clipThr)
		sy := c.sym[s]
		for i := range exp {
			rot := cmplx.Exp(complex(0, sy.sl*float64(r.prof.carLo+i)+sy.ic))
			exp[i] *= c.h[i] * rot * sy.gain
		}
		window(sy.p, exp)
	}
	return wins
}

// comb is a fitted mains comb: its fundamental, the lines to subtract as
// frequencies in the audio and complex amplitudes (a - jb for a*cos + b*sin),
// and its score in dB.
type comb struct {
	f0    float64
	freqs []float64
	amps  []complex128
	score float64
}

// fitComb fits a mains comb to the residual windows: the fundamental within
// humSearchHz of 50 or of 60 Hz, then each harmonic's amplitude and phase by
// least squares over every residual sample. The score is each line's power
// over the residual's half way to the next line, the median over the even
// harmonics or over the odd ones, whichever is higher — as internal/hum scores
// a recording, and for its reason: a rectifier's 100 Hz ripple puts all its
// power in the even harmonics.
func (r *Rx) fitComb(wins []humWin, cfo float64) comb {
	if len(wins) < 2 {
		return comb{}
	}
	df := float64(sampleRate) / fftN
	// The occupied band and four bins either side, where a line still leaks
	// into the edge carriers. The 120 Hz floor binds on no profile today; it
	// keeps the fit off the first two harmonics.
	fLo := math.Max(120, float64(r.prof.carLo-4)*df)
	fHi := float64(r.prof.carHi+4) * df
	// Taking the carrier offset out moved every line in x by -cfo, the hum's
	// with the rest, so a comb that joined the audio after the offset arose —
	// pickup at this station, or on a path that shifts no audio tone — lies
	// at m*f0-cfo. One that rode the far station's audio through a path that
	// shifted both was moved back to m*f0. The receiver cannot tell which,
	// so both are tried. With hum on the far audio and a 3 Hz shift, the
	// first guess alone saved none of eight DataPort frames the hum killed.
	//
	// Within a grid the two are told apart by the total power their lines
	// gather, not by the median the grids are compared on: a fundamental
	// nudged off true lines the middle harmonics up under the wrong
	// placement, which leaves the median where it was and costs only the
	// outer lines. Measured on a frame whose offset estimate read 0.57 Hz on
	// audio with none, the median preferred the wrong placement by 0.006 dB
	// and the frame was lost.
	shifts := []float64{cfo}
	if math.Abs(cfo) > 1e-3 {
		shifts = append(shifts, 0)
	}
	best, shift := math.Inf(-1), cfo
	var cb comb
	for _, g := range humGrids {
		gf, gstat, gpow, gsh := 0.0, math.Inf(-1), math.Inf(-1), cfo
		for _, sh := range shifts {
			if f, stat, pow := searchFundamental(wins, g, sh, fLo, fHi); pow > gpow {
				gf, gstat, gpow, gsh = f, stat, pow, sh
			}
		}
		if gstat > best {
			best, cb.f0, shift = gstat, gf, gsh
		}
	}
	if math.IsInf(best, -1) {
		return comb{}
	}
	f0 := cb.f0
	var even, odd []float64
	for m := math.Ceil((fLo + shift) / f0); m*f0-shift <= fHi; m++ {
		f := m*f0 - shift
		a, p := lineLS(wins, f)
		cb.freqs = append(cb.freqs, f)
		cb.amps = append(cb.amps, a)
		var mid complex128
		for _, w := range wins {
			mid += goertzelAt(w.res, w.at, 2*math.Pi*((m+0.5)*f0-shift)/sampleRate)
		}
		db := 10 * math.Log10((p+1e-30)/(real(mid)*real(mid)+imag(mid)*imag(mid)+1e-30))
		if int(m)%2 == 0 {
			even = append(even, db)
		} else {
			odd = append(odd, db)
		}
	}
	cb.score = math.Inf(-1)
	for _, v := range [][]float64{even, odd} {
		if len(v) > 0 {
			cb.score = math.Max(cb.score, median(v))
		}
	}
	return cb
}

// goertzelAt returns the sum over n of x[n]*exp(-j*om*(at+n)): one line's
// content in a window, referred to the frame's sample clock so that windows
// add coherently.
func goertzelAt(x []float64, at int, om float64) complex128 {
	cw := 2 * math.Cos(om)
	var s1, s2 float64
	for _, v := range x {
		s1, s2 = v+cw*s1-s2, s1
	}
	sn, cs := math.Sincos(om)
	y := complex(s1-cs*s2, sn*s2) // the sum of r[n]*exp(+j*om*(L-1-n))
	sa, ca := math.Sincos(-om * float64(at+len(x)-1))
	return y * complex(ca, sa)
}

// searchFundamental finds the fundamental near g whose harmonics, at m*f0-cfo,
// carry the most coherent residual power, and returns it with the median of
// its lines' log power and with their total power. The two grids are compared
// on the median: both line sets sample the same band, so with no comb in it
// both sit on the same floor.
func searchFundamental(wins []humWin, g, cfo, fLo, fHi float64) (f0, stat, power float64) {
	var ms []float64
	for m := math.Ceil((fLo + cfo) / g); m*g-cfo <= fHi; m++ {
		ms = append(ms, m)
	}
	if len(ms) < 2 {
		return g, math.Inf(-1), math.Inf(-1)
	}
	// z[j][b] is window b heterodyned at harmonic j of the nominal grid. A
	// fundamental off by d moves harmonic m by m*d, which from window to
	// window is only a rotation, so each candidate costs a few complex
	// multiplies per window rather than another pass over the audio.
	nb := len(wins)
	z := make([][]complex128, len(ms))
	tb := make([]float64, nb)
	for b, w := range wins {
		tb[b] = float64(w.at) + float64(len(w.res)-1)/2
	}
	for j, m := range ms {
		z[j] = make([]complex128, nb)
		om := 2 * math.Pi * (m*g - cfo) / sampleRate
		for b, w := range wins {
			z[j][b] = goertzelAt(w.res, w.at, om)
		}
	}
	pw := make([]float64, len(ms))
	acc := make([]complex128, len(ms))
	eval := func(d float64) []float64 {
		clear(acc)
		for b := 0; b < nb; b++ {
			th := -2 * math.Pi * d * tb[b] / sampleRate
			s, c := math.Sincos(th)
			u := complex(c, s)
			s, c = math.Sincos(th * ms[0])
			p := complex(c, s)
			for j := range ms {
				acc[j] += z[j][b] * p
				p *= u
			}
		}
		for j, a := range acc {
			pw[j] = real(a)*real(a) + imag(a)*imag(a)
		}
		return pw
	}
	total := func(d float64) float64 {
		var s float64
		for _, p := range eval(d) {
			s += p
		}
		return s
	}
	// A coarse sweep, then a fine one around its best.
	bestD, bestS := 0.0, math.Inf(-1)
	try := func(d float64) {
		if s := total(d); s > bestS {
			bestD, bestS = d, s
		}
	}
	for k := -120; k <= 120; k++ {
		try(float64(k) * humSearchHz / 120)
	}
	for k, c := -10, bestD; k <= 10; k++ {
		try(c + float64(k)*0.0002)
	}
	lp := make([]float64, len(ms))
	for j, p := range eval(bestD) {
		lp[j] = math.Log(p + 1e-30)
	}
	return g + bestD, median(lp), bestS
}

// median is the middle of v, or the mean of its two middle values. Not
// medianOf, which takes the upper of the two: the gate was measured with
// this one.
func median(v []float64) float64 {
	s := slices.Clone(v)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// lineLS fits a*cos + b*sin at f to every residual sample, exactly — the
// windows leave gaps between them, so the two are not quite orthogonal over
// the samples — and returns a - jb with the line's coherent power.
func lineLS(wins []humWin, f float64) (complex128, float64) {
	om := 2 * math.Pi * f / sampleRate
	var x complex128 // the sum of r*exp(-j*theta)
	var g complex128 // the sum of exp(+j*2*theta)
	var n float64
	e2 := cmplx.Exp(complex(0, 2*om))
	for _, w := range wins {
		x += goertzelAt(w.res, w.at, om)
		l := len(w.res)
		s, c := math.Sincos(2 * om * float64(w.at))
		if cmplx.Abs(1-e2) > 1e-12 {
			g += complex(c, s) * (1 - cmplx.Pow(e2, complex(float64(l), 0))) / (1 - e2)
		} else {
			g += complex(c, s) * complex(float64(l), 0)
		}
		n += float64(l)
	}
	scc := n/2 + real(g)/2
	sss := n/2 - real(g)/2
	scs := imag(g) / 2
	src, srs := real(x), -imag(x)
	det := scc*sss - scs*scs
	if det <= 0 {
		return 0, 0
	}
	a := (src*sss - srs*scs) / det
	b := (srs*scc - src*scs) / det
	return complex(a, -b), real(x)*real(x) + imag(x)*imag(x)
}

// subtractComb returns a copy of x with the comb taken out over [lo, hi).
// Each line runs as a two-term recursion, restarted from the exact value every
// 1024 samples so that rounding cannot accumulate across a long frame.
func subtractComb(x []float64, lo, hi int, freqs []float64, amps []complex128) []float64 {
	out := slices.Clone(x)
	for j, f := range freqs {
		om := 2 * math.Pi * f / sampleRate
		cw := 2 * math.Cos(om)
		a, b := real(amps[j]), -imag(amps[j])
		at := func(n int) float64 {
			s, c := math.Sincos(om * float64(n))
			return a*c + b*s
		}
		for n0 := lo; n0 < hi; n0 += 1024 {
			n1 := min(hi, n0+1024)
			c0, c1 := at(n0), at(n0+1)
			out[n0] -= c0
			if n0+1 < n1 {
				out[n0+1] -= c1
			}
			for n := n0 + 2; n < n1; n++ {
				c0, c1 = c1, cw*c1-c0
				out[n] -= c1
			}
		}
	}
	return out
}
