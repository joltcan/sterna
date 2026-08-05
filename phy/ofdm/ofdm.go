package ofdm

// sterna-OFDM prototype: a high-rate waveform for the FM audio channel.
//
// Numerology (see README for the reasoning):
//
//	sample rate     48000 Hz, mono, int16
//	FFT size        1024  -> subcarrier spacing exactly 46.875 Hz
//	useful symbol   21.33 ms
//	cyclic prefix   20 samples = 0.42 ms = 1.95% of the useful symbol
//	symbol period   1044 samples = 21.75 ms, 45.98 baud
//	carriers        bins 8..57 => 375.0 .. 2671.9 Hz, 2343.75 Hz occupied
//	preamble        4 symbols = 87 ms (sync, 2 x reference, header)
//
// The whole modem runs real-valued at 48 kHz. The IFFT is filled with
// Hermitian symmetry so the time domain is real by construction: no
// interpolator, no image filter, no complex baseband, and no place for a
// mixer to introduce error. Widening to the 6-8 kHz profile is the single
// constant carHi below.

import (
	"sterna/phy"

	"errors"
	"math"
	"math/cmplx"
	"time"
)

const (
	sampleRate = 48000
	fftN       = 1024
	cpLen      = 20
	symLen     = fftN + cpLen
	carLo      = 8  // 375.0 Hz
	carHi      = 57 // 2671.875 Hz  -- raise for the 6-8 kHz wide profile
	nCar       = carHi - carLo + 1
	rampLen    = 192 // 4 ms raised-cosine burst edges

	// txPeak is the int16 peak the burst is scaled to. Deliberately well below
	// full scale: the harness's real-mixer frequency offset multiplies by up to
	// 2, and clipping in the simulator would be an artefact of the simulator
	// rather than of the waveform. A real transmitter would instead normalise
	// to the radio's deviation limit.
	txPeak = 13000
)

// clipOverride lets the calibration test sweep the clipper; -1 uses the mode's
// own threshold.
var clipOverride float64 = -1

// pilotStride puts a pilot on every 7th carrier: 8 pilots, 42 data cells.
const pilotStride = 7

var isPilot [nCar]bool
var dataCells []int

func init() {
	for i := 0; i < nCar; i++ {
		if i%pilotStride == 0 || i == nCar-1 {
			isPilot[i] = true
		}
	}
	for i := 0; i < nCar; i++ {
		if !isPilot[i] {
			dataCells = append(dataCells, i)
		}
	}
}

func nData() int { return len(dataCells) }

// ---- constellations ----

type constellation struct {
	bits   int
	points []complex128
}

func grayPAM(bits int) []float64 {
	m := 1 << bits
	pts := make([]float64, m)
	for i := 0; i < m; i++ {
		g := i ^ (i >> 1)
		pts[g] = float64(2*i - m + 1)
	}
	return pts
}

func newConstellation(bits int) *constellation {
	c := &constellation{bits: bits}
	if bits == 1 {
		c.points = []complex128{1, -1}
		return c
	}
	h := bits / 2
	pam := grayPAM(h)
	m := 1 << bits
	c.points = make([]complex128, m)
	var p float64
	for s := 0; s < m; s++ {
		i := s >> h
		q := s & ((1 << h) - 1)
		v := complex(pam[i], pam[q])
		c.points[s] = v
		p += real(v)*real(v) + imag(v)*imag(v)
	}
	sc := complex(math.Sqrt(float64(m)/p), 0)
	for s := range c.points {
		c.points[s] *= sc
	}
	return c
}

// constCache is built once at start-up rather than filled lazily.
//
// A map written on first use is a data race the moment two receivers run in
// different goroutines, which is the normal case: a station demodulating while
// it prepares a transmission. Every constellation the mode table can ask for is
// known in advance and costs microseconds, so there is nothing to defer.
var constCache = func() map[int]*constellation {
	m := map[int]*constellation{}
	for _, bits := range []int{1, 2, 4, 6, 8} {
		m[bits] = newConstellation(bits)
	}
	return m
}()

func constFor(bits int) *constellation {
	if c, ok := constCache[bits]; ok {
		return c
	}
	// A mode outside the table: build it, but do not publish it.
	return newConstellation(bits)
}

// ---- modes ----

// Mode is one rung of the rate ladder.
type Mode struct {
	Name   string
	Bits   int  // bits per cell
	Rate34 bool // false = rate 1/2, true = punctured to 3/4
}

// Modes is the ladder, lowest first. QAM256 is included so the table shows
// where the FM distortion floor actually stops us rather than asserting it.
var Modes = []Mode{
	{"BPSK-1/2", 1, false},
	{"QPSK-1/2", 2, false},
	{"QPSK-3/4", 2, true},
	{"QAM16-1/2", 4, false},
	{"QAM16-3/4", 4, true},
	{"QAM64-1/2", 6, false},
	{"QAM64-3/4", 6, true},
	{"QAM256-3/4", 8, true},
}

func modeByName(n string) (int, Mode, bool) {
	for i, m := range Modes {
		if m.Name == n {
			return i, m, true
		}
	}
	return 0, Mode{}, false
}

// blocksFor picks a payload size that keeps the frame near one second, so
// every mode carries the same preamble overhead fraction and the throughput
// column compares like with like.
func (m Mode) Blocks() int {
	bitsPerSym := nData() * m.Bits
	n := 46 * bitsPerSym / codedBitsPerBlock(m.Rate34)
	if n < 1 {
		n = 1
	}
	if n > 40 {
		n = 40
	}
	return n
}

// ---- reference sequences ----

// mls is a maximum-length sequence generator, the same idea aicodix uses for
// its preamble: flat spectrum, sharp autocorrelation, and cheap to regenerate
// at the receiver.
type mls struct{ reg uint32 }

func newMLS(seed uint32) *mls { return &mls{reg: seed} }

func (m *mls) next() float64 {
	b := m.reg & 1
	fb := ((m.reg >> 0) ^ (m.reg >> 1) ^ (m.reg >> 3) ^ (m.reg >> 12)) & 1
	m.reg = (m.reg >> 1) | (fb << 15)
	if b == 0 {
		return 1
	}
	return -1
}

// syncSeq is the Schmidl-Cox symbol: energy on even carriers only, so the
// 1024-sample symbol is two identical 512-sample halves.
func syncSeq() []complex128 {
	fd := make([]complex128, fftN)
	g := newMLS(0x1234)
	for i := 0; i < nCar; i++ {
		k := carLo + i
		v := g.next()
		if k%2 != 0 {
			continue
		}
		fd[k] = complex(v*math.Sqrt2, 0)
	}
	return fd
}

// refSeq is the channel-estimation symbol: BPSK on every carrier.
func refSeq() []complex128 {
	fd := make([]complex128, fftN)
	g := newMLS(0x4321)
	for i := 0; i < nCar; i++ {
		fd[carLo+i] = complex(g.next(), 0)
	}
	return fd
}

// pilotVal is the BPSK pilot for carrier i of data symbol s. It changes with
// the symbol index so the pilots do not sum into a set of standing tones.
func pilotVal(i, s int) float64 {
	// Multiply in uint32 rather than in int and truncate. The constant is
	// 0x9E3779B1, which does not fit in a 32-bit int, so `i*2654435761` is a
	// compile error on every 32-bit target — and armv7 and windows/386 are
	// both targets. The result is identical on a 64-bit build: truncating a
	// 64-bit product to 32 bits and wrapping a 32-bit product agree for
	// non-negative operands, and these are symbol and carrier indices.
	x := uint32(i)*2654435761 ^ uint32(s+1)*40503 //nolint:gosec // indices are non-negative
	x ^= x >> 13
	x *= 0x5bd1e995
	x ^= x >> 15
	if x&1 == 0 {
		return 1
	}
	return -1
}

// ---- modulator ----

// Waveform implements the phy Modem interface.
var _ phy.Modem = (*Waveform)(nil)

type Waveform struct {
	mode   Mode
	plan   *fftPlan
	blocks int
	// modeIdx is the current rung on the Modes ladder; ceil is where the
	// waveform was constructed, and stepping never goes above it — the
	// operator's -mode is a ceiling, not a suggestion, because the operator
	// knows what the far station's hardware can demodulate in real time and
	// the ladder does not.
	modeIdx int
	ceil    int
}

// New builds a modem for one mode of the ladder.
func NewWaveform(modeName string) (*Waveform, error) {
	mi, m, ok := modeByName(modeName)
	if !ok {
		return nil, errors.New("unknown mode " + modeName)
	}
	return &Waveform{mode: m, plan: newFFT(fftN), blocks: m.Blocks(), modeIdx: mi, ceil: mi}, nil
}

// SetPayloadBlocks overrides the default frame size, in 32-byte blocks. The
// link layer owns this trade: longer frames amortise the 87 ms preamble but
// lengthen the ARQ turnaround and give the sample clock longer to drift.
func (w *Waveform) SetPayloadBlocks(n int) {
	if n > 0 && n <= 127 {
		w.blocks = n
	}
}

func (w *Waveform) Name() string    { return "sterna-ofdm/" + w.mode.Name }
func (w *Waveform) SampleRate() int { return sampleRate }
func (w *Waveform) MaxPayload() int { return w.blocks * blockBytes }
func (w *Waveform) Mode() Mode      { return w.mode }

// TxMode, StepDown and StepUp let the link layer walk the mode ladder at
// runtime. No coordination with the far station is needed: every frame's
// header names its own mode, and the receiver demodulates what the header
// says rather than what it was configured with — so a retransmission can go
// out a rung lower than the transmission it repeats.
//
// The payload capacity does not move when the mode does: blocks was fixed at
// construction, so MaxPayload is constant across steps and only the airtime
// changes. That is deliberate — a cap that shrank mid-session would strand
// frames already accepted at the old size.
//
// Not safe for concurrent use with Modulate or FrameDuration: stepping
// belongs to the one goroutine that transmits, which is how the ARQ session
// drives it.
func (w *Waveform) TxMode() string { return w.mode.Name }

// StepDown moves one rung toward BPSK-1/2. It reports false at the floor.
func (w *Waveform) StepDown() bool {
	if w.modeIdx == 0 {
		return false
	}
	w.modeIdx--
	w.mode = Modes[w.modeIdx]
	return true
}

// StepUp moves one rung back toward the constructed mode. It reports false
// at that ceiling, and can never exceed it.
func (w *Waveform) StepUp() bool {
	if w.modeIdx >= w.ceil {
		return false
	}
	w.modeIdx++
	w.mode = Modes[w.modeIdx]
	return true
}

// NewReceiver satisfies the phy.Modem interface.
func (w *Waveform) NewReceiver() phy.Receiver { return w.NewRx() }

// NewRx returns the concrete receiver, which exposes the measurement hooks the
// rate ladder needs (per-carrier MER, clock estimate, per-block status).
func (w *Waveform) NewRx() *Rx { return newReceiver() }

func (w *Waveform) nSymbolsFor(n int) int {
	nb := (n + blockBytes - 1) / blockBytes
	if nb == 0 {
		nb = 1
	}
	total := nb * codedBitsPerBlock(w.mode.Rate34)
	per := nData() * w.mode.Bits
	return (total + per - 1) / per
}

func (w *Waveform) FrameDuration(n int) time.Duration {
	sym := 4 + w.nSymbolsFor(n)
	s := float64(sym*symLen+2*rampLen) / sampleRate
	return time.Duration(s * float64(time.Second))
}

// symbolTime converts a frequency-domain symbol into 1044 real samples,
// with PAPR-limiting clip-and-refilter applied to the useful part.
func (w *Waveform) symbolTime(fd []complex128, clipTo float64) []float64 {
	buf := make([]complex128, fftN)
	for k := carLo; k <= carHi; k++ {
		buf[k] = fd[k]
		buf[fftN-k] = cmplx.Conj(fd[k])
	}
	w.plan.run(buf, true)
	td := make([]float64, fftN)
	for i := range td {
		td[i] = real(buf[i])
	}
	if clipTo > 0 {
		td = clipFilter(w.plan, td, clipTo, 3)
	}
	out := make([]float64, symLen)
	copy(out, td[fftN-cpLen:])
	copy(out[cpLen:], td)
	return out
}

// clipFilter is iterative clipping and out-of-band refiltering: the cheapest
// PAPR control that does not need side information. Each pass clips the peaks
// then throws away the splatter the clipping created, which puts a little of
// the peak back; three passes gets most of the available reduction.
func clipFilter(p *fftPlan, td []float64, thr float64, iters int) []float64 {
	var rms float64
	for _, v := range td {
		rms += v * v
	}
	rms = math.Sqrt(rms / float64(len(td)))
	if rms == 0 {
		return td
	}
	lim := thr * rms
	work := append([]float64(nil), td...)
	for it := 0; it < iters; it++ {
		clipped := false
		for i, v := range work {
			if v > lim {
				work[i] = lim
				clipped = true
			} else if v < -lim {
				work[i] = -lim
				clipped = true
			}
		}
		if !clipped {
			break
		}
		buf := make([]complex128, fftN)
		for i, v := range work {
			buf[i] = complex(v, 0)
		}
		p.run(buf, false)
		for k := 0; k < fftN; k++ {
			kk := k
			if kk > fftN/2 {
				kk = fftN - kk
			}
			if kk < carLo || kk > carHi {
				buf[k] = 0
			}
		}
		p.run(buf, true)
		for i := range work {
			work[i] = real(buf[i])
		}
	}
	// One last hard clip: refiltering puts some of the peak back, so without
	// this the stated threshold is not actually met. The out-of-band splatter
	// this leaves is what the previous passes have already shrunk.
	for i, v := range work {
		if v > lim {
			work[i] = lim
		} else if v < -lim {
			work[i] = -lim
		}
	}
	return work
}

// Modulate builds a complete burst for one payload.
func (w *Waveform) Modulate(payload []byte) ([]int16, error) {
	if len(payload) > w.MaxPayload() {
		return nil, errors.New("payload too large")
	}
	if len(payload) > 4095 {
		return nil, errors.New("payload exceeds header length field")
	}
	nb := (len(payload) + blockBytes - 1) / blockBytes
	if nb == 0 {
		nb = 1
	}
	padded := make([]byte, nb*blockBytes)
	copy(padded, payload)

	// --- coded bits, block by block ---
	cpb := codedBitsPerBlock(w.mode.Rate34)
	coded := make([]uint8, 0, nb*cpb)
	for b := 0; b < nb; b++ {
		coded = append(coded, encodeBlock(padded[b*blockBytes:(b+1)*blockBytes], w.mode.Rate34)...)
	}

	// --- frame interleaver: write column-wise, read row-wise ---
	per := nData() * w.mode.Bits
	nsym := (len(coded) + per - 1) / per
	slots := nsym * per
	grid := make([]uint8, slots)
	fill := newMLS(0x2ACE)
	for i := 0; i < slots; i++ {
		r := i % nsym
		c := i / nsym
		var bit uint8
		if i < len(coded) {
			bit = coded[i]
		} else if fill.next() < 0 {
			bit = 1
		}
		grid[r*per+c] = bit
	}
	scramble(grid, 0x7A5F)

	// --- symbols ---
	total := 4 + nsym
	out := make([]float64, 0, total*symLen+2*rampLen)

	// Clip-and-refilter trades a little in-band EVM for peak reduction. The
	// dense constellations cannot afford the EVM, so they get a looser
	// threshold and live with a higher PAPR.
	clipThr := 2.6
	switch {
	case w.mode.Bits >= 6:
		clipThr = 3.2
	case w.mode.Bits == 4:
		clipThr = 3.0
	}
	if clipOverride >= 0 {
		clipThr = clipOverride
	}
	out = append(out, w.symbolTime(syncSeq(), clipThr)...)
	ref := refSeq()
	rt := w.symbolTime(ref, clipThr)
	out = append(out, rt...)
	out = append(out, rt...)

	// header: 4-bit mode, 12-bit length, CRC-16, rate 1/2, QPSK on all carriers
	out = append(out, w.symbolTime(w.headerSymbol(len(payload)), clipThr)...)

	cst := constFor(w.mode.Bits)
	fd := make([]complex128, fftN)
	for s := 0; s < nsym; s++ {
		for i := range fd {
			fd[i] = 0
		}
		di := 0
		for i := 0; i < nCar; i++ {
			if isPilot[i] {
				fd[carLo+i] = complex(pilotVal(i, s), 0)
				continue
			}
			v := 0
			for b := 0; b < w.mode.Bits; b++ {
				v = v<<1 | int(grid[s*per+di*w.mode.Bits+b])
			}
			fd[carLo+i] = cst.points[v]
			di++
		}
		out = append(out, w.symbolTime(fd, clipThr)...)
	}

	// --- edge ramps and scaling ---
	// The ramps are cyclic extensions, not silence faded in: the 192 samples
	// before the burst are the tail of the sync symbol and the 192 after are
	// the head of the last symbol. Keying an FM transmitter with a step is a
	// broadband click, but fading into the sync symbol itself would blunt the
	// very correlation the receiver depends on, so the ramp is spent on
	// material the receiver can afford to lose.
	full := make([]float64, len(out)+2*rampLen)
	copy(full[rampLen:], out)
	// The 212 samples before the useful sync symbol must be one unbroken cyclic
	// extension of it: prefix = useful[N-CP-ramp : N]. Taking the last 192
	// samples of the *symbol* instead leaves a 20-sample discontinuity that
	// breaks the Schmidl-Cox plateau and lets the matched filter lock 220
	// samples early.
	copy(full[:rampLen], out[fftN-rampLen:fftN])
	tailStart := len(out) - symLen + cpLen
	copy(full[rampLen+len(out):], out[tailStart:tailStart+rampLen])
	for i := 0; i < rampLen; i++ {
		g := 0.5 * (1 - math.Cos(math.Pi*float64(i)/rampLen))
		full[i] *= g
		full[len(full)-1-i] *= g
	}

	peak := 0.0
	for _, v := range full {
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}
	if peak == 0 {
		peak = 1
	}
	sc := txPeak / peak
	pcm := make([]int16, len(full))
	for i, v := range full {
		pcm[i] = int16(math.Round(v * sc))
	}
	return pcm, nil
}

func (w *Waveform) headerSymbol(length int) []complex128 {
	mi, _, _ := modeByName(w.mode.Name)
	hdr := uint32(mi&0xF)<<12 | uint32(length&0xFFF)
	hb := []byte{byte(hdr >> 8), byte(hdr)}
	c := phy.CRC16(hb)
	info := make([]uint8, 16+16+tail)
	for i := 0; i < 16; i++ {
		info[i] = uint8(hdr>>(15-uint(i))) & 1
	}
	for i := 0; i < 16; i++ {
		info[16+i] = uint8(c>>(15-uint(i))) & 1
	}
	coded := convEncode(info) // 76 bits
	bits := make([]uint8, nCar*2)
	for i := range bits {
		bits[i] = coded[i%len(coded)] // wrap: the tail repeats, adding margin
	}
	scramble(bits, 0x1B3D)
	fd := make([]complex128, fftN)
	q := constFor(2)
	for i := 0; i < nCar; i++ {
		v := int(bits[2*i])<<1 | int(bits[2*i+1])
		fd[carLo+i] = q.points[v]
	}
	return fd
}

// PAPR measures the peak-to-average power ratio of a burst in dB, over the
// steady part only (the ramps would flatter the average).
func PAPR(pcm []int16) float64 {
	if len(pcm) < 2*rampLen+symLen {
		return 0
	}
	x := pcm[rampLen : len(pcm)-rampLen]
	var pk, mean float64
	for _, s := range x {
		v := float64(s)
		if a := math.Abs(v); a > pk {
			pk = a
		}
		mean += v * v
	}
	mean /= float64(len(x))
	if mean == 0 {
		return 0
	}
	return 10 * math.Log10(pk*pk/mean)
}
