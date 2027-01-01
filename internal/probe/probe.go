// Package probe is the probe exchange: the two frames that let one station ask
// another what its transmissions actually sound like on arrival, and the policy
// that keeps an answering station from becoming a beacon with a stranger's
// finger on the key.
//
// It is pure. It imports the wire format, the analyser and the waveform
// boundary — nothing from the radio, the session or the network — so the whole
// exchange is testable with no hardware and no sockets.
//
// # Why every field is a fixed-width number
//
// A PONG arrives from an unauthenticated stranger, and the host interface
// writes to a line-delimited socket. Nothing decoded here is a string,
// nothing decoded here is free text, and nothing decoded here has a length that
// is not derivable from the octets that precede it. Numbers cross the air; text
// is rendered locally, from numbers that have been range-checked on decode.
//
// # Fail closed
//
// Every field is checked on decode, and a payload that fails any check is
// refused whole rather than repaired. That is the tree's rule applied to a
// frame nobody vouched for: a bad decode must be silent, never wrong. The cost
// of refusing a PONG is one probe that reports nothing; the cost of accepting a
// half-trusted one is a wrong verdict about somebody's station.
package probe

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/phy"
)

// Version is the ExtCapability payload version this package implements. It is
// octet 0 of both frames, and a payload carrying anything else is refused: the
// layout below is the only one whose fields this build can place.
const Version uint8 = 1

// PONG flag bits, octet 1 (§6.4).
const (
	// flagHeaderOnly: the measured frame's payload failed its CRC. The frame is
	// still a complete and valid MER profile — those are the measurements that
	// matter most — so this reports the stage, it does not invalidate anything.
	flagHeaderOnly uint8 = 1 << 0
	flagLevels     uint8 = 1 << 1 // the pilot level array is present
	flagBlockMap   uint8 = 1 << 2 // the block map is present
	flagWantReport uint8 = 1 << 3 // the responder would like a measurement back
	// flagStale is reserved for Stage C, which will use it to mark a
	// measurement that is not of the frame being answered. It MUST be zero
	// here, and a payload that sets it is refused rather than read as fresh —
	// reading a stale measurement as current is exactly the bug class the
	// staleness discipline exists to remove.
	flagStale uint8 = 1 << 4
	// flagHeadroom: one octet stating how far the measuring station's own
	// converter stayed below full scale — the level it held, not a switching
	// click (see the radio's peakMeter). Optional because a station may not
	// know it, and because every build before this one did not send it — a
	// receiver that does not set the bit is not broken, it is older.
	flagHeadroom uint8 = 1 << 5

	knownPongFlags = flagHeaderOnly | flagLevels | flagBlockMap | flagWantReport | flagHeadroom
)

// PING flag bits, octet 1 (§6.4).
const (
	flagFullArray   uint8 = 1 << 0 // the caller wants the per-carrier array
	flagMeasurement uint8 = 1 << 1 // a measurement follows, in the PONG encoding

	knownPingFlags = flagFullArray | flagMeasurement
)

// The fixed part of the measurement, octets 0..11.
const fixedLen = 12

// Structural bounds. Each one rejects a payload that no conforming station
// could have produced, which is the only kind of range check worth having on a
// frame from a stranger.
const (
	// pilotStride is a property of the wire format, not of one waveform: the
	// level array rides at the pilot carriers only, so its length has to be
	// derivable from carLo and carHi alone. Pilots land on every seventh
	// carrier counting from carLo, which makes the count (nCar-1)/7+1 — 8 at 50
	// carriers, 6 at 36, 15 at 99, matching the profiles in the tree. A payload
	// whose carrier count breaks the congruence is refused, because its level
	// array would have no derivable length.
	pilotStride = 7

	// minCarriers is two pilots' worth. Below that the congruence is satisfied
	// trivially and nothing can be said about a shape.
	minCarriers = 8
	// maxCarriers is what two octets of bin index can address at all.
	maxCarriers = 256

	// maxBlocks is phy/ofdm's own clamp on the block count (Mode.BlocksFor),
	// and it is what bounds the block map at five octets plus its count.
	maxBlocks = 40

	// maxCFOHz is Nyquist at the 48 kHz sample rate. An offset larger than the
	// band it was measured in is not a measurement.
	maxCFOHz = 24000
)

// Quantisation steps, all from §6.4's table.
const (
	merFloorDB = -8.0 // 4-bit code 0x0
	merStepDB  = 2.0  // 4-bit code 0xF is therefore +22 dB
	snrStepDB  = 0.5
	lvlStepDB  = 0.5
	ppmStep    = 0.25
	timeUnit   = 200 * time.Millisecond
	cooldownU  = 4 * time.Second
)

// MERCeilingDB is where the 4-bit per-carrier field saturates.
//
// It sits 4 dB under the clean BPSK-1/2 floor of 26.0 dB
// (phy/ofdm's TestPerfectWireFloorIsTheTransmittersOwnClipping), which is the
// right end to lose: everything healthy pins here and nobody needs to know how
// healthy. It also means a probe measurement can never trip the analyser's
// compression guard, which excludes a frame sitting within 2 dB of its own clip
// floor — the wire cannot express a value that close to it.
const MERCeilingDB = merFloorDB + 15*merStepDB

var (
	ErrPayload = errors.New("probe: malformed capability payload")
	ErrVersion = errors.New("probe: unsupported capability version")
)

// Measurement is one station's report of what it heard, as it travels on the
// wire: numbers only, every one of them range-checked on decode.
type Measurement struct {
	// HeaderOnly reports that the measured frame's payload failed its CRC.
	HeaderOnly bool
	// WantReport asks the far end for a measurement on its next probe. It is a
	// request for information, never for a transmission — nothing in this
	// package acts on it automatically.
	WantReport bool

	// CarLo and CarHi are bin indices; Hz = bin * 46.875. The geometry travels
	// instead of a profile identifier so the array is self-describing against
	// whatever carrier layout the far station runs, including one this build
	// has never heard of.
	CarLo, CarHi int

	// ModeBits is bits per cell (1, 2, 4, 6 or 8) and Rate34 the code rate of
	// the frame that was measured.
	ModeBits int
	Rate34   bool

	SNRdB float64 // in-band, from the reference pair
	// ClockPPM saturates at +-32 ppm, which the field's 0.25 ppm step buys and
	// which is narrower than the medium: two USB sound cards drift up to ~200
	// ppm apart (docs/HARDWARE.md). A value at the rail therefore means "at
	// least this far out", exactly as the MER codes do at their ends, and the
	// resolution is spent where a clock offset is still correctable rather than
	// on stating how uncorrectable a hopeless one is.
	ClockPPM float64
	CFOHz    float64

	// Turnaround is decode-to-transmit at the answering station, and
	// ChannelWait is how much of it was spent waiting for a clear channel.
	// Together they let a slow answer be attributed correctly: channel
	// congestion is not a broken radio.
	Turnaround  time.Duration
	ChannelWait time.Duration
	// Cooldown is how long the answering station will ignore this caller.
	// Zero means it did not say.
	Cooldown time.Duration

	// MERdB is per carrier, carLo first, quantised to 2 dB and saturating at
	// MERCeilingDB. It is a shape; the scalars carry the precision.
	MERdB []float64
	// PilotLevelDB is one figure per pilot carrier, relative to the band mean.
	// Nil when the sender did not include it. The transmitted level is the
	// smoothed one, whose resolution is 609 Hz at any profile, so a sample
	// every seventh carrier is already oversampling.
	PilotLevelDB []float64

	// Blocks is the FEC block map: free, present on frames whose payload died,
	// and a ~31-bin pass/fail spectrum. A cross-check, never a substitute.
	Blocks phy.BlockStatus

	// InputPeak is the measuring station's own converter level over the
	// frame, normalised to full scale. Zero means it did not say.
	//
	// It is the only absolute figure here besides SNR, and it is here because
	// every other number in this payload is relative to the frame's own
	// median — the normalisation that makes a window comparable across modes
	// is exactly the one that hides an overloaded front end. Without it a
	// caller can be told GROUP DELAY by a station whose real problem is that
	// its receive gain is ten decibels too high, which is what happened on
	// 2026-09-03. Quantised to headroom in 0.5 dB steps, saturating at
	// 127.5 dB below full scale.
	InputPeak float64
}

// Carriers reports how many carriers a geometry covers.
func Carriers(carLo, carHi int) int { return carHi - carLo + 1 }

// PilotCount reports how many level samples a geometry carries. See
// pilotStride: this is what makes the level array's length derivable from the
// two geometry octets and nothing else.
func PilotCount(nCar int) int { return (nCar-1)/pilotStride + 1 }

// IsPilot reports whether the i-th carrier of a geometry is a pilot.
func IsPilot(i int) bool { return i%pilotStride == 0 }

// validGeometry rejects a carrier layout no conforming station could run.
func validGeometry(carLo, carHi int) error {
	if carLo < 1 {
		// Bin 0 is DC. No waveform puts a carrier there, so a payload claiming
		// one is not a measurement.
		return fmt.Errorf("%w: carLo %d is at or below DC", ErrPayload, carLo)
	}
	if carHi <= carLo {
		return fmt.Errorf("%w: carHi %d is not above carLo %d", ErrPayload, carHi, carLo)
	}
	n := Carriers(carLo, carHi)
	if n < minCarriers || n > maxCarriers {
		return fmt.Errorf("%w: %d carriers is outside %d..%d", ErrPayload, n, minCarriers, maxCarriers)
	}
	if (n-1)%pilotStride != 0 {
		return fmt.Errorf("%w: %d carriers breaks the pilot congruence, so the level "+
			"array has no derivable length", ErrPayload, n)
	}
	return nil
}

// validMode rejects a mode octet outside the ladder.
func validMode(bits int, rate34 bool) error {
	switch bits {
	case 1, 2, 4, 6, 8:
	default:
		return fmt.Errorf("%w: %d bits per cell is not a mode", ErrPayload, bits)
	}
	if bits == 1 && rate34 {
		// BPSK-3/4 is not on the ladder; a frame claiming it was not sent by a
		// conforming station.
		return fmt.Errorf("%w: BPSK at rate 3/4 is not a mode", ErrPayload)
	}
	return nil
}

// ModeName renders the measured frame's mode as a compiled-in token. Built
// from two range-checked numbers, never from anything that arrived as text.
func (m Measurement) ModeName() string {
	base := ""
	switch m.ModeBits {
	case 1:
		base = "BPSK"
	case 2:
		base = "QPSK"
	case 4:
		base = "QAM16"
	case 6:
		base = "QAM64"
	case 8:
		base = "QAM256"
	default:
		return ""
	}
	if m.Rate34 {
		return base + "-3/4"
	}
	return base + "-1/2"
}

// EncodePong serialises a measurement as the PONG's ExtCapability payload.
func EncodePong(m Measurement) ([]byte, error) {
	if err := validGeometry(m.CarLo, m.CarHi); err != nil {
		return nil, err
	}
	if err := validMode(m.ModeBits, m.Rate34); err != nil {
		return nil, err
	}
	n := Carriers(m.CarLo, m.CarHi)
	if len(m.MERdB) != n {
		return nil, fmt.Errorf("%w: %d MER values for %d carriers", ErrPayload, len(m.MERdB), n)
	}
	if m.PilotLevelDB != nil && len(m.PilotLevelDB) != PilotCount(n) {
		return nil, fmt.Errorf("%w: %d level values for %d pilots",
			ErrPayload, len(m.PilotLevelDB), PilotCount(n))
	}
	if m.Blocks.Total > maxBlocks || m.Blocks.Total < 0 ||
		(m.Blocks.Total > 0 && len(m.Blocks.OK) != m.Blocks.Total) {
		return nil, fmt.Errorf("%w: block map claims %d blocks with %d results",
			ErrPayload, m.Blocks.Total, len(m.Blocks.OK))
	}

	var flags uint8
	if m.HeaderOnly {
		flags |= flagHeaderOnly
	}
	if m.PilotLevelDB != nil {
		flags |= flagLevels
	}
	if m.Blocks.Total > 0 {
		flags |= flagBlockMap
	}
	if m.WantReport {
		flags |= flagWantReport
	}
	if m.InputPeak > 0 {
		flags |= flagHeadroom
	}

	out := make([]byte, fixedLen, fixedLen+(n+1)/2+PilotCount(n)+1+maxBlocks/8)
	out[0] = Version
	out[1] = flags
	out[2] = uint8(m.CarLo)
	out[3] = uint8(m.CarHi)
	mode := uint8(m.ModeBits)
	if m.Rate34 {
		mode |= 0x10
	}
	out[4] = mode
	out[5] = quantS8(m.SNRdB, snrStepDB)
	out[6] = quantS8(m.ClockPPM, ppmStep)
	cfo := 0
	if !math.IsNaN(m.CFOHz) {
		cfo = int(math.Min(math.Max(math.Round(m.CFOHz), -maxCFOHz), maxCFOHz))
	}
	out[7] = uint8(uint16(int16(cfo)) >> 8) //nolint:gosec // bounded to +-maxCFOHz above
	out[8] = uint8(uint16(int16(cfo)))      //nolint:gosec // bounded to +-maxCFOHz above
	out[9] = quantU8(m.Turnaround, timeUnit)
	out[10] = quantU8(m.ChannelWait, timeUnit)
	out[11] = quantU8(m.Cooldown, cooldownU)

	// Two carriers per octet, low nibble first, carLo first. An odd carrier
	// count leaves the last high nibble as padding, and it is written as zero
	// because the decoder refuses anything else — a payload cannot smuggle
	// octets through a field that is not read.
	mer := make([]byte, (n+1)/2)
	for i, v := range m.MERdB {
		code := quantMER(v)
		if i%2 == 0 {
			mer[i/2] |= code
		} else {
			mer[i/2] |= code << 4
		}
	}
	out = append(out, mer...)

	for _, v := range m.PilotLevelDB {
		out = append(out, quantS8(v, lvlStepDB))
	}

	if m.InputPeak > 0 {
		// Headroom, not level: the number is positive, larger is safer, and
		// it saturates gracefully at the quiet end where precision does not
		// matter. A level would need a sign for the one direction that never
		// occurs.
		h := -20 * math.Log10(m.InputPeak)
		if h < 0 {
			h = 0 // at or over full scale; there is no headroom to state
		}
		if h > 127.5 {
			h = 127.5
		}
		out = append(out, uint8(math.Round(h/lvlStepDB)))
	}

	if m.Blocks.Total > 0 {
		// The count octet departs from §6.4's table, which gives the map as
		// bits alone. It is needed: "one bit per FEC block" leaves the number of
		// meaningful bits unstated, and a padding zero read as "this block
		// failed" is a wrong measurement rather than a missing one. One octet
		// buys the difference between silent and wrong.
		out = append(out, uint8(m.Blocks.Total))
		bits := make([]byte, (m.Blocks.Total+7)/8)
		for i, ok := range m.Blocks.OK {
			if ok {
				bits[i/8] |= 1 << (i % 8)
			}
		}
		out = append(out, bits...)
	}
	return out, nil
}

// DecodePong parses a PONG's ExtCapability payload.
//
// Every field is checked, and the payload must be consumed exactly: a trailing
// octet means the sender and this decoder disagree about the layout, and a
// decoder that guesses which of them is right is how a wrong measurement gets
// reported as a real one.
func DecodePong(b []byte) (Measurement, error) {
	var m Measurement
	if len(b) < fixedLen {
		return m, fmt.Errorf("%w: %d octets, shorter than the fixed part", ErrPayload, len(b))
	}
	if b[0] != Version {
		return m, fmt.Errorf("%w: %d", ErrVersion, b[0])
	}
	flags := b[1]
	if flags&flagStale != 0 {
		// Stage C will use this bit for a measurement that is not of the frame
		// being answered. Until this build knows how to treat one, a payload
		// that sets it is refused rather than read as fresh.
		return m, fmt.Errorf("%w: the stale bit is reserved until Stage C", ErrPayload)
	}
	if unknown := flags &^ knownPongFlags; unknown != 0 {
		// Refused rather than ignored, and flagStale is why: a bit this build
		// does not know can change what the numbers mean, and reading a
		// measurement under the wrong meaning is worse than not reading it. A
		// Stage C station will set bit 4 only when it means it, and an older
		// station staying silent about that PONG is the correct outcome.
		return m, fmt.Errorf("%w: flags 0x%02x include undefined bits", ErrPayload, flags)
	}
	m.HeaderOnly = flags&flagHeaderOnly != 0
	m.WantReport = flags&flagWantReport != 0

	m.CarLo, m.CarHi = int(b[2]), int(b[3])
	if err := validGeometry(m.CarLo, m.CarHi); err != nil {
		return Measurement{}, err
	}
	n := Carriers(m.CarLo, m.CarHi)

	m.ModeBits, m.Rate34 = int(b[4]&0x0F), b[4]&0x10 != 0
	if b[4]&0xE0 != 0 {
		return Measurement{}, fmt.Errorf("%w: mode octet 0x%02x sets reserved bits", ErrPayload, b[4])
	}
	if err := validMode(m.ModeBits, m.Rate34); err != nil {
		return Measurement{}, err
	}

	m.SNRdB = float64(int8(b[5])) * snrStepDB
	m.ClockPPM = float64(int8(b[6])) * ppmStep
	cfo := int(int16(uint16(b[7])<<8 | uint16(b[8])))
	if cfo < -maxCFOHz || cfo > maxCFOHz {
		return Measurement{}, fmt.Errorf("%w: %d Hz of carrier offset is outside the sample band",
			ErrPayload, cfo)
	}
	m.CFOHz = float64(cfo)
	m.Turnaround = time.Duration(b[9]) * timeUnit
	m.ChannelWait = time.Duration(b[10]) * timeUnit
	m.Cooldown = time.Duration(b[11]) * cooldownU

	rest := b[fixedLen:]
	merLen := (n + 1) / 2
	if len(rest) < merLen {
		return Measurement{}, fmt.Errorf("%w: %d octets of MER for %d carriers",
			ErrPayload, len(rest), n)
	}
	if n%2 == 1 && rest[merLen-1]&0xF0 != 0 {
		return Measurement{}, fmt.Errorf("%w: the padding nibble after %d carriers is not zero",
			ErrPayload, n)
	}
	m.MERdB = make([]float64, n)
	for i := 0; i < n; i++ {
		code := rest[i/2]
		if i%2 == 0 {
			code &= 0x0F
		} else {
			code >>= 4
		}
		m.MERdB[i] = merFloorDB + float64(code)*merStepDB
	}
	rest = rest[merLen:] //nolint:gosec // its length was checked above

	if flags&flagLevels != 0 {
		np := PilotCount(n)
		if len(rest) < np {
			return Measurement{}, fmt.Errorf("%w: %d octets of level for %d pilots",
				ErrPayload, len(rest), np)
		}
		m.PilotLevelDB = make([]float64, np)
		for i := 0; i < np; i++ {
			m.PilotLevelDB[i] = float64(int8(rest[i])) * lvlStepDB
		}
		rest = rest[np:] //nolint:gosec // its length was checked above
	}

	if flags&flagHeadroom != 0 {
		if len(rest) < 1 {
			return Measurement{}, fmt.Errorf("%w: headroom flagged and absent", ErrPayload)
		}
		// Headroom in 0.5 dB steps, back to a normalised level. Zero octets
		// mean "at full scale", which is a real reading and not an absent
		// one, so it is stored as 1.0 rather than as the zero that means
		// nothing was said.
		m.InputPeak = math.Pow(10, -float64(rest[0])*lvlStepDB/20)
		rest = rest[1:]
	}

	if flags&flagBlockMap != 0 {
		if len(rest) < 1 {
			return Measurement{}, fmt.Errorf("%w: block map flagged and absent", ErrPayload)
		}
		total := int(rest[0])
		if total < 1 || total > maxBlocks {
			return Measurement{}, fmt.Errorf("%w: %d blocks is outside 1..%d",
				ErrPayload, total, maxBlocks)
		}
		bits := (total + 7) / 8
		if len(rest) < 1+bits {
			return Measurement{}, fmt.Errorf("%w: %d octets for a %d-block map",
				ErrPayload, len(rest)-1, total)
		}
		m.Blocks = phy.BlockStatus{Total: total, OK: make([]bool, total)}
		for i := 0; i < total; i++ {
			m.Blocks.OK[i] = rest[1+i/8]&(1<<(i%8)) != 0
		}
		// Bits past the block count are padding and must be zero, for the same
		// reason as the MER padding nibble.
		if spare := total % 8; spare != 0 && rest[bits]>>spare != 0 {
			return Measurement{}, fmt.Errorf("%w: the padding bits after %d blocks are not zero",
				ErrPayload, total)
		}
		rest = rest[1+bits:]
	}

	if len(rest) != 0 {
		return Measurement{}, fmt.Errorf("%w: %d octets left over", ErrPayload, len(rest))
	}
	return m, nil
}

// Ping is the PING's ExtCapability payload: a request, and on a repeat probe
// the caller's measurement of the previous answer. The third leg of a
// three-way exchange collapses into the second probe, and a station that
// answers probes accumulates a picture of its own transmitter for free.
type Ping struct {
	// FullArray asks for the per-carrier array. It cannot ask for more than one
	// answer, for a larger one, or for one sent anywhere else: no field in this
	// payload names a destination, a size or a count, and there never will be.
	// A redirect field would turn every listening station into a traffic
	// reflector aimed at a third party.
	//
	// That is a statement about the payload and not about the exchange. The
	// frame's own Src is what the answer is addressed to, and a caller chooses
	// its Src — see R2 in internal/arq/probe.go for what that leaves and what
	// bounds it.
	FullArray bool
	// M is the caller's measurement of the last frame it heard from the station
	// being probed. Nil on a first probe.
	M *Measurement
}

// EncodePing serialises a PING's ExtCapability payload.
func EncodePing(p Ping) ([]byte, error) {
	var flags uint8
	if p.FullArray {
		flags |= flagFullArray
	}
	out := []byte{Version, flags}
	if p.M != nil {
		body, err := EncodePong(*p.M)
		if err != nil {
			return nil, err
		}
		out[1] |= flagMeasurement
		out = append(out, body...)
	}
	return out, nil
}

// DecodePing parses a PING's ExtCapability payload.
func DecodePing(b []byte) (Ping, error) {
	var p Ping
	if len(b) < 2 {
		return p, fmt.Errorf("%w: %d octets, shorter than the fixed part", ErrPayload, len(b))
	}
	if b[0] != Version {
		return p, fmt.Errorf("%w: %d", ErrVersion, b[0])
	}
	flags := b[1]
	if unknown := flags &^ knownPingFlags; unknown != 0 {
		return p, fmt.Errorf("%w: flags 0x%02x include undefined bits", ErrPayload, flags)
	}
	p.FullArray = flags&flagFullArray != 0
	if flags&flagMeasurement == 0 {
		if len(b) != 2 {
			return Ping{}, fmt.Errorf("%w: %d octets follow a PING that carries no measurement",
				ErrPayload, len(b)-2)
		}
		return p, nil
	}
	m, err := DecodePong(b[2:])
	if err != nil {
		return Ping{}, err
	}
	p.M = &m
	return p, nil
}

// Measure quantises one local sounding into the measurement that goes on the
// air. The second result is false when the sounding cannot be stated in this
// format at all — an unvalidated sounding, or a geometry the encoding cannot
// address — and a station that cannot state what it heard says nothing.
func Measure(snd phy.Sounding) (Measurement, bool) {
	if snd.Stage == phy.StageAcquired {
		// Level only; nothing about it has passed a CRC. Transmitting it as a
		// measurement would put a number derived from noise on the air.
		return Measurement{}, false
	}
	if !snd.SNRValid {
		// Octet 5 has no encoding for "no measurement", and the one number in
		// the payload that is absolute is not a field to fill with a plausible
		// value. A station that cannot state what it heard says nothing.
		return Measurement{}, false
	}
	n := Carriers(snd.CarLo, snd.CarHi)
	if len(snd.MERdB) != n || len(snd.LevelDB) != n {
		return Measurement{}, false
	}
	if validGeometry(snd.CarLo, snd.CarHi) != nil {
		return Measurement{}, false
	}
	if validMode(snd.ModeBits, snd.Rate34) != nil {
		return Measurement{}, false
	}
	m := Measurement{
		HeaderOnly: snd.Stage == phy.StageHeader,
		CarLo:      snd.CarLo,
		CarHi:      snd.CarHi,
		ModeBits:   snd.ModeBits,
		Rate34:     snd.Rate34,
		SNRdB:      snd.SNRdB,
		ClockPPM:   snd.ClockPPM,
		CFOHz:      snd.CFOHz,
		MERdB:      append([]float64(nil), snd.MERdB...),
	}
	// Level travels relative to the band mean so the receiver can compare a
	// shape without knowing anything about the sender's gain structure. Dead
	// bins are excluded from the reference and encoded at the rail.
	mean, count := 0.0, 0
	for _, v := range snd.LevelDB {
		if !math.IsInf(v, 0) && !math.IsNaN(v) {
			mean += v
			count++
		}
	}
	if count > 0 {
		mean /= float64(count)
	}
	m.PilotLevelDB = make([]float64, 0, PilotCount(n))
	for i := 0; i < n; i++ {
		if !IsPilot(i) {
			continue
		}
		v := snd.LevelDB[i]
		if math.IsInf(v, 0) || math.IsNaN(v) {
			v = mean - 64
		}
		m.PilotLevelDB = append(m.PilotLevelDB, v-mean)
	}
	if snd.Blocks.Total > 0 && snd.Blocks.Total <= maxBlocks &&
		len(snd.Blocks.OK) == snd.Blocks.Total {
		m.Blocks = phy.BlockStatus{
			Total: snd.Blocks.Total,
			OK:    append([]bool(nil), snd.Blocks.OK...),
		}
	}
	return m, true
}

// Shed drops the next optional field a measurement still carries, returning the
// smaller measurement and whether there was anything left to drop.
//
// It exists because the answer has to fit the waveform that will carry it, and
// on the default profile at its lowest ceiling it does not: anyradio built
// with -mode BPSK-1/2 has a frame limit of 64 octets (2 blocks of 32), and a
// whole 36-carrier PONG between two six-character callsigns is 65, or 66 with
// the headroom octet. One or two octets over. At the shipped QAM16-3/4 ceiling
// the limit is 448 and nothing is shed. The alternative to shedding is
// silence, which costs the caller the entire measurement rather than one
// cross-check.
//
// The order is the design's own ranking of the two optional fields, and it is
// not arbitrary:
//
//   - The block map goes first. It is a cross-check and never a substitute
//     (§4.4), and it is the cheaper loss — 2 octets at three blocks.
//   - The pilot levels go second, and losing them costs the discriminator
//     between the two edge verdicts: quality falling where level falls is
//     roll-off, quality falling where level is flat or rising is group delay.
//     Sounding reports that honestly by refusing to rebuild without them, so a
//     shed measurement produces scalars and no verdict rather than a guess.
//
// The scalars and the MER array are never shed. They are the measurement; a
// PONG without them would be a frame that fits and says nothing.
//
// Shedding is the responder's decision about its own waveform, not a knob a
// caller can reach: nothing in the PING selects it, and it can only make the
// answer smaller. See R2 in internal/arq/probe.go.
func Shed(m Measurement) (Measurement, bool) {
	switch {
	case m.Blocks.Total > 0:
		m.Blocks = phy.BlockStatus{}
		return m, true
	case m.PilotLevelDB != nil:
		m.PilotLevelDB = nil
		return m, true
	}
	return m, false
}

// Sounding rebuilds the analyser's input from a decoded measurement, so the
// probe regime runs through exactly the same shape, classifier and
// recommender as the passive one rather than a second copy of them.
//
// The level curve is reconstructed by interpolating between the pilot samples.
// That is not an approximation of a finer measurement: the transmitted level
// is the smoothed channel estimate, which is box-averaged over +-6 carriers
// and so carries 609 Hz of resolution at any profile, and a sample every
// seventh carrier already oversamples it.
//
// The second result is false when the measurement carries no level array at
// all. Without level there is no discriminator between the two edge verdicts —
// quality falling where level falls is roll-off, quality falling where level is
// flat or rising is group delay — and inventing a flat curve would answer
// "group delay" to every question.
func (m Measurement) Sounding(at time.Time) (phy.Sounding, bool) {
	n := Carriers(m.CarLo, m.CarHi)
	if len(m.MERdB) != n || len(m.PilotLevelDB) != PilotCount(n) {
		return phy.Sounding{}, false
	}
	stage := phy.StagePayload
	if m.HeaderOnly {
		stage = phy.StageHeader
	}
	snd := phy.Sounding{
		At:       at,
		Stage:    stage,
		CarLo:    m.CarLo,
		CarHi:    m.CarHi,
		Pilot:    make([]bool, n),
		ModeName: m.ModeName(),
		ModeBits: m.ModeBits,
		Rate34:   m.Rate34,
		LevelDB:  make([]float64, n),
		MERdB:    append([]float64(nil), m.MERdB...),
		SNRdB:    m.SNRdB,
		SNRValid: true,
		Blocks:   m.Blocks,
		CFOHz:    m.CFOHz,
		ClockPPM: m.ClockPPM,
	}
	for i := 0; i < n; i++ {
		snd.Pilot[i] = IsPilot(i)
		lo := i / pilotStride
		hi := min(lo+1, len(m.PilotLevelDB)-1)
		frac := float64(i%pilotStride) / pilotStride
		snd.LevelDB[i] = m.PilotLevelDB[lo]*(1-frac) + m.PilotLevelDB[hi]*frac
	}
	return snd, true
}

// Analyse turns one decoded measurement into a path report, against the
// catalogue this station can actually build. A nil catalogue still yields a
// verdict; it yields no recommendation, because a recommendation names a
// profile and this station would have none to name.
func Analyse(m Measurement, at time.Time, catalogue []path.Profile) (path.Report, bool) {
	snd, ok := m.Sounding(at)
	if !ok {
		return path.Report{}, false
	}
	rep, ok := path.ProbeReport(snd, catalogue, m.InputPeak)
	if !ok {
		return path.Report{}, false
	}
	// No profile name ever travels on the wire — the geometry does, so a
	// station running a layout this build has never heard of is still
	// readable. But the renderer prints the name, and an empty one reads as a
	// blank where an operator expects "anyradio". Resolve it locally, from
	// numbers, which is what ProfileName is for; unknown geometries stay
	// empty and that is the honest answer.
	rep.ProfName = ProfileName(m.CarLo, m.CarHi, catalogue)
	return rep, true
}

// ProfileName is this station's own name for a geometry, or "" when nothing in
// its catalogue matches. It compares numbers and returns a compiled-in string:
// no name ever travels on the wire, so a caller can read a PONG from a station
// running a profile it has never heard of and simply not name it.
func ProfileName(carLo, carHi int, catalogue []path.Profile) string {
	for _, p := range catalogue {
		if p.CarLo == carLo && p.CarHi == carHi {
			return p.Name
		}
	}
	return ""
}

// The quantisers clamp in float before converting, because a float outside
// int's range converts to an implementation-defined value in Go — and every
// input here is a measurement, which is exactly the kind of number that
// arrives as an infinity when an estimator divides by a dead carrier.
func quantMER(dB float64) uint8 {
	if math.IsNaN(dB) {
		return 0
	}
	code := math.Round((dB - merFloorDB) / merStepDB)
	return uint8(math.Min(math.Max(code, 0), 15)) //nolint:gosec // clamped to 0..15
}

func quantS8(v, step float64) uint8 {
	if math.IsNaN(v) {
		return 0x80 // the negative rail: unusable, not plausible
	}
	q := math.Min(math.Max(math.Round(v/step), -128), 127)
	return uint8(int8(q)) //nolint:gosec // clamped to int8 above
}

// quantU8 saturates rather than wrapping: a wait longer than the field can
// express reads as the longest it can, which is the honest direction — the
// answer really was at least that slow.
func quantU8(d time.Duration, unit time.Duration) uint8 {
	if d <= 0 {
		return 0
	}
	q := int(d / unit)
	return uint8(min(q, 255)) //nolint:gosec // clamped to 0..255
}
