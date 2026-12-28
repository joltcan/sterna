// Package phy defines the boundary between the link layer and whatever
// waveform is actually on the air.
//
// Everything above this interface — the ARQ session, the TNC dialect, PTT
// timing — is waveform-agnostic. That is the whole point: the slow, simple FSK
// bring-up modem (phy/fsk) exercised the entire chain over a cable before there
// was anything better, and the FM-optimised OFDM waveform (phy/ofdm) that
// stations run now slotted in behind the same interface without the layers
// above noticing.
package phy

import "time"

// Modem is a complete modulator/demodulator for one waveform.
type Modem interface {
	// Name identifies the waveform in logs and on the wire.
	Name() string
	// SampleRate is the audio sample rate the modem expects, in Hz.
	SampleRate() int
	// MaxPayload is the largest payload a single frame can carry, in bytes.
	MaxPayload() int
	// Modulate turns one payload into audio samples, including whatever
	// preamble and ramping the waveform needs.
	Modulate(payload []byte) ([]int16, error)
	// FrameDuration reports how long a frame carrying n payload bytes will
	// occupy the channel. The link layer needs this to budget turnaround and
	// to enforce transmit-time limits.
	FrameDuration(n int) time.Duration
	// NewReceiver creates an independent demodulator instance.
	NewReceiver() Receiver
}

// Receiver demodulates a continuous sample stream.
type Receiver interface {
	// Process consumes a chunk of samples and returns every frame that
	// completed within it. Frames are returned already integrity-checked, so
	// a returned payload is one the transmitter actually sent.
	Process(samples []int16) [][]byte
	// Level reports a recent signal level estimate in the range 0..1. The link
	// layer uses it for carrier sense; it is an energy measure only and says
	// nothing about whether the energy is our waveform.
	Level() float64
	// Reset discards partial state, e.g. after a transmission of our own.
	Reset()
}

// Stage says how far a frame got before its sounding was taken, which is what
// separates the useful failure from the useless one. A frame whose header
// decoded and whose payload died still carries a complete, valid per-carrier
// MER profile — those are exactly the frames whose sounding matters most, so
// StageHeader soundings are first-class. StageAcquired soundings carry level
// only: nothing about them has passed a CRC, so nothing downstream may treat
// their contents as a validated measurement.
type Stage int

const (
	// StageAcquired: a channel estimate existed but the frame died before a
	// per-carrier quality figure did. Level only, unvalidated.
	StageAcquired Stage = iota
	// StageHeader: the header CRC passed and the per-carrier measurements are
	// complete; one or more payload blocks failed.
	StageHeader
	// StagePayload: the whole frame verified.
	StagePayload
)

// BlockStatus reports which FEC blocks of a frame verified. It lives here
// rather than in the waveform package because Sounding carries it and the
// waveform packages import phy, not the other way round.
type BlockStatus struct {
	Total int
	OK    []bool
}

// Sounding is one frame's worth of receive-path measurement, copied out whole
// at emission time inside the demodulator — never assembled by a caller from
// accessors, because four independently-sampled accessors can compose a report
// drawn from three different frames, one of which failed.
//
// The rule for reading it: MER answers "which carriers". SNR answers "how
// good". Block CRC answers "did it actually work". Level answers "am I
// clipping or deaf", and answers nothing else. Never the other way round.
//
// Everything derived from soundings lives in RAM, bounded, for the lifetime of
// the process only: nothing a station passively learns is written to disk, and
// stored observations are never transmitted.
type Sounding struct {
	Serial uint64    // monotone per receiver; a change means a new measurement
	At     time.Time // when the sounding was emitted
	Stage  Stage

	ProfName string
	CarLo    int // bin index; Hz = bin * 46.875 at the OFDM numerology
	CarHi    int
	Pilot    []bool // len = CarHi-CarLo+1; marks the decision-free carriers

	ModeName string // set from StageHeader on; empty at StageAcquired
	ModeBits int
	Rate34   bool

	// LevelDB is 20*log10 of the RAW per-carrier channel estimate, copied
	// before any smoothing: the smoother clamps its window at the array ends,
	// which manufactures edge bias at exactly the carriers under
	// investigation. It is noisier — resolved by cross-frame medians
	// downstream, not by spatial smoothing here.
	LevelDB []float64
	// MERdB is per-carrier: decision-directed on data cells, reference-based
	// on pilots. The Pilot mask is what makes the pilot-vs-data cross-check
	// computable downstream. Present from StageHeader on.
	MERdB []float64

	SNRdB    float64 // in-band, from the reference pair; see SNRValid
	SNRValid bool

	Blocks BlockStatus // written before the all-blocks-verified gate

	// CFOHz is the carrier frequency offset the receiver measured on the
	// frame, in Hz: positive when the spectrum arrived higher than it was
	// sent (a 1000 Hz tone heard at 1020 is +20). ClockPPM is the
	// sample-clock offset it tracked, in parts per million: positive when
	// the frame took fewer of this receiver's samples than the transmitter
	// made for it (999 for every 1000 is +1000), so that everything in it
	// arrived quicker than it was sent. The signs are written down because
	// the reading is how somebody finds which of two radios is off
	// frequency, or which of two sound cards runs ahead of the other, and
	// a receiver that reports them the other way round sends that person
	// to the wrong station. They are the signs of channel.Config's
	// FreqOffsetHz and ClockPPM as the simulator applies them, and
	// phy/ofdm's TestReportedClockAndCarrierOffsetsFollowTheChannel holds
	// the reference receiver to them.
	CFOHz    float64
	ClockPPM float64

	// TimingStepMax is the largest jump in symbol timing that the frame's own
	// clock offset does not account for, in samples. It is how a receiver
	// reports that the capture chain lost samples underneath it.
	//
	// A sound card that seamlessly drops a run of samples leaves no other
	// trace: no gap, no click, no level change, and on Linux not necessarily
	// even a kernel overrun. What it does leave is a step -- everything after
	// the loss arrives early by exactly that much -- and symbol timing is the
	// one measurement that sees it.
	//
	// A RULER BELOW ABOUT 50 SAMPLES AND A DETECTOR ABOVE IT. Measured by
	// splicing known amounts out of a real burst: 5, 20 and 50 samples come
	// back as 4.9, 19.8 and 49.0, and the frame decodes every block. From
	// roughly 100 samples up the per-symbol phase measurement wraps -- it can
	// only express a fraction of a symbol -- and the figure saturates in the
	// tens whatever the true size, which is also where the frame stops
	// decoding at all. So a large value means "the capture chain lost samples
	// and this frame is gone", not "it lost exactly this many".
	//
	// Either way it is unmistakable: a healthy capture reads 0.3.
	//
	// The on-air figures in this comment predate 2026-09-06 and were measured
	// across a link later found to be badly asymmetric — one interface had
	// failed on its receive side. The SPLICING measurements are offline and
	// sound; the on-air motivation is suspect.
	//
	// It is worth publishing because the damage is invisible to every other
	// quality figure. A step costs the frame outright and costs EVERY mode
	// equally, so it shows up as loss that signal-to-noise does not explain
	// and that stepping down the rate ladder does not fix -- which is a
	// diagnosis an operator cannot otherwise reach.
	//
	// Zero when the frame has too few symbols to measure one.
	TimingStepMax float64
}

// Sounder is an optional Receiver capability, discovered structurally so that
// Receiver itself stays Process/Level/Reset and waveforms without measurements
// owe nothing. The bool is false until a frame has produced a sounding, and
// again after Reset — a receiver that has been reset holds no measurement, and
// reporting a stale one as current is the bug class Sounding exists to remove.
type Sounder interface {
	Sounding() (Sounding, bool)
}

// CRC16 computes CRC-16/CCITT-FALSE. The fsk1200 bring-up waveform verifies
// its frames with it, and the OFDM waveform its header and each code block.
// Chosen for being universally available in other ham software, so captures can
// be cross-checked with existing tools.
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
