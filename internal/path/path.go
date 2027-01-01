// Package path turns per-frame receive soundings into a per-band health
// report: which carriers work, which fault class broke the ones that do not,
// and which narrower catalogue profile — if any — avoids them.
//
// It is pure. It imports nothing from the radio, the modem, the session or the
// network; it takes soundings and the profile catalogue as data, so all of it
// is testable against the channel simulator with no hardware and no sockets.
//
// The rule every function here obeys, because every failure mode in this area
// is an instrument being asked the wrong question:
//
//	MER answers "which carriers". SNR answers "how good". Block CRC answers
//	"did it actually work". Level answers "am I clipping or deaf", and
//	answers nothing else. Never the other way round.
//
// The concrete fault this package exists for, measured on the air 2026-08-08:
// the bottom carriers arrived 10 dB HOTTER than mid-band and measured -1.9 and
// -3.9 dB MER against +15 at the top. Loud and unusable at once. Any
// instrument reporting level alone declares that region the healthiest part of
// the band — it does not merely fail to help, it points the wrong way.
//
// Privacy: everything accumulated here lives in RAM, bounded by the window
// size, for the lifetime of the process only. Nothing is written to disk, and
// stored observations are never transmitted.
package path

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/joltcan/sterna/phy"
)

// minBadRun is how many adjacent carriers must fail before the shape is
// called a fault. One cell below threshold is noise or a birdie; the faults
// this instrument exists to name are bands — the measured on-air fault ran
// four carriers, the simulated high-pass five, the simulated roll-off a
// slope. Two is the smallest run that excludes a single cell while keeping
// every anchor the classifier was built against.
const minBadRun = 2

// DStep is the usable-carrier threshold: a carrier whose cross-frame median
// MER sits more than this far below its own frame's mid-band is not usable.
//
// PROVISIONAL. Derived from measurement, not handed down: in the dispersion
// case the bad carriers read 11.0/17.4/19.6/19.1 dB against a mid-band ~26.6;
// in the attenuation case the top two read 20.2 and 13.9 against 26.3; healthy
// carriers everywhere sat within ±2 dB. Six catches both faults and excludes
// every healthy carrier. It must be re-derived over a wider channel grid
// before it is frozen, with the real channel-estimate smoother in the loop —
// see TestDStepCalibration, currently skipped.
const DStep = 6.0

// MaxAge is how old a sounding may be before nothing derived from it may be
// reported as current. 60 s is the starting value (maintainer decision,
// 2026-08-13, item 9); this package is deliberately clockless, so enforcing
// the age is the consumer's job — Report carries the timestamps.
const MaxAge = 60 * time.Second

const (
	// window is the ring bound: how many soundings the accumulator retains.
	// Bounded because callsign-less frames arrive off the air at whatever rate
	// somebody else chooses, and unbounded retention would be memory anyone on
	// frequency can allocate.
	window = 16
	// minWindow is how many gate-passing soundings a verdict or a
	// recommendation needs. One frame is one realisation; low-band VHF is
	// impulse-dominated, and a single burst hit must not move a
	// recommendation that costs 29% of throughput.
	minWindow = 8

	// pilotDisagreeDB gates the pilot-vs-data cross-check. Pilot cells are
	// measured against a known reference and are decision-free; data cells are
	// decision-directed. If the two shapes disagree by more than a few dB, the
	// frame's decisions were largely wrong and its MER shape is fiction: the
	// sounding is excluded from the shape, still counted and shown.
	pilotDisagreeDB = 4.0

	// floorMarginDB is the compression guard. A mode's MER cannot exceed its
	// own clip floor however good the channel is, so a frame whose median MER
	// sits within this margin of the floor is saturated: its shape is
	// flattened and understated, and it is excluded from the recommendation,
	// still shown.
	floorMarginDB = 2.0

	// rollOffLevelDB separates the two edge verdicts. The discriminator is
	// where the level curve is when the quality curve breaks, not a
	// subtraction of the two — under pure attenuation MER does not track level
	// one-for-one (15 dB of MER for 3.8 dB of level in the measured case).
	// Level down by more than this where MER broke reads as ROLL-OFF;
	// anything flatter — or rising, which is the 2026-08-08 signature — reads
	// as GROUP DELAY.
	rollOffLevelDB = 2.0

	// depressedBelowFloorDB is how far below its mode's clean clip floor a
	// frame's median MER must sit before the band-flat verdicts (DISTORTION,
	// WEAK) are considered at all.
	depressedBelowFloorDB = 6.0
	// distortionExcessDB and weakMaxSNRdB split the band-flat depression by
	// what the path itself says. SNR is measured on the reference pair and is
	// blind to the transmitter's distortion by construction — identical in
	// both copies, it cancels — so cells sitting well below what the path
	// reports it could carry is the far transmitter's drive, while an SNR
	// down at the cells' own level is simply a weak signal. The excess form
	// rather than an absolute SNR threshold because an ordinary noisy channel
	// also has depressed MER, with SNR depressed right alongside it.
	distortionExcessDB = 8.0
	weakMaxSNRdB       = 12.0 // in-band
)

// fftN and binHz are the OFDM numerology behind the bin indices a sounding
// carries: 1024 bins at 48 kHz, 46.875 Hz apart. Data, not an import — a
// sounding's CarLo/CarHi mean nothing without them, and the wideband SNR
// conversion 10*log10(fftN/(2*nCar)) is a property of the profile: 10.10 dB at
// 50 carriers, 11.53 at 36, 7.14 at 99. TestWidebandGapMatchesTheProfiles pins
// those figures against phy/ofdm's own estimator tests.
const (
	fftN  = 1024.0
	binHz = 48000.0 / fftN
)

// Hz converts a carrier bin index to its centre frequency.
func Hz(bin int) float64 { return float64(bin) * binHz }

// WidebandGapDB is what to subtract from the in-band SNR to state it over the
// whole sample band, which is what other modems' host dialects mean by SNR.
func WidebandGapDB(nCar int) float64 { return 10 * math.Log10(fftN/(2*float64(nCar))) }

// clipFloorDB is each mode's MER on a perfect wire — the transmitter's own
// clip-and-refilter distortion, nothing else. Copied from the measured table
// pinned by phy/ofdm's TestPerfectWireFloorIsTheTransmittersOwnClipping; it is
// a table and not a formula because it is not monotonic in the ladder (the
// floors group by clip threshold, not by constellation). If that test's table
// moves, this one moves with it.
var clipFloorDB = map[string]float64{
	"BPSK-1/2":   26.0,
	"QPSK-1/2":   26.0,
	"QPSK-3/4":   26.4,
	"QAM16-1/2":  33.2,
	"QAM16-3/4":  34.4,
	"QAM64-1/2":  36.1,
	"QAM64-3/4":  38.1,
	"QAM256-3/4": 36.3,
}

// Profile is one catalogue entry, passed in as data so this package imports
// nothing from the modem. The catalogue is what makes a recommendation honest:
// the recommendation is always a profile that exists, never a carrier range
// the modem cannot build.
type Profile struct {
	Name         string
	CarLo, CarHi int
	Carriers     int
	DataCells    int // data carriers per symbol, for the throughput figure
}

// Verdict names a fault class. Verdicts name the band and the profile, never a
// component: the output is a claim about this modem including its own
// equaliser, not about anyone's hardware (maintainer decision item 4b).
type Verdict int

const (
	VerdictNone Verdict = iota
	VerdictRollOff
	VerdictGroupDelay
	VerdictDistortion
	VerdictWeak
)

// Token renders the verdict as a closed-set token safe for a line-delimited
// socket. Every string here is compiled in; nothing that arrived off the air
// can reach it.
func (v Verdict) Token() string {
	switch v {
	case VerdictRollOff:
		return "ROLLOFF"
	case VerdictGroupDelay:
		return "GROUPDELAY"
	case VerdictDistortion:
		return "DISTORTION"
	case VerdictWeak:
		return "WEAK"
	}
	return "NONE"
}

// Carrier is one row of the combined shape. Both columns are dB relative to
// the station's own mid-band median — never absolute, which lives on the SNR
// line and nowhere else.
type Carrier struct {
	Hz      float64
	Pilot   bool
	LevelDB float64 // relative, cross-frame median of per-frame medians
	MERdB   float64 // relative, same combination
}

// Suggestion is a profile recommendation. Nothing ever applies it: a station
// that unilaterally narrows goes deaf to the peer it was working, so the
// operator rebuilds both ends or neither.
type Suggestion struct {
	Prof                Profile
	CellsNow, CellsKept int     // data cells per symbol, current vs suggested
	PerCarrierGainDB    float64 // 10*log10(carriersNow/carriersKept), the offsetting gain
	Reason              string  // built locally, never from the air
}

// Report is one analysis pass over the accumulated window. It carries
// timestamps rather than ages: this package has no clock, and the consumer —
// which does — judges staleness against MaxAge.
type Report struct {
	ProfName     string
	CarLo, CarHi int

	Frames int       // measurement-bearing soundings ever accumulated
	LastAt time.Time // when the newest arrived; zero if none ever has

	SNRdB         float64 // in-band; subtract WidebandGapDB for the wideband figure
	SNRValid      bool
	SNRAt         time.Time // when the SNR was measured — it can outlive the shape
	WidebandGapDB float64

	Window   int // soundings the shape below combined
	Excluded int // soundings in the ring the validity gates rejected
	// Pinned marks the probe regime: a frame this station asked for, at the
	// pinned reference mode. It is what licenses a verdict from a window of
	// one, and the renderer reads it so a probe is not reported as a passive
	// window that came up short. See ProbeReport.
	Pinned bool

	Carriers []Carrier

	Verdict            Verdict
	BandLoHz, BandHiHz float64 // the band the verdict names
	ConfHigh           bool
	ConfNote           string // why confidence was downgraded; built locally

	Suggest  *Suggestion
	RunnerUp *Suggestion
	// NoFit: carriers failed but no catalogue profile avoids all of them.
	// UsableLoHz/UsableHiHz name where the longest usable run ends, which is
	// the honest answer when there is no profile to name.
	NoFit                  bool
	UsableLoHz, UsableHiHz float64

	Blocks phy.BlockStatus // the newest block map, for the locator row

	// InputPeak is the receiver's own converter level over the window,
	// normalised to full scale; zero means the caller did not say. See
	// HeadroomDB and CrestGuardDB.
	InputPeak float64

	// ReturnPeak is the other direction of a probe: the asking station's own
	// converter level while the answer arrived, normalised to full scale.
	// Zero means nobody said, and is what every passive report carries, since
	// a passive report is about one receiver and has one direction.
	//
	// It is set by whoever ran the probe, after the analysis and beside it:
	// it takes no part in the verdict, which is about the direction the far
	// station measured. It is here so that the one report that has both
	// stations' levels in one place can show them together. See LevelGapDB.
	ReturnPeak float64
}

// HeadroomDB is how far this receiver's converter stayed below full scale.
// Positive, larger is safer; zero when InputPeak was never reported.
func (r Report) HeadroomDB() float64 { return headroomDB(r.InputPeak) }

// ReturnHeadroomDB is HeadroomDB for the other direction of a probe: how far
// the asking station's own converter stayed below full scale while the answer
// arrived. Zero when ReturnPeak was never reported.
func (r Report) ReturnHeadroomDB() float64 { return headroomDB(r.ReturnPeak) }

func headroomDB(peak float64) float64 {
	if peak <= 0 {
		return 0
	}
	return -20 * math.Log10(peak)
}

// LevelGapDB is how far the two directions of a probe may differ in converter
// headroom before the report says so in words.
//
// It rests on one fault and is a choice, not a calibration. 2026-09-03: one
// station's converter peaked 6.5 dB under full scale and the other's 16.0.
// Each printed its own figure every five seconds, neither could see the
// 9.5 dB between them, and an evening went to the shaped verdict the
// overloaded one produced. Eight is under that by more than the figures
// wander in the one test the tree holds: the far one crosses the air in
// half-decibel steps, and on the simulated cable, set 10 dB apart, the link
// test TestAProbeSeesALevelDifferenceBetweenTheDirections read 9.5 to 10.3
// over 60 probes, the far figure 6.5 every time. A wider spread was seen
// once, 8.4 to 10.8 over 23 probes, in scratch tests, some of which reset
// the hold during the probe (every 50 ms, and every 500 ms). Those tests are
// not in the tree, so nothing here reproduces the figure; if it holds on a
// real link, eight is 0.4 dB from missing a 10 dB difference. What would
// move the margin is what nobody has yet collected, the headroom pairs of
// probes between stations that work.
//
// What is compared is each converter's held peak: the loudest thing it has
// heard since the status line last reset the hold, read when the frame has
// been decoded. That bounds what a difference can mean, and the report is
// worded to the bound:
//
//   - With an open squelch the loudest thing can be the hiss and not the far
//     station's audio, so a difference says the two inputs are set
//     differently and does not, by itself, say whose transmit audio is hot.
//   - Neither figure is latched to its frame. A reset that lands after the
//     frame's audio and before the read leaves the hold holding whatever came
//     next. An emptied hold is reported as unsaid and compares nothing (in
//     the scratch runs that reset it twenty times a second, one probe in
//     eight read one; no committed test resets the hold during a probe); a hold
//     refilled by an idle channel in that gap would read as a large
//     difference that is not there. At the status line's five seconds the gap
//     is a small part of the period, and it is the same for the figure a
//     probe answer has always stated. Latching the peak with the sounding, in
//     the radio, closes it.
const LevelGapDB = 8.0

// entry is one accepted sounding, already median-referenced. Per-frame
// referencing happens here, before anything is combined across frames: every
// known bias in MER — decision snapping, the per-mode clip threshold, the code
// rate — is flat in frequency within one frame, so a within-frame difference
// cancels all of them exactly, and a window spanning a mode change stays
// valid because every member was normalised before it joined.
type entry struct {
	relMER, relLvl []float64
	bits           int
	medMER         float64 // absolute median over data cells, for the flat verdicts
	floorGap       float64 // clip floor minus median MER; how far off saturation
	hasFloor       bool
	excluded       bool
	blocks         phy.BlockStatus
}

// Accumulator holds the bounded sounding window. RAM only, process lifetime
// only: this is the whole of what the station retains from listening, it is
// never persisted, and it is never transmitted.
//
// Not safe for concurrent use; the owner locks.
// Accumulator folds soundings into one shape.
//
// It does NOT segregate by sender, and cannot: a sounding is a physical-layer
// measurement taken inside the demodulator, before any callsign has been
// parsed out of the frame it came from. Every sounding a station hears —
// whoever sent it, to whoever — lands in the same window.
//
// On a two-station link that is exactly right and invisible. On a net it is a
// real limitation: your view of a strong local station and a distant weak one
// average into a shape describing neither, and a chart labelled with one
// callsign would be attributing another station's path to it. Callers must
// therefore label honestly — cmd/sterna names a station only while one
// station is all it has heard — and the fix is Stage C, which pairs each
// frame with the sounding it produced, as the design anticipated when it put
// soundings on their own channel rather than widening the frames channel.
//
// The payoff is worth naming, because it is the diagnostic nothing else in
// amateur radio offers: once soundings are per-sender, a station can compare
// the peers it hears against each other. If five arrive clean and one arrives
// dispersed, the odd one out is that station's transmitter, not this
// receiver — the swap test that found a failing interface on this bench,
// generalised, and available without transmitting anything.
type Accumulator struct {
	profName     string
	carLo, carHi int
	pilot        []bool

	ring []entry // newest last, len <= window

	frames   int
	lastAt   time.Time
	snrDB    float64
	snrValid bool
	snrAt    time.Time
	blocks   phy.BlockStatus
	// inputPeak is the loudest normalised converter level seen while this
	// window was being measured, or zero if the caller never said. It is
	// deliberately not derived from the soundings: every figure in them is
	// relative to the frame's own median, which is exactly the normalisation
	// that hides an overloaded front end.
	inputPeak float64
}

// NewAccumulator returns an empty window.
func NewAccumulator() *Accumulator { return &Accumulator{} }

// Frames reports how many measurement-bearing soundings have ever been added.
func (a *Accumulator) Frames() int { return a.frames }

// NoteInputPeak records the receiver's own converter level, normalised to
// full scale, while this window was being measured. Callers that do not know
// it say nothing and the headroom check stays silent, which is the honest
// default: an unknown level must not read as a good one.
func (a *Accumulator) NoteInputPeak(p float64) {
	if p > a.inputPeak {
		a.inputPeak = p
	}
}

// Add folds one sounding in. StageAcquired soundings are ignored outright:
// they carry a level shape and nothing that has passed a CRC, and no number
// this package reports may be derived from unvalidated noise.
func (a *Accumulator) Add(s phy.Sounding) {
	if s.Stage == phy.StageAcquired {
		return
	}
	n := s.CarHi - s.CarLo + 1
	if n <= 0 || len(s.MERdB) != n || len(s.LevelDB) != n || len(s.Pilot) != n {
		return
	}
	if a.frames == 0 || s.CarLo != a.carLo || s.CarHi != a.carHi {
		// A profile change is a rebuild in practice, but nothing here may
		// combine arrays from two different carrier layouts.
		*a = Accumulator{}
		a.carLo, a.carHi = s.CarLo, s.CarHi
		a.pilot = append([]bool(nil), s.Pilot...)
	}
	a.profName = s.ProfName
	a.frames++
	a.lastAt = s.At
	if s.SNRValid {
		a.snrDB, a.snrValid, a.snrAt = s.SNRdB, true, s.At
	}
	if s.Blocks.Total > 0 {
		a.blocks = s.Blocks
	}

	e := makeEntry(s)
	a.ring = append(a.ring, e)
	if len(a.ring) > window {
		a.ring = a.ring[len(a.ring)-window:]
	}
}

// makeEntry median-references one sounding and runs the two validity gates.
func makeEntry(s phy.Sounding) entry {
	n := len(s.MERdB)
	dataMed := medianWhere(s.MERdB, func(i int) bool { return !s.Pilot[i] })
	lvlMed := medianWhere(s.LevelDB, func(int) bool { return true })

	e := entry{
		relMER: make([]float64, n),
		relLvl: make([]float64, n),
		bits:   s.ModeBits,
		medMER: dataMed,
		blocks: s.Blocks,
	}
	for i := 0; i < n; i++ {
		e.relMER[i] = s.MERdB[i] - dataMed
		if v := s.LevelDB[i]; math.IsInf(v, 0) || math.IsNaN(v) {
			// A dead bin in the raw estimate. -40 relative is below anything a
			// working carrier produces and above -Inf, which no median or
			// display survives.
			e.relLvl[i] = -40
		} else {
			e.relLvl[i] = v - lvlMed
		}
	}
	if floor, ok := clipFloorDB[s.ModeName]; ok {
		e.floorGap, e.hasFloor = floor-dataMed, true
		if e.floorGap < floorMarginDB {
			// Compression guard: the frame is at its own clip floor, so the
			// shape is saturated and understates everything. Low confidence:
			// shown, never recommended from.
			e.excluded = true
		}
	}
	if pilotDisagreement(s, dataMed) > pilotDisagreeDB {
		// The pilots are a decision-free control measured against a known
		// value; the data cells are decision-directed and can flatter a frame
		// whose decisions were wrong. When the two shapes part company the
		// data shape is fiction.
		e.excluded = true
	}
	return e
}

// pilotDisagreement measures how far the pilot shape sits from the data shape,
// in dB, as a median over the pilots: each pilot against the median of the
// data cells within three carriers of it, both shapes referenced to their own
// medians so the estimators' different denominatorless offsets cancel.
func pilotDisagreement(s phy.Sounding, dataMed float64) float64 {
	pilotMed := medianWhere(s.MERdB, func(i int) bool { return s.Pilot[i] })
	var ds []float64
	for i := range s.MERdB {
		if !s.Pilot[i] {
			continue
		}
		var local []float64
		for j := max(0, i-3); j < min(len(s.MERdB), i+4); j++ {
			if !s.Pilot[j] {
				local = append(local, s.MERdB[j]-dataMed)
			}
		}
		if len(local) == 0 {
			continue
		}
		ds = append(ds, math.Abs((s.MERdB[i]-pilotMed)-median(local)))
	}
	if len(ds) == 0 {
		return 0
	}
	return median(ds)
}

// Report runs the analysis over the current window against the catalogue.
func (a *Accumulator) Report(catalogue []Profile) Report {
	return a.report(catalogue, minWindow)
}

// ProbeReport analyses a single sounding taken in the probe regime: a frame
// this station asked for, transmitted at the pinned reference mode.
//
// It is the same shape, the same classifier and the same recommender — only
// the window gate is lifted, and only because the two regimes differ in
// exactly that. Passive soundings are whatever traffic happened to arrive, so
// one of them is one realisation and a single burst hit must not move a
// recommendation that costs 29% of throughput. A probe is a frame we chose, at
// a constellation we chose, and the caller pays for each one in airtime at both
// stations — waiting for eight would be four minutes of somebody else's
// transmitter at the default responder budget.
//
// What is given up is real and is not hidden: one probe is still one
// realisation, so an impulse during that frame reads as a fault. It is bounded
// by the report never being applied automatically, by the operator being the
// one who acts, and by a second attempt being cheap.
//
// The second result is false when the sounding carries nothing to analyse.
// inputPeak is the measuring station's own converter level, normalised to
// full scale, or zero when it did not say — a PONG from a station that does
// not carry the field, or one that could not measure it. Zero keeps the
// headroom check silent, which is the honest reading of silence.
func ProbeReport(s phy.Sounding, catalogue []Profile, inputPeak float64) (Report, bool) {
	a := NewAccumulator()
	a.Add(s)
	a.NoteInputPeak(inputPeak)
	if a.Frames() == 0 {
		return Report{}, false
	}
	rep := a.report(catalogue, 1)
	rep.Pinned = true
	return rep, true
}

func (a *Accumulator) report(catalogue []Profile, minimum int) Report {
	rep := Report{
		ProfName: a.profName,
		CarLo:    a.carLo,
		CarHi:    a.carHi,
		Frames:   a.frames,
		LastAt:   a.lastAt,
		SNRdB:    a.snrDB,
		SNRValid: a.snrValid,
		SNRAt:    a.snrAt,
		ConfHigh: true,
		Blocks:   a.blocks,
	}
	if a.frames == 0 {
		return rep
	}
	rep.WidebandGapDB = WidebandGapDB(a.carHi - a.carLo + 1)

	var inc []entry
	for _, e := range a.ring {
		if !e.excluded {
			inc = append(inc, e)
		}
	}
	rep.Window, rep.Excluded = len(inc), len(a.ring)-len(inc)
	if len(inc) == 0 {
		return rep
	}

	// Combine across frames: median, never mean. One frame is one
	// realisation, and a single burst hit must not move anything.
	n := a.carHi - a.carLo + 1
	mer := make([]float64, n)
	lvl := make([]float64, n)
	for i := 0; i < n; i++ {
		mi := make([]float64, len(inc))
		li := make([]float64, len(inc))
		for k, e := range inc {
			mi[k], li[k] = e.relMER[i], e.relLvl[i]
		}
		mer[i], lvl[i] = median(mi), median(li)
		rep.Carriers = append(rep.Carriers, Carrier{
			Hz: Hz(a.carLo + i), Pilot: a.pilot[i],
			LevelDB: lvl[i], MERdB: mer[i],
		})
	}

	if len(inc) < minimum {
		// Shape shown, judgement withheld: verdicts and recommendations wait
		// for the window.
		return rep
	}

	rep.Verdict, rep.BandLoHz, rep.BandHiHz = classify(mer, lvl, inc, rep.SNRdB, rep.SNRValid, a.carLo)
	recommend(&rep, mer, catalogue)
	rep.InputPeak = a.inputPeak
	corroborate(&rep, inc, a.carLo, a.carHi)
	checkHeadroom(&rep)
	return rep
}

// classify names the fault class. The discriminator between the two edge
// verdicts is where the level curve is when the quality curve breaks:
//
//	MER bad AND level down          -> ROLL-OFF
//	MER bad AND level flat or up    -> GROUP DELAY
//
// Written this way the GROUP DELAY branch is reachable when the level looks
// excellent, which is the property the 2026-08-08 fault requires: written as
// "both curves fall together" it would not fire at all.
func classify(mer, lvl []float64, inc []entry, snr float64, snrValid bool, carLo int) (Verdict, float64, float64) {
	// A fault is a band, not a cell, and both edge verdicts describe a path
	// that degrades toward one end of it. Two rules follow, and the field
	// taught both on the first day this ran on real radios: a healthy
	// handheld link decoding 38 of 40 frames up to QAM64-3/4 was declared
	// GROUP DELAY sixty-one times in seven minutes, on the strength of one
	// interior carrier 6 dB below its own mid-band.
	//
	// So the run must be a run — a single marginal cell is a marginal cell,
	// shown in the table and left out of the verdict — and it must reach an
	// edge of the measured band, because that is the only shape either fault
	// physically takes and the only shape narrowing could ever answer. An
	// interior notch is real and is displayed, but no catalogue profile
	// avoids it, and calling it group delay tells the operator to distrust a
	// path that is working.
	//
	// The run is the longest contiguous one, not first-bad to last-bad: that
	// arithmetic reported two isolated cells at opposite ends as a single
	// fault spanning the entire band.
	loBad, hiBad := -1, -1
	best := 0
	for i := 0; i <= len(mer); i++ {
		if i < len(mer) && mer[i] < -DStep {
			continue
		}
		j := i - 1
		k := j
		for k >= 0 && mer[k] < -DStep {
			k--
		}
		if n := j - k; n > best {
			best, loBad, hiBad = n, k+1, j
		}
	}
	atEdge := loBad == 0 || hiBad == len(mer)-1
	var lvlAtBad []float64
	if best >= minBadRun && atEdge {
		lvlAtBad = append(lvlAtBad, lvl[loBad:hiBad+1]...)
	} else {
		loBad = -1
	}
	if loBad >= 0 {
		if median(lvlAtBad) < -rollOffLevelDB {
			return VerdictRollOff, Hz(carLo + loBad), Hz(carLo + hiBad)
		}
		return VerdictGroupDelay, Hz(carLo + loBad), Hz(carLo + hiBad)
	}

	// The band is flat. The remaining verdicts are absolute questions, so
	// they go to absolute instruments: the frame's distance below its own
	// mode's clean clip floor, and the reference-pair SNR. A shaped fault was
	// handled above — SNR under-reports ISI by construction (1 dB of SNR
	// against 7 dB of MER, measured), which is exactly why it gets no vote
	// there — but for a band-flat depression its blindness is the tool:
	// cells sitting far below what the path says it can carry is the far
	// transmitter's own distortion.
	var gaps, meds []float64
	dense := 0
	for _, e := range inc {
		if e.hasFloor {
			gaps = append(gaps, e.floorGap)
		}
		meds = append(meds, e.medMER)
		if e.bits >= 4 {
			dense++
		}
	}
	if len(gaps) == 0 || median(gaps) < depressedBelowFloorDB || !snrValid {
		return VerdictNone, 0, 0
	}
	// DISTORTION is suppressed below QAM16 in the passive view: at BPSK/QPSK
	// the clip floor already dominates and the classification is not worth
	// reporting, so a band-flat depression there is WEAK or nothing.
	if snr-median(meds) >= distortionExcessDB && dense > len(inc)/2 {
		return VerdictDistortion, 0, 0
	}
	if snr <= weakMaxSNRdB {
		return VerdictWeak, 0, 0
	}
	return VerdictNone, 0, 0
}

// recommend picks the widest catalogue profile whose whole carrier range is
// usable. The level array is not an input to this function and must not
// become one: it is carried in a separate field and passed to classify as a
// separate argument precisely so nobody can slip it into the selector — on
// the 2026-08-08 path, level said +10 dB at 375 Hz, and a level-driven
// selector picks the one region that does not work.
//
// Monotonicity is the honesty property: candidates are confined to the
// carrier range actually measured, so this can only ever recommend narrowing
// to a nested profile — never widening, because there is no evidence about
// carriers nobody transmitted on.
func recommend(rep *Report, mer []float64, catalogue []Profile) {
	usable := make([]bool, len(mer))
	allUsable := true
	for i := range mer {
		usable[i] = mer[i] >= -DStep
		allUsable = allUsable && usable[i]
	}

	fits := func(p Profile) bool {
		if p.CarLo < rep.CarLo || p.CarHi > rep.CarHi {
			return false // outside the measured range: no evidence, no vote
		}
		for b := p.CarLo; b <= p.CarHi; b++ {
			if !usable[b-rep.CarLo] {
				return false
			}
		}
		return true
	}
	cands := append([]Profile(nil), catalogue...)
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Carriers > cands[j].Carriers })

	var fitting []Profile
	var current *Profile
	for i, p := range cands {
		if p.CarLo == rep.CarLo && p.CarHi == rep.CarHi {
			current = &cands[i]
		}
		if fits(p) {
			fitting = append(fitting, p)
		}
	}

	if allUsable || (len(fitting) > 0 && fitting[0].CarLo == rep.CarLo && fitting[0].CarHi == rep.CarHi) {
		return // the profile in use fits; there is nothing to suggest
	}
	if len(fitting) == 0 {
		// No catalogue profile avoids the fault. Say so and name the two
		// frequencies where the longest usable run ends rather than invent a
		// carrier range the modem cannot build.
		rep.NoFit = true
		lo, hi := longestRun(usable)
		if lo >= 0 {
			rep.UsableLoHz, rep.UsableHiHz = Hz(rep.CarLo+lo), Hz(rep.CarLo+hi)
		}
		return
	}
	rep.Suggest = suggestion(fitting[0], current)
	if len(fitting) > 1 {
		rep.RunnerUp = suggestion(fitting[1], current)
		rep.RunnerUp.Reason = "narrower than the recommendation; every carrier it needs also cleared " +
			"the threshold, so it is the fallback if the recommendation still fails"
	}
}

func suggestion(p Profile, current *Profile) *Suggestion {
	s := &Suggestion{Prof: p, CellsKept: p.DataCells}
	if current != nil {
		s.CellsNow = current.DataCells
		if p.Carriers > 0 && current.Carriers > 0 {
			// The cell-count loss travels with its offsetting gain: fewer
			// carriers at constant transmit power is more power per carrier,
			// computable from the profiles alone. "-29% cells" alone reads as
			// pure loss and is not.
			s.PerCarrierGainDB = 10 * math.Log10(float64(current.Carriers)/float64(p.Carriers))
		}
	}
	s.Reason = "the widest catalogue profile whose carriers all cleared the usable threshold"
	return s
}

// CrestGuardDB is the headroom below full scale under which an overloaded
// receiver front end cannot be excluded as the cause of a shaped verdict.
//
// It is the waveform's own crest factor, not a tuned number: an OFDM burst
// measures 12 to 14.5 dB peak-to-RMS on this bench (the 2026-08-04
// acknowledgement pair read 14.3 and 14.5 dB, and the level meter has its own
// crest column). A converter with less headroom than the signal's crest is
// being asked to hold peaks it cannot, and the intermodulation that follows
// lands on the carriers nearest the band edges — which is indistinguishable,
// in MER shape alone, from group delay or roll-off.
//
// The value is the TOP of that measured range, not the bottom. 12 dB was the
// first choice and it was the permissive end: a burst whose crest is 14.5 dB
// clips its peaks in a converter holding 13 dB, and a guard set at 12 calls
// that healthy. Choosing the top means the guard is silent only when peak
// clipping is excluded for every crest factor this waveform has been measured
// at, which is what "cannot be excluded" has to mean to be worth saying.
//
// Consistent with, but not derived from, an on-air failure on 2026-09-04: a
// receiver at 13.8 dB of headroom decoded nothing at all — 126 gated bursts,
// zero frames — and worked at 19.6 dB. That observation is confounded (two
// levels moved together) and is recorded as corroboration rather than as the
// reason.
//
// Measured 2026-09-03, on two stations hearing the same transmissions: the
// healthy one ran 16.0 dB of headroom, the faulty one 6.5 dB. The faulty one
// reported GROUP DELAY between 1031 and 1078 Hz, complete with "turning gain
// down will not help; neither will turning it up". Turning gain down fixed it
// completely — 16 B/s to 195 B/s, top rung held, verdict NONE. The verdict
// was not merely uncertain; it was confidently wrong in the direction that
// sends an operator at their hardware.
const CrestGuardDB = 14.5

// checkHeadroom downgrades a shaped verdict when this receiver was running on
// too little headroom for it to be trusted.
//
// Only the shaped verdicts are affected. GROUP DELAY and ROLL-OFF are claims
// about a band, and an overloaded converter fakes both. DISTORTION already
// names overdrive, WEAK is an absolute-level claim that thin headroom
// contradicts rather than mimics, and VerdictNone has nothing to downgrade.
//
// The check is silent when InputPeak is zero: a level nobody reported must
// not read as a good one.
func checkHeadroom(rep *Report) {
	if rep.Verdict != VerdictGroupDelay && rep.Verdict != VerdictRollOff {
		return
	}
	if rep.InputPeak <= 0 {
		return
	}
	h := rep.HeadroomDB()
	if h >= CrestGuardDB {
		return
	}
	rep.ConfHigh = false
	rep.ConfNote = fmt.Sprintf("this receiver peaked %.1f dB below full scale, "+
		"less headroom than the waveform's own %.0f dB crest factor, so an "+
		"overloaded input cannot be excluded — it depresses the band edges in "+
		"the same shape. Reduce receive gain until the peak sits below "+
		"-%.0f dBFS and read this verdict again before believing it",
		h, CrestGuardDB, CrestGuardDB)
}

// corroborate checks the verdict against the block map. The interleaver
// writes column-wise and reads row-wise, so block index is monotone in
// carrier index — a ~31-bin pass/fail spectrum for free, on frames whose
// payload died. It is a locator, never a metric: if the verdict says one end
// of the band and the failed blocks sit at the other, confidence goes down
// and the report says so.
func corroborate(rep *Report, inc []entry, carLo, carHi int) {
	if rep.Verdict != VerdictRollOff && rep.Verdict != VerdictGroupDelay {
		return
	}
	var pos []float64
	for _, e := range inc {
		if e.blocks.Total < 2 {
			continue
		}
		for b, ok := range e.blocks.OK {
			if !ok {
				pos = append(pos, (float64(b)+0.5)/float64(e.blocks.Total))
			}
		}
	}
	if len(pos) == 0 {
		return // nothing failed on the window's frames; nothing to check against
	}
	mid := (rep.BandLoHz + rep.BandHiHz) / 2
	span := Hz(carHi) - Hz(carLo)
	rel := (mid - Hz(carLo)) / span // 0 = bottom of band, 1 = top
	mp := median(pos)
	if (rel < 0.5 && mp > 0.65) || (rel > 0.5 && mp < 0.35) {
		rep.ConfHigh = false
		rep.ConfNote = "the failed blocks sit at the other end of the band from the verdict, " +
			"which the interleaver's block-to-carrier order says should not happen; " +
			"treat this verdict as low confidence"
	}
}

// longestRun finds the longest contiguous true run; -1,-1 when none.
func longestRun(ok []bool) (int, int) {
	bestLo, bestHi, curLo := -1, -1, -1
	for i := range ok {
		if !ok[i] {
			curLo = -1
			continue
		}
		if curLo < 0 {
			curLo = i
		}
		if bestLo < 0 || i-curLo > bestHi-bestLo {
			bestLo, bestHi = curLo, i
		}
	}
	return bestLo, bestHi
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	s := append([]float64(nil), x...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// medianWhere is the median over the finite values at indices the predicate
// admits.
func medianWhere(x []float64, keep func(int) bool) float64 {
	var v []float64
	for i, val := range x {
		if keep(i) && !math.IsInf(val, 0) && !math.IsNaN(val) {
			v = append(v, val)
		}
	}
	return median(v)
}
