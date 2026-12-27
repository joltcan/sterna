package link

import (
	"sync"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// Tap is a monitor receiver on one direction of the cable: it observes
// exactly the chunks assembled for that direction's receiving end —
// including chunks that end's radio discards during its own transmission —
// which is what a third receiver clipped onto the cable would hear. That is
// deliberately not the transmit intent: a tap at the session/radio seam
// would miss modem- and capture-path failures, the exact seams the bench
// failures lived in.
//
// Decode is lazy and incremental inside Frames, on the caller's goroutine;
// no tap goroutine exists, so -race sees only the mutexes. Chunks are held in
// memory until decoded, about 5.5 MB per monitored minute — the recorder
// precedent, fine for the test runs this exists for.
//
// Two mutexes, and the split is load-bearing: the mixer's observe takes only
// mu, which no caller ever holds across a demodulator run, so a test calling
// Frames mid-session with seconds of decode backlog cannot stall the cable.
// decodeMu serializes the decoders themselves; its holder takes mu only for
// the instant it takes to steal the pending list. Lock order: decodeMu, then
// mu — never the reverse.
type Tap struct {
	mu       sync.Mutex // pending and maxLevel: the mixer's side, held briefly
	pending  []tapChunk
	maxLevel float64

	decodeMu sync.Mutex // rx and frames: the callers' side
	rx       phy.Receiver
	frames   []TapFrame
}

// TapFrame is one frame heard on the cable.
type TapFrame struct {
	// At is the cable-timeline position of the end of the chunk in which
	// the frame completed.
	At    time.Duration
	Frame *wire.Frame
}

type tapChunk struct {
	at      time.Duration
	samples []int16
}

// newTapReceiver builds the monitor demodulator on the profile the stations
// run; nil is DataPort, as it is for ofdm.NewWaveformProfile.
//
// The profile has to be told, and the mode does not. A receiver of the wrong
// profile cannot acquire a burst at all, so a tap built on DataPort for
// stations on anything else hears nothing — which is what this did, on the
// narrow profile only, until Config.Profile existed, and "the tap heard
// nothing at all" reads exactly like two stations that never transmitted.
// The mode names only the unused transmit half of the waveform: every
// frame's header names its own mode, so one OFDM receiver monitors a session
// wherever the rate ladder goes.
//
// Receivers are independent and race-safe by contract
// (TestConcurrentReceiversDoNotRace), so the tap cannot disturb the
// stations' own demodulators.
func newTapReceiver(p *ofdm.Profile) (phy.Receiver, error) {
	w, err := ofdm.NewWaveformProfile("QPSK-3/4", p)
	if err != nil {
		return nil, err
	}
	return w.NewReceiver(), nil
}

func newTap(rx phy.Receiver) *Tap {
	return &Tap{rx: rx}
}

// observe appends one assembled chunk. Called only by the mixer.
func (t *Tap) observe(samples []int16, at time.Duration) {
	cp := append([]int16(nil), samples...)
	var pk float64
	for _, s := range cp {
		a := float64(s)
		if a < 0 {
			a = -a
		}
		if a > pk {
			pk = a
		}
	}
	t.mu.Lock()
	t.pending = append(t.pending, tapChunk{at: at, samples: cp})
	// Peak of |sample| over full scale — the same measure the radio's own
	// level meter reports, so tap levels and squelch thresholds compare.
	if lvl := pk / 32768; lvl > t.maxLevel {
		t.maxLevel = lvl
	}
	t.mu.Unlock()
}

// decode runs the pending chunks through the monitor receiver. Callers hold
// decodeMu; the pending list is stolen under mu so the mixer never waits.
func (t *Tap) decode() {
	t.mu.Lock()
	pending := t.pending
	t.pending = nil
	t.mu.Unlock()
	for _, ch := range pending {
		for _, raw := range t.rx.Process(ch.samples) {
			f, err := wire.Decode(raw)
			if err != nil {
				// Integrity-checked by the modem but not this protocol
				// revision; a bad decode must be silent, never wrong.
				continue
			}
			t.frames = append(t.frames, TapFrame{At: ch.at, Frame: f})
		}
	}
}

// Frames decodes anything newly observed and returns a snapshot copy of
// every frame heard so far.
func (t *Tap) Frames() []TapFrame {
	t.decodeMu.Lock()
	defer t.decodeMu.Unlock()
	t.decode()
	return append([]TapFrame(nil), t.frames...)
}

// Count reports how many frames of one type have been heard.
func (t *Tap) Count(typ wire.Type) int {
	t.decodeMu.Lock()
	defer t.decodeMu.Unlock()
	t.decode()
	n := 0
	for _, f := range t.frames {
		if f.Frame.Type == typ {
			n++
		}
	}
	return n
}

// MaxLevel is the peak-hold capture level since the last reset — the
// "capture level never left the floor" observable that separates a rig or
// lifecycle fault from a decode failure.
func (t *Tap) MaxLevel() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.maxLevel
}

// ResetMaxLevel starts a fresh peak-hold window.
func (t *Tap) ResetMaxLevel() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maxLevel = 0
}
