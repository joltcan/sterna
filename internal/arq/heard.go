package arq

import (
	"sync"
	"time"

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

// record notes one decoded frame from call at time at.
func (h *heardLog) record(call string, at time.Time) {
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
			copy(h.entries[1:i+1], h.entries[:i])
			h.entries[0] = e
			return
		}
	}
	h.entries = append(h.entries, HeardStation{})
	copy(h.entries[1:], h.entries[:len(h.entries)-1])
	h.entries[0] = HeardStation{Call: call, First: at, Last: at, Frames: 1}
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
	s.heardLog.record(f.Src, time.Now())
}

// Heard reports every station this receiver has decoded a frame from, most
// recently heard first, at most heardCap entries. The list is in-memory only
// and starts empty on every run.
func (s *Session) Heard() []HeardStation {
	return s.heardLog.snapshot()
}
