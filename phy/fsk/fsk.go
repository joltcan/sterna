// Package fsk implements the bring-up waveform: 1200 baud binary FSK.
//
// This is not the project's real waveform, which is phy/ofdm, and is not
// trying to be fast. It was written first, so that everything above the PHY —
// framing, ARQ, PTT timing, the TNC dialect, and a Winlink client at the far
// end — could be brought up and debugged over two sound cards and a cable
// before the OFDM waveform existed. It stays because it has no mode ladder
// and no rate control: a failure on it is the audio path, the PTT wiring or
// the radios, which is what contrib/linkcheck.sh uses it for. It is
// dependency-free and deliberately boring.
//
// Waveform:
//
//	48000 Hz, 1200 baud, 40 samples per symbol
//	bit 0 = 1200 Hz, bit 1 = 2400 Hz (spacing equals the symbol rate, which
//	        makes the two tones orthogonal for a non-coherent detector)
//	frame  = preamble 0x55 x 24 | sync 0x2DD4 | length u16 | payload | CRC16
//	bits are sent most-significant first
//
// The receiver runs one correlator over the sample stream and forty symbol-phase
// decoders on top of it, one per possible sample offset within a symbol. Sync
// detection therefore needs no clock recovery at all: whichever phase sees the
// sync word wins, and the frame is read out at that phase. Over a cable, and
// over a short frame on the air, oscillator drift between two sound cards is a
// small fraction of a symbol, so holding the phase for the frame is adequate.
// A real waveform needs proper timing tracking; this one does not pretend to.
package fsk

import (
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"github.com/joltcan/sterna/phy"
)

const (
	SampleRate       = 48000
	Baud             = 1200
	SamplesPerSymbol = SampleRate / Baud // 40
	ToneZero         = 1200.0
	ToneOne          = 2400.0

	syncWord      = uint16(0x2DD4)
	preambleBytes = 24
	maxPayload    = 1024

	// Amplitude leaves headroom so that a slightly hot sound card setting does
	// not clip the waveform into distortion.
	amplitude = 0.55 * 32767
	// rampSamples softens the start and end of a transmission. Without it the
	// abrupt onset produces clicks, which on FM means splatter.
	rampSamples = 96 // 2 ms
	// postambleSymbols of throwaway tone carry the closing ramp. The fade must
	// never land on the frame's own final symbols: a ramped-to-nothing CRC bit
	// is decided by whatever the receive chain does at carrier drop — filter
	// memory of the previous symbol, squelch noise — not by the transmitter,
	// and in the field that killed every frame whose CRC ended in the bit pair
	// 0,1 while all others survived. The leading ramp needs no such guard; it
	// lands on preamble, which exists to be expendable.
	postambleSymbols = 3
)

// Modem implements phy.Modem.
type Modem struct{}

// New returns the bring-up modem.
func New() *Modem { return &Modem{} }

func (m *Modem) Name() string    { return "fsk1200" }
func (m *Modem) SampleRate() int { return SampleRate }
func (m *Modem) MaxPayload() int { return maxPayload }

func (m *Modem) FrameDuration(n int) time.Duration {
	bits := (preambleBytes+2+2+n+2)*8 + postambleSymbols
	secs := float64(bits) / float64(Baud)
	return time.Duration(secs * float64(time.Second))
}

// Modulate builds the audio for one frame.
func (m *Modem) Modulate(payload []byte) ([]int16, error) {
	if len(payload) > maxPayload {
		return nil, fmt.Errorf("fsk: payload of %d bytes exceeds maximum %d", len(payload), maxPayload)
	}

	var frame []byte
	for i := 0; i < preambleBytes; i++ {
		frame = append(frame, 0x55)
	}
	frame = binary.BigEndian.AppendUint16(frame, syncWord)

	body := binary.BigEndian.AppendUint16(nil, uint16(len(payload)))
	body = append(body, payload...)
	body = binary.BigEndian.AppendUint16(body, phy.CRC16(body))
	frame = append(frame, body...)

	out := make([]int16, 0, len(frame)*8*SamplesPerSymbol)
	phase := 0.0
	for _, b := range frame {
		for bit := 7; bit >= 0; bit-- {
			freq := ToneZero
			if b&(1<<uint(bit)) != 0 {
				freq = ToneOne
			}
			inc := 2 * math.Pi * freq / SampleRate
			for i := 0; i < SamplesPerSymbol; i++ {
				out = append(out, int16(amplitude*math.Sin(phase)))
				phase += inc
				if phase > 2*math.Pi {
					phase -= 2 * math.Pi
				}
			}
		}
	}
	// Postamble: phase-continuous throwaway tone for the closing ramp to land
	// on, so every symbol of the frame proper leaves at full amplitude.
	inc := 2 * math.Pi * ToneZero / SampleRate
	for i := 0; i < postambleSymbols*SamplesPerSymbol; i++ {
		out = append(out, int16(amplitude*math.Sin(phase)))
		phase += inc
		if phase > 2*math.Pi {
			phase -= 2 * math.Pi
		}
	}
	applyRamp(out)
	return out, nil
}

// applyRamp fades the transmission in and out to avoid key clicks.
func applyRamp(s []int16) {
	n := rampSamples
	if len(s) < 2*n {
		n = len(s) / 2
	}
	for i := 0; i < n; i++ {
		g := 0.5 - 0.5*math.Cos(math.Pi*float64(i)/float64(n))
		s[i] = int16(float64(s[i]) * g)
		s[len(s)-1-i] = int16(float64(s[len(s)-1-i]) * g)
	}
}

func (m *Modem) NewReceiver() phy.Receiver { return newReceiver() }

// receiver demodulates the stream.
type receiver struct {
	window []float64 // ring buffer of the last SamplesPerSymbol samples
	wpos   int
	filled int
	count  int // running sample counter, used to pick the symbol phase

	// Correlation basis. The tones complete a whole number of cycles in one
	// symbol, so a fixed basis is exact and needs no phase tracking.
	cosZero, sinZero []float64
	cosOne, sinOne   []float64

	phases [SamplesPerSymbol]phaseDecoder

	energy float64 // smoothed RMS for carrier sense
}

func newReceiver() *receiver {
	r := &receiver{window: make([]float64, SamplesPerSymbol)}
	for i := 0; i < SamplesPerSymbol; i++ {
		t := 2 * math.Pi * float64(i) / SampleRate
		r.cosZero = append(r.cosZero, math.Cos(ToneZero*t))
		r.sinZero = append(r.sinZero, math.Sin(ToneZero*t))
		r.cosOne = append(r.cosOne, math.Cos(ToneOne*t))
		r.sinOne = append(r.sinOne, math.Sin(ToneOne*t))
	}
	return r
}

func (r *receiver) Reset() {
	for i := range r.phases {
		r.phases[i] = phaseDecoder{}
	}
	r.filled = 0
}

func (r *receiver) Level() float64 { return math.Sqrt(r.energy) / 32768.0 }

func (r *receiver) Process(samples []int16) [][]byte {
	var frames [][]byte
	for _, s := range samples {
		v := float64(s)
		r.window[r.wpos] = v
		r.wpos = (r.wpos + 1) % SamplesPerSymbol
		if r.filled < SamplesPerSymbol {
			r.filled++
		}
		// Single-pole smoothing of the signal power, for carrier sense.
		r.energy += (v*v - r.energy) * 0.0005

		r.count++
		if r.filled < SamplesPerSymbol {
			continue
		}

		soft := r.correlate()
		p := r.count % SamplesPerSymbol
		if f := r.phases[p].feed(soft > 0); f != nil {
			frames = append(frames, f)
			// Every symbol phase that lands inside the eye decodes the same
			// transmission, so a good frame arrives up to forty times over.
			// The first phase to complete wins and the rest are dropped: they
			// are copies of one frame, not separate frames. Their completions
			// all fall within a single symbol period, so nothing real is lost.
			for i := range r.phases {
				r.phases[i] = phaseDecoder{}
			}
		}
	}
	return frames
}

// correlate returns (mark energy - space energy) over the current window.
// Positive means the symbol looks like a 1.
func (r *receiver) correlate() float64 {
	var z0c, z0s, z1c, z1s float64
	// The window is a ring buffer; walk it in time order starting at wpos.
	for i := 0; i < SamplesPerSymbol; i++ {
		v := r.window[(r.wpos+i)%SamplesPerSymbol]
		z0c += v * r.cosZero[i]
		z0s += v * r.sinZero[i]
		z1c += v * r.cosOne[i]
		z1s += v * r.sinOne[i]
	}
	return (z1c*z1c + z1s*z1s) - (z0c*z0c + z0s*z0s)
}

// phaseDecoder reads bits at one particular symbol phase.
type phaseDecoder struct {
	shift   uint32
	inFrame bool
	bits    []bool
	want    int // total bits needed for the current frame body
}

func (d *phaseDecoder) feed(bit bool) []byte {
	if !d.inFrame {
		d.shift <<= 1
		if bit {
			d.shift |= 1
		}
		// Require the sync word preceded by a byte of preamble. The extra
		// eight bits cut false syncs by 256x, which matters because forty
		// phases are hunting simultaneously; a false sync in the right phase
		// would mask a real frame.
		if uint16(d.shift) == syncWord {
			if prev := byte(d.shift >> 16); prev == 0x55 || prev == 0xAA {
				d.inFrame = true
				d.bits = d.bits[:0]
				d.want = 0
			}
		}
		return nil
	}

	d.bits = append(d.bits, bit)
	if d.want == 0 {
		if len(d.bits) < 16 {
			return nil
		}
		length := int(bitsToBytes(d.bits[:16])[0])<<8 | int(bitsToBytes(d.bits[:16])[1])
		if length > maxPayload {
			d.inFrame = false // implausible length: treat as a false sync
			return nil
		}
		d.want = 16 + length*8 + 16
	}
	if len(d.bits) < d.want {
		return nil
	}

	body := bitsToBytes(d.bits[:d.want])
	d.inFrame = false
	if len(body) < 4 {
		return nil
	}
	got := binary.BigEndian.Uint16(body[len(body)-2:])
	if phy.CRC16(body[:len(body)-2]) != got {
		return nil
	}
	payload := body[2 : len(body)-2]
	out := make([]byte, len(payload))
	copy(out, payload)
	return out
}

func bitsToBytes(bits []bool) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i, b := range bits {
		if b {
			out[i/8] |= 1 << uint(7-i%8)
		}
	}
	return out
}
