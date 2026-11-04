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
//	preamble        4 symbols = 87 ms (sync, 2 x reference, header)
//
// The carrier range is not in that list, because it is not fixed: it is a
// property of the audio path and is chosen when the modem is constructed. The
// narrow profile — bins 8..57, 375.0 to 2671.9 Hz, 2343.75 Hz occupied — is
// the default everywhere and fits any radio and any band plan. See profile.go.
//
// This header used to claim that "widening to the 6-8 kHz profile is the
// single constant carHi below". It was not: the pilot map was a compile-time
// array, the receiver's matched-filter template was a package-level cache
// keyed to one width, the receiver inherited nothing at all from the waveform
// that made it, and three tests failed on a wider setting for reasons that had
// nothing to do with arithmetic.
//
// The whole modem runs real-valued at 48 kHz. The IFFT is filled with
// Hermitian symmetry so the time domain is real by construction: no
// interpolator, no image filter, no complex baseband, and no place for a
// mixer to introduce error.

import (
	"github.com/joltcan/sterna/phy"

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
	rampLen    = 192 // 4 ms raised-cosine burst edges

	// txPeak is the int16 peak the burst is scaled to. Deliberately well below
	// full scale: the harness's real-mixer frequency offset multiplies by up to
	// 2, and clipping in the simulator would be an artefact of the simulator
	// rather than of the waveform. A real transmitter would instead normalise
	// to the radio's deviation limit.
	//
	// Confirmed 2026-08-14 as exactly that and nothing more: -8 dBFS is a
	// property of the test harness, not a property of any radio, and it is
	// not a safety limit — the interface, the radio's own limiter and the
	// deviation the operator sets are what bound what actually reaches the
	// air. It is therefore a legitimate future per-radio tunable, and the
	// station already has the knob to explore that: -txgain scales the
	// finished burst, and +6 dB of it is what made the bench Baofeng
	// decodable at all. Anything that eventually calibrates this must do it
	// against measured deviation at the far end, never locally, for the
	// reason recorded under transmit drive in the project notes: a station
	// cannot hear its own overdeviation.
	txPeak = 13000

	// maxFrameBytes is the largest payload the header's 12-bit length field
	// can describe, and therefore the largest this waveform may carry.
	maxFrameBytes = 4095
	// maxFrameBlocks is that ceiling in whole 32-byte blocks: the last block
	// of a maximum frame is part-used, which the length field states exactly
	// and the receiver's own block arithmetic already handles.
	maxFrameBlocks = (maxFrameBytes + blockBytes - 1) / blockBytes
)

// clipOverride lets the calibration test sweep the clipper; -1 uses the mode's
// own threshold.
var clipOverride float64 = -1

// pilotStride puts a pilot on every 7th carrier, plus the top one: 8 pilots
// and 42 data cells at the narrow profile, 15 and 84 at the wide one. Which
// carriers those are is a property of the profile, not of the package — see
// profile.go, which also records the congruence a carrier range has to satisfy
// for the spacing to stay uniform.
const pilotStride = 7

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

// BlocksFor picks a payload size that keeps the frame near one second, so
// every mode carries the same preamble overhead fraction and the throughput
// column compares like with like.
//
// It takes the profile because a mode's payload capacity is not a property of
// the mode: a wide symbol carries more cells, so the same one second of
// airtime holds more blocks. This used to be Mode.Blocks(), a method reading a
// package-global cell count, which made capacity a global function of one
// compiled width.
//
// The 40-block clamp is the frame header's practical limit and it binds
// earlier as the profile widens: at the wide profile the densest modes reach
// it and their frames come in under a second, so the equal-overhead invariant
// above stops holding for them. That is a real cost of the wide profile and
// not a bug to be fixed here — raising the clamp is a frame-length decision,
// which belongs to the link layer's -blocks.
func (m Mode) BlocksFor(p *Profile) int {
	bitsPerSym := p.nData * m.Bits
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
	mode Mode
	// prof is the carrier layout, fixed at construction. Every receiver this
	// waveform makes inherits it, which is the whole mechanism: the profile is
	// not negotiated and cannot be, so it has to travel with the instance.
	prof   *Profile
	plan   *fftPlan
	blocks int
	// blocksSet records that an operator chose the block count, so the mode
	// ladder does not quietly overrule them.
	blocksSet bool
	// modeIdx is the current rung on the Modes ladder; ceil is where the
	// waveform was constructed, and stepping never goes above it — the
	// operator's -mode is a ceiling, not a suggestion, because the operator
	// knows what the far station's hardware can demodulate in real time and
	// the ladder does not.
	modeIdx int
	ceil    int
}

// NewWaveform builds a modem for one mode of the ladder, on the narrow
// profile. DataPort is the default everywhere: it is the only carrier range that
// fits a microphone path, a 12.5 kHz channel, and every band plan in the
// world. Use NewWaveformProfile to ask for anything else.
func NewWaveform(modeName string) (*Waveform, error) {
	return NewWaveformProfile(modeName, DataPort)
}

// NewWaveformProfile builds a modem for one mode on a given carrier profile.
//
// Both ends of a link must be built with the same profile. There is no
// negotiation and no in-band signalling of it: a receiver of the wrong profile
// cannot even acquire the burst, let alone reach the header that would tell it
// so. A nil profile is taken as DataPort rather than refused, so that a caller
// that has not been taught about profiles keeps the safe default.
func NewWaveformProfile(modeName string, p *Profile) (*Waveform, error) {
	mi, m, ok := modeByName(modeName)
	if !ok {
		return nil, errors.New("unknown mode " + modeName)
	}
	if p == nil {
		p = DataPort
	}
	return &Waveform{
		mode: m, prof: p, plan: newFFT(fftN),
		blocks: m.BlocksFor(p), modeIdx: mi, ceil: mi,
	}, nil
}

// SetPayloadBlocks overrides the default frame size, in 32-byte blocks. The
// link layer owns this trade: longer frames amortise the 87 ms preamble but
// lengthen the ARQ turnaround and give the sample clock longer to drift.
//
// The ceiling is maxFrameBytes, expressed in blocks. It used to be 127 with
// the explanation that 127 was "what the frame header can describe", which
// was a misreading of the header: the length field counts octets, not
// blocks, and 4095 octets is 128 blocks with the last one part-used. The
// transmitter was therefore refusing 31 octets per frame that every receiver
// in the tree already accepted.
func (w *Waveform) SetPayloadBlocks(n int) {
	if n > 0 && n <= maxFrameBlocks {
		w.blocks = n
		w.blocksSet = true
	}
}

// PayloadHint reports the payload size this waveform would *prefer* at its
// current rung, alongside the largest one it will accept.
//
// The two differ because the block count is fixed when the waveform is built
// and the mode is not. Blocks are chosen so a frame at the constructed mode
// lasts about a second; step the mode down and the frame keeps its size in
// bytes while its airtime multiplies by the ratio of bits per cell. Measured
// on the narrow profile from a QAM64-3/4 ceiling: one frame is 1.1 s at the
// ceiling, 1.6 s at QAM16-3/4, 3.1 s at QPSK-3/4 and 9.0 s at BPSK-1/2. A
// nine-second frame is a long time to be wrong about a channel, and on a
// handheld it is most of what the PA is rated for.
//
// Sizing every frame for the bottom rung instead would fix that and cost far
// too much at the top — measured as -35% at QAM16-3/4, -48% at QAM64-3/4 and
// -56% at QAM256-3/4, because the preamble is a fixed cost and a short frame
// pays a larger share of it.
//
// So the maximum stays where it was, and only the preference moves. A sender
// that chunks new messages against the preference keeps frames near the length
// they were designed for, while every chunk it has already numbered stays
// legal — which matters because the sequence space is reserved up front and a
// retransmission must never be renumbered.
//
// An operator who set -blocks explicitly gets no second-guessing: preference
// and maximum are the same, and the number they chose is the number used.
func (w *Waveform) PayloadHint() (preferred, maximum int) {
	maximum = w.MaxPayload()
	if w.blocksSet {
		return maximum, maximum
	}
	preferred = w.mode.BlocksFor(w.prof) * blockBytes
	if preferred > maximum {
		preferred = maximum
	}
	if preferred < blockBytes {
		preferred = blockBytes
	}
	return preferred, maximum
}

// Name identifies the waveform in logs and in the benchmark's capability
// record. The narrow profile keeps the bare name it has always had, because
// capability records already in the field are keyed on that exact string and a
// station's measured real-time factor should not be discarded by a rename. A
// wide waveform has to say so: two profiles of one mode are different amounts
// of work per second of airtime, and bench.Summarise keys its map on this, so
// sharing a name would let the slower measurement stand in for both.
func (w *Waveform) Name() string {
	if w.prof != DataPort {
		return "sterna-ofdm-" + w.prof.name + "/" + w.mode.Name
	}
	return "sterna-ofdm/" + w.mode.Name
}

// ForeignProfileProbes returns a receiver for every profile except this one.
//
// A profile is not negotiated and cannot be: the receiver finds frames by
// matched-filtering against a sync symbol built from its own carriers, so a
// foreign profile's sync never correlates and its header — and anything a
// sender might have put in that header to announce itself — is behind a door
// that never opens. Two stations set differently do not exchange a slow link;
// they exchange nothing at all, and neither of them is told why.
//
// What does work is asking the other question. Run the audio past a receiver
// built for each *other* profile and see whether one of them acquires. That
// costs nothing until it is needed, and when it is needed it names the profile
// the other station is actually using rather than guessing from where the
// energy sits — anyradio and dataport overlap too much for a spectrum to
// separate them reliably.
//
// The mode does not matter here. A frame's header is sent at a fixed rate
// across every carrier of its profile and names its own mode, so a receiver of
// the right profile reads any mode's header. Nor is it read: the rate ladder
// moves the mode from the session's goroutine while this is called from the
// radio's, and a receiver is built from its profile alone.
func (w *Waveform) ForeignProfileProbes() map[string]phy.Receiver {
	out := make(map[string]phy.Receiver, len(profiles)-1)
	for _, p := range profiles {
		if p == w.prof {
			continue
		}
		out[p.Name()] = newReceiver(p)
	}
	return out
}

func (w *Waveform) SampleRate() int { return sampleRate }

// MaxPayload is the largest payload this waveform will carry, clamped to
// what the header can describe: at the ceiling block count the last block is
// only part-used, so the block arithmetic alone would over-promise by one
// octet short of a block.
func (w *Waveform) MaxPayload() int {
	return min(w.blocks*blockBytes, maxFrameBytes)
}

// Mode reports the rung this waveform was built at.
func (w *Waveform) Mode() Mode { return w.mode }

// Profile reports the carrier layout this waveform was built with. The TNC
// layer reads it to advertise NARROW or WIDE honestly.
func (w *Waveform) Profile() *Profile { return w.prof }

// Bandwidth reports the profile as the FM host protocols name it, satisfying
// the capability interface internal/tnc asserts on the modem.
func (w *Waveform) Bandwidth() string { return w.prof.bandwidth }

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
// Not safe for concurrent use with anything that reads the rung: Modulate and
// FrameDuration, and equally TxMode, TxModeIndex, Name and PayloadHint.
// Stepping belongs to the one goroutine that transmits, which is how the ARQ
// session drives it; a reader on any other goroutine needs a lock of the
// caller's own, as internal/radio holds one.
func (w *Waveform) TxMode() string { return w.mode.Name }

// TxModeIndex is the current rung as an index into Modes, and ModeIndex maps a
// rung's name to the same index. They exist so a caller that must compare two
// rungs by robustness — is my transmit rung above the one I just decoded? —
// can do it without a second copy of the ladder order, which is the sort of
// duplication that drifts. Higher index is less robust; index 0 is BPSK-1/2.
// Both are additive to the ModeStepper surface and read-only, so they carry no
// concurrency contract beyond TxMode's own: stepping belongs to the transmit
// goroutine, and these read what it set.
func (w *Waveform) TxModeIndex() int { return w.modeIdx }

// ModeIndex reports the ladder position of a named rung. The bool is false for
// a name no ladder rung carries, so a stale or foreign mode name caps nothing
// rather than capping wrongly.
func (w *Waveform) ModeIndex(name string) (int, bool) {
	i, _, ok := modeByName(name)
	return i, ok
}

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
//
// The receiver inherits this waveform's profile, and that is the one thing it
// has to inherit. This line used to discard w entirely — there was nothing to
// pass, because the width was a compile-time constant — so it is where the
// whole refactor lands.
func (w *Waveform) NewRx() *Rx { return newReceiver(w.prof) }

func (w *Waveform) nSymbolsFor(n int) int {
	nb := (n + blockBytes - 1) / blockBytes
	if nb == 0 {
		nb = 1
	}
	total := nb * codedBitsPerBlock(w.mode.Rate34)
	per := w.prof.nData * w.mode.Bits
	return (total + per - 1) / per
}

// interleaveGrid lays a frame's coded bits into its nsym symbols of per bits
// each: written column-wise and read row-wise (the frame interleaver), the
// slots past the coded bits filled from the MLS, and the whole scrambled. The
// receiver's hum retry rebuilds a frame with it, so the two cannot drift.
func interleaveGrid(coded []uint8, nsym, per int) []uint8 {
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
	return grid
}

// fillDataSymbol writes data symbol s of an interleaved grid into fd's
// carriers: pilots where the profile has them, the mode's constellation
// points elsewhere. fd's other bins are cleared.
func fillDataSymbol(fd []complex128, p *Profile, md Mode, grid []uint8, s int) {
	for i := range fd {
		fd[i] = 0
	}
	cst := constFor(md.Bits)
	per := p.nData * md.Bits
	di := 0
	for i := 0; i < p.nCar; i++ {
		if p.isPilot[i] {
			fd[p.carLo+i] = complex(pilotVal(i, s), 0)
			continue
		}
		v := 0
		for b := 0; b < md.Bits; b++ {
			v = v<<1 | int(grid[s*per+di*md.Bits+b])
		}
		fd[p.carLo+i] = cst.points[v]
		di++
	}
}

// clipThreshold is the clip-and-refilter threshold the modulator uses for a
// mode with bits bits per carrier. Clipping trades a little in-band EVM for
// peak reduction; the dense constellations cannot afford the EVM, so they get
// a looser threshold and live with a higher PAPR.
func clipThreshold(bits int) float64 {
	if clipOverride >= 0 {
		return clipOverride
	}
	switch {
	case bits >= 6:
		return 3.2
	case bits == 4:
		return 3.0
	}
	return 2.6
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
	for k := w.prof.carLo; k <= w.prof.carHi; k++ {
		buf[k] = fd[k]
		buf[fftN-k] = cmplx.Conj(fd[k])
	}
	w.plan.run(buf, true)
	td := make([]float64, fftN)
	for i := range td {
		td[i] = real(buf[i])
	}
	if clipTo > 0 {
		td = clipFilter(w.plan, w.prof, td, clipTo, 3)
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
func clipFilter(p *fftPlan, prof *Profile, td []float64, thr float64, iters int) []float64 {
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
			if kk < prof.carLo || kk > prof.carHi {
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
	if len(payload) > maxFrameBytes {
		return nil, errors.New("payload exceeds header length field")
	}
	// A zero-length payload encodes header length 0, which every receiver
	// rejects out of hand — the transmitter would key up, spend the airtime
	// and produce a burst that cannot be decoded by construction. Refuse at
	// the source rather than on the air.
	if len(payload) == 0 {
		return nil, errors.New("empty payload: no receiver accepts a zero-length frame")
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

	per := w.prof.nData * w.mode.Bits
	nsym := (len(coded) + per - 1) / per
	grid := interleaveGrid(coded, nsym, per)

	// --- symbols ---
	total := 4 + nsym
	out := make([]float64, 0, total*symLen+2*rampLen)
	clipThr := clipThreshold(w.mode.Bits)
	out = append(out, w.symbolTime(w.prof.syncFD, clipThr)...)
	rt := w.symbolTime(w.prof.refFD, clipThr)
	out = append(out, rt...)
	out = append(out, rt...)

	// header: 4-bit mode, 12-bit length, CRC-16, rate 1/2, QPSK on all carriers
	out = append(out, w.symbolTime(w.headerSymbol(len(payload)), clipThr)...)

	fd := make([]complex128, fftN)
	for s := 0; s < nsym; s++ {
		fillDataSymbol(fd, w.prof, w.mode, grid, s)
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

// headerCodeword is the header's 76 coded bits: the mode index and payload
// length packed into 16 bits, the CRC-16 of those two octets, and the tail,
// convolved at rate 1/2. Split out of headerSymbol so the specification's
// known-answer vector for it (SPEC 20.10) can be checked on the bits
// themselves rather than on the audio they become.
func headerCodeword(mi, length int) []uint8 {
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
	return convEncode(info)
}

func (w *Waveform) headerSymbol(length int) []complex128 {
	mi, _, _ := modeByName(w.mode.Name)
	coded := headerCodeword(mi, length) // 76 bits
	// QPSK on every carrier of this profile, so the redundancy the header gets
	// is a property of the width — 2*nCar cells for a 76-bit codeword:
	//
	//	dataport-wide  99 carriers  198 cells  2.61x
	//	dataport       50 carriers  100 cells  1.32x
	//	anyradio       36 carriers   72 cells  0.947x
	//
	// This comment used to say the header "gets stronger, never weaker, as the
	// profile widens". That was written before AnyRadio existed and is FALSE
	// for it, which matters because anyradio is the default for a handheld's
	// microphone path and is the profile most links actually run. At 0.947x
	// the wrap never wraps: every coded bit is carried exactly once, nothing
	// outvotes anything, and coded[72..75] — the last two trellis steps — are
	// never transmitted at all. A couple of damaged carriers there have no
	// redundancy to be corrected by, which is why decodeHeader weights each
	// carrier's confidence by its own measured residual rather than by a band
	// average.
	//
	// It is unambiguously keyed to nCar either way, which is why a
	// foreign-profile receiver cannot read it even in the impossible case that
	// it acquired the burst.
	bits := make([]uint8, w.prof.nCar*2)
	for i := range bits {
		bits[i] = coded[i%len(coded)] // wrap: the tail repeats, adding margin
	}
	scramble(bits, 0x1B3D)
	fd := make([]complex128, fftN)
	q := constFor(2)
	for i := 0; i < w.prof.nCar; i++ {
		v := int(bits[2*i])<<1 | int(bits[2*i+1])
		fd[w.prof.carLo+i] = q.points[v]
	}
	return fd
}
