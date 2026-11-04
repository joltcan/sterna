package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/wire"
)

// txIDEvery is the longest `tx` lets pass between identifications on a long
// run: the session's own interval, a minute inside the ten that licences
// commonly ask for.
var txIDEvery = arq.DefaultConfig().IDInterval

// closingIDWait bounds the identification tx sends on its way out. The
// operator has usually just asked the process to stop, so it is a short
// best effort rather than the full wait for a clear channel.
const closingIDWait = 10 * time.Second

// encodeID builds the station identification frame exactly as the session
// sends one: the callsign as the source, and again as the payload.
func encodeID(call string) ([]byte, error) {
	return (&wire.Frame{Type: wire.TypeID, Src: call, Payload: []byte(call)}).Encode()
}

// decodedID reports the callsign a received frame identifies, when it is a
// station identification. Anything else, a raw tx test frame included, is
// not one: a test payload is not a wire frame, and one that happened to look
// like one would still have to pass the frame's own checks.
func decodedID(f []byte) (string, bool) {
	wf, err := wire.Decode(f)
	if err != nil || wf.Type != wire.TypeID {
		return "", false
	}
	return wf.Src, true
}

// txLoop sends tx's test frames with the station's identification in the
// same keyup as the first frame and the last, and beside any frame that
// would otherwise go out idEvery or more after the last identification:
// always behind the test frame, never ahead of it.
//
// It used to send none at all: tx's frames are raw payloads, not wire
// frames, and identification lived only in the link layer, so a bare
// `sterna tx -ptt ...` and the harnesses built on it put minutes of data on
// the air with no callsign in it. Identification shares a keyup with a test
// frame rather than taking one of its own, because a keyup costs a TXDelay
// of dead carrier and a turnaround, and so that a complete run keys exactly
// as often as it did; rx reports the ID on a line of its own, so the far
// end's frame count is unchanged too.
type txLoop struct {
	// send puts one keyup on the air and reports whether the transmitter was
	// keyed for it, which is not the same as whether it succeeded: a keyup an
	// audio fault cut short went out unfinished, while one carrier sense
	// never cleared, or the transmit cap refused, did not go out at all.
	send    func(ctx context.Context, frames [][]byte) (keyed bool, err error)
	id      []byte // the encoded identification, from encodeID
	call    string // the callsign in it, for the log
	idEvery time.Duration
	now     func() time.Time
	log     *slog.Logger
}

// run sends count frames of text, interval apart, until ctx is cancelled.
func (t *txLoop) run(ctx context.Context, text string, count int, interval time.Duration) {
	// When the last keyup to carry an identification began, once one has:
	// the start rather than the end, so the interval is never measured
	// generously.
	var lastID time.Time
	identified := false
	// Whether a keyup has gone out since then without one.
	owed := false
	for i := 1; i <= count && ctx.Err() == nil; i++ {
		payload := []byte(fmt.Sprintf("%s #%d", text, i))
		start := t.now()
		frames, withID := [][]byte{payload}, false
		if !identified || start.Sub(lastID) >= t.idEvery || i == count {
			// Behind the test frame, so that frame keeps the front of the
			// keyup it had before tx identified at all. The front is where a
			// too-short TXDelay clips the preamble and where the far squelch
			// is still opening, and contrib/txdelay-sweep.sh exists to
			// measure exactly that loss: an identification ahead would take
			// the clip in the test frame's place, and every clipped cell
			// would read one frame better than it is, which points the sweep
			// at a TXDelay shorter than is safe. The identification still
			// decodes behind a clipped test frame. lastID stays the keyup's
			// start, which measures the interval from earlier than the
			// identification really went out, never later.
			frames, withID = [][]byte{payload, t.id}, true
		}
		keyed, err := t.send(ctx, frames)
		if keyed {
			// Only a keyup that finished counts as identified: one cut short
			// may have lost its identification with the rest of it.
			if withID && err == nil {
				lastID, identified, owed = start, true, false
			} else {
				owed = true
			}
		}
		if err != nil {
			t.log.Error("send failed", "frame", i, "err", err)
			continue
		}
		attrs := []any{"frame", i, "bytes", len(payload), "airtime", t.now().Sub(start).Round(time.Millisecond)}
		if withID {
			attrs = append(attrs, "identified", t.call)
		}
		t.log.Info("sent", attrs...)
		if i < count {
			select {
			case <-ctx.Done():
			case <-time.After(interval):
			}
		}
	}
	if owed {
		t.closingID(ctx)
	}
}

// closingID identifies once more on the way out when something has gone out
// since the last identification: a run interrupted part way, or one whose
// last keyup failed. Licences commonly ask for identification at the end of
// a communication as well as during it. An interrupt has already cancelled
// ctx, so this gets a short deadline of its own; carrier sense still applies
// to it, because cmdTX keeps the radio listening until tx returns.
func (t *txLoop) closingID(ctx context.Context) {
	idCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closingIDWait)
	defer cancel()
	t.log.Info("identifying before stopping", "call", t.call)
	if _, err := t.send(idCtx, [][]byte{t.id}); err != nil {
		t.log.Warn("could not identify before stopping", "call", t.call, "err", err)
		return
	}
	t.log.Info("identified", "call", t.call)
}
