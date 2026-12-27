package arq

import (
	"sync"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/wire"
)

// HeardStation is one row of the heard-stations registry: a callsign the
// receiver has decoded at least one frame from, and when.
type HeardStation struct {
	Call  string
	First time.Time
	Last  time.Time
	// Frames counts decoded frames that named this callsign as their source.
	// Session frames carry no callsign and are not counted, so on an active
	// link this understates the peer's traffic — see noteHeard below.
	Frames int
	// SNRdB is the signal-to-noise ratio the receiver measured on this
	// station's last frame, in dB over the whole sample band, the figure the
	// host interface's SN reports. SNRValid is false when there is none to
	// give, and SNRdB then means nothing. See heardSNR for what "this
	// station's last frame" can and cannot promise.
	SNRdB    float64
	SNRValid bool
}

// heardCap bounds the registry. Callsigns arrive off the air, chosen by other
// stations, so an unbounded registry is memory anyone on frequency can
// allocate — and this tree has already paid for a receive-side buffer that
// grew while traffic kept arriving (the demodulator's sample buffer, now
// capped; phy/ofdm's long-exchange test asserts nothing grows without bound
// for that reason). Sixty-four is more stations than a channel can carry
// conversations, and evicting the least recently heard means the ones lost
// are the ones least likely to still be there.
const heardCap = 64

// heardLog is a passive registry of stations whose frames this receiver has
// decoded. Purely observational: it is fed by the receive path only, never by
// transmissions, causes no transmission, and a frame that failed to decode
// never reaches it — a bad decode must be silent, never wrong.
//
// It guards itself, because it is read from the host interface's goroutine
// while the session's run loop writes it.
type heardLog struct {
	mu sync.Mutex
	// entries is ordered most recently heard first. A linear scan is the
	// right tool at this size: the list is capped at heardCap and frames
	// arrive at radio pace, a few per second at most.
	entries []HeardStation
}

// record notes one decoded frame from call at time at, with no measurement.
func (h *heardLog) record(call string, at time.Time) { h.note(call, at, 0, false) }

// note is record with the frame's signal-to-noise figure, when measured is
// true. The figure describes the last frame, as Last does, so a frame with
// none clears the one before it rather than leaving an old figure beside a
// new time.
func (h *heardLog) note(call string, at time.Time, snrDB float64, measured bool) {
	if !measured {
		snrDB = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.entries {
		if wire.SameCall(h.entries[i].Call, call) {
			e := h.entries[i]
			// Case is preserved exactly as given on the wire, so keep the
			// spelling of the latest frame while matching case-insensitively.
			e.Call = call
			e.Last = at
			e.Frames++
			e.SNRdB, e.SNRValid = snrDB, measured
			copy(h.entries[1:i+1], h.entries[:i])
			h.entries[0] = e
			return
		}
	}
	h.entries = append(h.entries, HeardStation{})
	copy(h.entries[1:], h.entries[:len(h.entries)-1])
	h.entries[0] = HeardStation{Call: call, First: at, Last: at, Frames: 1,
		SNRdB: snrDB, SNRValid: measured}
	if len(h.entries) > heardCap {
		h.entries = h.entries[:heardCap]
	}
}

// snapshot returns a copy of the registry, most recently heard first.
func (h *heardLog) snapshot() []HeardStation {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]HeardStation, len(h.entries))
	copy(out, h.entries)
	return out
}

// noteHeard feeds the registry from a decoded frame. It is called at both
// points a received frame is decoded — the run loop's handleIncoming and the
// acknowledgement wait in awaitAny — and before the forMe check, because
// traffic addressed to other stations is exactly as much evidence of who is
// on the channel as our own.
//
// Frames whose type carries no callsigns (data, acknowledgements) decode with
// an empty Src and are skipped rather than attributed to the current peer:
// attributing by session state would put a callsign on frames that never
// carried one, and a registry that guesses is worse than one that
// undercounts. The peer's addressed frames — connect, identification,
// teardown — put it in the list regardless.
//
// Our own callsigns never appear. The registry observes only the receive
// path, so the only way to hear ourselves is audio finding a path back into
// the capture device, and a heard list that reports the operator's own
// station as traffic would be reporting an audio-routing fault as a contact.
func (s *Session) noteHeard(f *wire.Frame) {
	if f.Src == "" {
		return
	}
	for _, mine := range s.callsigns() {
		if wire.SameCall(f.Src, mine) {
			return
		}
	}
	snr, measured := s.heardSNR()
	s.heardLog.note(f.Src, time.Now(), snr, measured)
}

// heardSNR is the signal-to-noise figure to put beside a frame being
// registered: the receiver's newest measurement, stated over the whole
// sample band as the host interface's SN states it. False when the
// transceiver measures nothing, has measured nothing yet, or last measured a
// frame whose payload died: the frame in hand decoded, so that measurement is
// of some other frame, possibly another station's.
//
// It is the newest measurement and not this frame's own, the limit Prober
// documents: frames reach this layer as octets, and nothing in the tree
// carries a measurement with the frame it came from yet. A frame is
// registered within milliseconds of being decoded, and the measurement is
// stored before the frame is handed over, so the two are the same frame
// unless this station was held in a transmission, or waiting for the channel,
// while frames from two stations arrived; then the earlier station's entry
// gets the later one's figure. That is why this is a figure for an operator
// to read and nothing in the link layer acts on it.
//
// The entry is the originating station's and the measurement is of the
// transmission that arrived. A frame repeated by a digipeater is measured as
// the digipeater sent it, so for a station heard through a relay the figure
// says how well the relay is heard, not the station.
func (s *Session) heardSNR() (float64, bool) {
	pr, ok := s.tx.(Prober)
	if !ok {
		return 0, false
	}
	m, ok := pr.ProbeMeasurement()
	if !ok || m.HeaderOnly {
		return 0, false
	}
	return m.SNRdB - path.WidebandGapDB(m.CarHi-m.CarLo+1), true
}

// Heard reports every station this receiver has decoded a frame from, most
// recently heard first, at most heardCap entries. The list is in-memory only
// and starts empty on every run.
func (s *Session) Heard() []HeardStation {
	return s.heardLog.snapshot()
}
