package ofdm

// Profiles: which carriers the waveform occupies.
//
// An FM radio offers two audio paths and they are not the same channel. The
// microphone path passes roughly 300-3000 Hz with pre-emphasis; the data port
// — the 9600 pin on the six-pin mini-DIN — taps the modulator and the
// discriminator directly and passes roughly 6 kHz flat. Twice the bandwidth is
// worth roughly twice the speed, so the carrier range is a property of the
// path, not of the modem, and it has to be chosen when the modem is built.
// docs/HARDWARE.md is the operator-facing version of this.
//
// DataPort is the default of the LIBRARY constructor NewWaveform, and is not
// the default of the sterna command, which is AnyRadio — see the -profile flag
// for the measurement that chose it. The two differ deliberately: recorded
// captures and the measurements taken from them are dataport, so a constructor
// that quietly changed under them would invalidate figures nobody rechecked.
// Anything choosing a profile for a real link should name one.
//
// DataPort remains the right answer for a data port, for two reasons that are
// independent of each other. A wide signal occupies about 20 kHz of channel,
// which does not fit IARU Region 1's 12.5 kHz 2 m plan at all. And a station
// on a microphone path cannot usefully receive one: measured through a
// 300-3000 Hz arm at 24 dB, only the bottom three rungs of the ladder survive
// and everything from QAM16-1/2 up is lost outright, while a station running
// the narrow profile hears nothing whatsoever.
//
// Nothing about the profile is negotiated, and nothing can be. Every frame's
// header names its own *mode*, so the rate ladder needs no coordination; but a
// receiver cannot reach the header of a foreign-profile frame, because the
// sync symbol it matched-filters against is built from this profile's own
// carriers. Both ends are configured out of band, exactly like the -mode
// ceiling, and the argument is stronger here: a mismatched mode costs
// throughput, a mismatched profile costs the whole link.
//
// Everything a profile decides is computed once, eagerly, at start-up and then
// read-only. That is deliberate. The width used to be a compile-time constant
// with two package-level caches hanging off it — a [nCar]bool pilot map and a
// lazily built time-domain sync symbol under a sync.Once — and with two
// profiles alive in one process the second receiver would have matched-filtered
// against the first one's template and simply never acquired. Race-free and
// silently wrong is the worst shape a bug can take in a demodulator.

import (
	"math"
	"math/cmplx"
	"strconv"
	"strings"
)

// wideCarHi is the wide profile's top carrier bin, 46.875 Hz apart. 106 puts
// the top carrier at 4968.75 Hz.
//
// Chosen by measurement, over ~432,000 simulated frames across the candidates
// that satisfy the pilot congruence below (85, 99, 106, 113, 120, 127), on
// data ports from a nominal 6 kHz down to one that only makes 4 kHz.
//
//   - It is the only candidate whose whole mode ladder stays under 1% frame
//     error on every upper corner from 6000 Hz down to 4500: 0.13%, 0.2%,
//     0.3%, 0.8%. 113 breaks at 5500; 120 and 127 break at 5000.
//   - Its top carrier is 0.35 dB down on a nominal port and 1.03 dB down on
//     one that only reaches 5.5 kHz, so every carrier stays inside the flat
//     region rather than on the shoulder. docs/HARDWARE.md warns that some
//     radios' data ports are worse than their own microphone path, and this
//     is the margin that warning asks for.
//   - It makes the doubling exact rather than approximate: 106 = 2*(57-8)+8,
//     so the occupied width and the data-cell count are both exactly twice
//     narrow's, and every rung measures 2.00x uncapped.
//   - Misconfigured, it degrades rather than dies. On a real microphone path
//     it still carries QAM16-1/2 at 0% and QAM16-3/4 at 3.5%, where 113
//     collapses to QPSK-3/4 and 127 to below QPSK-1/2.
//
// The price, stated plainly: on a genuinely flat 6 kHz port 106 gives up
// about 11% against 120. That is only ever paid on a port as good as its
// specification, and it is what buys the behaviour on every port that is not.
//
// **Why the criterion is band shape and not frame error at the top rung.**
// The screen found that a wide frame dies from its single *last* FEC block:
// the interleaver writes column-wise and reads row-wise, so a block spans
// every symbol but only two or three adjacent carriers, and the last one
// sits at the top of the band. Whether it clears the shoulder is an
// arithmetic accident of nData x mode bits x block count — changing -blocks
// by one reshuffles the ranking of every candidate completely (at 39 blocks
// 120 decodes 15 frames of 600; at 40 it decodes 471). Since -blocks is
// operator-settable, no carHi picked from a top-rung frame-error screen at
// one block count is picked from evidence. Keeping every carrier within
// about a decibel of flat is the only criterion that survives, because then
// the accident cannot fire at all.
//
// Two constraints on any candidate, both real:
//
//   - Pilot congruence. Pilots land on every pilotStride-th carrier plus the
//     last one, so the spacing is uniform and the top carrier is a pilot
//     without duplication only when (nCar-1) % pilotStride == 0, i.e.
//     carHi == carLo + 1 (mod 7) — which for carLo=8 means carHi ≡ 1 (mod 7).
//     106 satisfies it. 128 does not: it puts adjacent pilots at 119 and 120
//     and wastes a cell, which is the one thing wrong with the round number.
//     newProfile panics on a value that breaks this, at start-up, rather than
//     letting a crowded pilot pair reach the air.
//   - The block cap. Mode.BlocksFor clamps at 40 blocks, so past a certain
//     width the "one second of airtime per frame" invariant quietly stops
//     holding for the densest modes. At 106 that is QAM64-3/4 and above.
const wideCarHi = 106

// Profile is a carrier layout: which bins the waveform occupies, and
// everything that follows from that. Values are immutable after construction
// and shared freely between goroutines.
type Profile struct {
	name  string
	carLo int
	carHi int
	nCar  int

	// isPilot marks the carriers that carry a known BPSK reference rather than
	// data; nData is how many of the nCar carriers are left for payload.
	isPilot []bool
	nData   int

	// bandwidth is how the FM host protocols name this profile. VARA FM uses
	// the words NARROW and WIDE where VARA HF uses hertz, and BPQ32 reads the
	// token; it is believed, but not verified for sterna, to map it onto
	// Winlink CMS mode numbers (docs/TNC.md, "What a gateway reports
	// upstream"). Either way it has to describe what is actually going on the
	// air rather than what a client asked for.
	bandwidth string

	// syncFD and refFD are the two preamble symbols in the frequency domain,
	// and syncTD is the sync symbol in the time domain for the acquisition
	// matched filter. Built once here because they are pure functions of the
	// layout and because a lazy cache keyed to one width is exactly what this
	// type exists to remove.
	syncFD []complex128
	refFD  []complex128
	syncTD []float64

	// minBurstRun is the shortest above-threshold run the burst gate will
	// spend a decode attempt on, in samples. See newProfile for how it is
	// derived and nextBurst for what it guards.
	minBurstRun int

	// chanSmooth is the half-width, in carriers, of the channel estimate's
	// smoother — see smoothChannel. Six carriers is a 609 Hz window at any
	// profile, because carrier spacing does not move with the width; what
	// moves is its share of the band, 26% narrow against 11% wide.
	//
	// Wider smoothing measures better on this harness, whose channel is
	// exactly flat, and the reason it is held at six is de-emphasis tilt on a
	// real microphone path: the estimate must not be averaged over much more
	// than the tilt it is trying to follow. A data port is flat by definition,
	// so the wide profile arguably wants a wider window — which is exactly why
	// this is a per-profile value and not a package variable. Both profiles
	// use six until something measures otherwise.
	chanSmooth int
}

// The three profiles. DataPort is what NewWaveform builds when no profile is
// named; the sterna command defaults to AnyRadio instead, and says why at its
// -profile flag.
var (
	// DataPort occupies bins 8..57, 375.0 to 2671.9 Hz — 2343.8 Hz, which fits
	// the microphone path of any FM radio and any band plan in the world.
	DataPort = newProfile("dataport", 8, 57, "NARROW")

	// DataPortWide occupies bins 8..wideCarHi, for a radio's data port. Roughly twice
	// the cells for roughly twice the occupied width; see wideCarHi for why
	// the top bin is what it is and how to move it.
	DataPortWide = newProfile("dataport-wide", 8, wideCarHi, "WIDE")

	// AnyRadio is narrow lifted off the bottom of the band, for a radio's
	// microphone path — which is what an AIOC or a Digirig on a handheld's
	// speaker/mic jacks actually gives you.
	//
	// Measured over the air, two handhelds and two AIOCs, BPSK-1/2: narrow
	// decoded 0 frames of 4 and this profile decoded 4, in the same session
	// minutes apart. The ladder then ran clean to QAM16-3/4 and 3 of 4 at
	// QAM64-1/2.
	//
	// The reason is not attenuation, and the measurement says so plainly.
	// The bottom carriers arrive *hotter* than mid-band — 375 Hz came in
	// 10 dB up, because the receiving radio de-emphasises — and their MER is
	// -1.9 and -3.9 dB against +15 at the top. Loud and unusable at once.
	// That is the mic path's ~300 Hz high-pass: its group delay near the
	// corner runs past the 20-sample cyclic prefix, so the lowest carriers
	// are smeared into inter-symbol interference no equaliser can undo. The
	// channel simulator predicted exactly this in simulation the same day
	// (channel.PassbandLowHz), before anything was put on the air.
	//
	// 1031 Hz clears the corner at the bottom, and 2672 Hz is where it stops
	// at the top — which was tried the other way and measured.
	//
	// The pilot congruence allows 57, 64 and 71 above carLo 22, and 64 puts the
	// top carrier at exactly 3000 Hz, a voice path's own upper corner. In the
	// simulator that looked free: through a modelled microphone path at both
	// ends, 64 decoded 8 of 8 at every mode and held 8 of 8 with the path's top
	// pulled down to 2600 Hz. It promised 43 carriers against 36, a fifth more
	// throughput, and the default profile is the one that most wants it.
	//
	// On the air it cost half the link. Two handhelds both set to narrow FM —
	// which is what a 12.5 kHz channel plan requires and therefore what most
	// of Region 1 will run — moved 18 bytes/s with the top at 3000 Hz and 33
	// with it back at 2672. Narrow FM filters the audio at both ends, on
	// transmit and again on receive, and the carriers above about 2.7 kHz do
	// not survive four passes of it.
	//
	// The simulator was not wrong about dispersion, it was silent about
	// narrowband FM's own audio filtering, which it does not model at either
	// end. Worth remembering the next time it says a widening is free: it has
	// now understated severity twice, once for the microphone path and once
	// here.
	AnyRadio = newProfile("anyradio", 22, 57, "NARROW")
)

// newProfile builds a layout and everything derived from it. It panics on an
// unusable carrier range, at package initialisation, because the alternative
// is a modem that transmits with a pilot pattern the receiver does not share.
func newProfile(name string, carLo, carHi int, bandwidth string) *Profile {
	switch {
	case carLo < 1:
		panic("ofdm: profile " + name + ": carLo must be at least 1 (bin 0 is DC)")
	case carHi <= carLo:
		panic("ofdm: profile " + name + ": carHi must be above carLo")
	case carHi >= fftN/2:
		panic("ofdm: profile " + name + ": carHi must be below the Nyquist bin")
	}
	n := carHi - carLo + 1
	if (n-1)%pilotStride != 0 {
		panic("ofdm: profile " + name + ": (nCar-1) must be a multiple of pilotStride, " +
			"or the top carrier is a pilot next to another pilot")
	}
	// The header must fit. It is QPSK on every carrier, so a profile supplies
	// 2*nCar cells for the 2*(16+16+tail) coded bits of headerSymbol, and
	// narrower profiles wrap: bits[i] = coded[i%len(coded)]. Wrapping is
	// deliberate and adds margin when there is room to spare, but when there
	// is not it TRUNCATES, and the bits that fall off the end are the last of
	// the CRC.
	//
	// The failure is silent and total. Such a profile modulates correctly,
	// transmits correctly, and cannot be decoded by anything -- including
	// another station running the same profile, and including itself in a
	// loopback. Measured on a clean simulated channel at 30 dB: 36 carriers
	// decode 5 of 5, 29 carriers decode 0 of 5, at every carLo tried.
	//
	// The tail bits may be lost, because they are known zeros. Everything
	// before them may not.
	if minCells := 2 * (16 + 16); 2*n < minCells {
		panic("ofdm: profile " + name + ": too few carriers to carry the header; " +
			"2*nCar must be at least " + strconv.Itoa(minCells) + " so the header's CRC is not " +
			"truncated away, and a profile that cannot carry its own header is undecodable " +
			"by every receiver including one running the same profile")
	}
	p := &Profile{
		name:       name,
		carLo:      carLo,
		carHi:      carHi,
		nCar:       n,
		isPilot:    make([]bool, n),
		bandwidth:  bandwidth,
		chanSmooth: 6,
	}
	for i := 0; i < n; i++ {
		if i%pilotStride == 0 || i == n-1 {
			p.isPilot[i] = true
		} else {
			p.nData++
		}
	}
	p.syncFD = p.syncSeq()
	p.refFD = p.refSeq()
	p.syncTD = p.buildSyncTime(newFFT(fftN))
	p.minBurstRun = p.shortestFrameSymbols() * symLen
	return p
}

// shortestFrameSymbols is the fewest symbols any frame of this profile can
// occupy: the four preamble symbols plus however few data symbols the densest
// mode on the ladder needs to carry one 32-byte block. It is what the burst
// gate measures a candidate against, and it has to be taken over the whole
// ladder rather than one mode, because the gate runs before the header names
// the mode.
//
// The gate used to be a flat six symbols. Six is right for the narrow profile,
// whose shortest frame is six symbols in every mode, and it was never checked
// against a case that could reach it. A wide symbol carries more than twice
// the cells, so an acknowledgement-sized frame in the two densest wide modes
// is a single data symbol — 5604 samples against a 6264-sample floor — and the
// gate discarded it before acquisition ever ran. Measured before this became a
// property of the profile: 0 of 3 on a perfect cable, at every signal level.
//
// Deriving it rather than writing a number keeps the slack the flat constant
// happened to have: the two raised-cosine edges are 384 samples the count of
// whole symbols does not include, and a burst's above-threshold run measures a
// little longer still.
func (p *Profile) shortestFrameSymbols() int {
	fewest := 0
	for _, m := range Modes {
		per := p.nData * m.Bits
		n := (codedBitsPerBlock(m.Rate34) + per - 1) / per
		if fewest == 0 || n < fewest {
			fewest = n
		}
	}
	return 4 + fewest
}

// Name identifies the profile: "anyradio", "dataport" or "dataport-wide".
func (p *Profile) Name() string { return p.name }

// Carriers reports the occupied bin range and how many carriers it holds.
func (p *Profile) Carriers() (lo, hi, n int) { return p.carLo, p.carHi, p.nCar }

// DataCarriers reports how many of the carriers bear payload rather than
// pilots. A profile recommendation has to state its throughput cost in data
// cells, and that number is not derivable from the bin range without knowing
// the pilot rule, which is this package's business.
func (p *Profile) DataCarriers() int { return p.nData }

// OccupiedHz is the width of the occupied band in hertz, from the lowest
// carrier to the highest. It is the audio bandwidth, not the emitted RF
// bandwidth — an FM signal carrying it is several times wider.
func (p *Profile) OccupiedHz() float64 {
	return float64(p.carHi-p.carLo) * sampleRate / fftN
}

// TopHz is the centre frequency of the highest carrier, which is what a
// radio's audio response has to reach.
func (p *Profile) TopHz() float64 { return float64(p.carHi) * sampleRate / fftN }

// Bandwidth reports the profile as the FM host protocols name it: the two
// tokens are NARROW and WIDE, and a station has to advertise the one it is
// actually transmitting.
func (p *Profile) Bandwidth() string { return p.bandwidth }

// profiles is the table, narrow first, so help text follows it rather than a
// copy of it. Unexported and reached only through Profiles below: an exported
// slice is a mutable global, and `ofdm.Profiles[0] = ofdm.DataPortWide` from any
// importer would silently make "-profile narrow" build a wide modem. That is
// the same class of width-keyed package state this file exists to remove, and
// leaving one behind in the accessor would have been a poor joke.
var profiles = []*Profile{AnyRadio, DataPort, DataPortWide}

// Profiles lists every profile, narrow first. The slice is a copy; the
// profiles it points at are immutable after construction.
func Profiles() []*Profile {
	return append([]*Profile(nil), profiles...)
}

// ProfileByName resolves a profile name, case-insensitively.
func ProfileByName(name string) (*Profile, bool) {
	for _, p := range profiles {
		if strings.EqualFold(p.name, name) {
			return p, true
		}
	}
	return nil, false
}

// ProfileNames lists the profile names for help text.
func ProfileNames() []string {
	out := make([]string, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, p.name)
	}
	return out
}

// syncSeq is the Schmidl-Cox symbol: energy on even carriers only, so the
// 1024-sample symbol is two identical 512-sample halves.
func (p *Profile) syncSeq() []complex128 {
	fd := make([]complex128, fftN)
	g := newMLS(0x1234)
	for i := 0; i < p.nCar; i++ {
		k := p.carLo + i
		v := g.next()
		if k%2 != 0 {
			continue
		}
		fd[k] = complex(v*math.Sqrt2, 0)
	}
	return fd
}

// refSeq is the channel-estimation symbol: BPSK on every carrier.
func (p *Profile) refSeq() []complex128 {
	fd := make([]complex128, fftN)
	g := newMLS(0x4321)
	for i := 0; i < p.nCar; i++ {
		fd[p.carLo+i] = complex(g.next(), 0)
	}
	return fd
}

// buildSyncTime renders the sync symbol into the time domain, for the
// acquisition matched filter.
func (p *Profile) buildSyncTime(plan *fftPlan) []float64 {
	buf := make([]complex128, fftN)
	for k := p.carLo; k <= p.carHi; k++ {
		buf[k] = p.syncFD[k]
		buf[fftN-k] = cmplx.Conj(p.syncFD[k])
	}
	plan.run(buf, true)
	td := make([]float64, fftN)
	for i := range td {
		td[i] = real(buf[i])
	}
	return td
}
