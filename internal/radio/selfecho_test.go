package radio

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

// ownEcho's three rules, pinned here because internal/link's end-to-end proof
// of why they matter -- TestStationDoesNotAcknowledgeItself -- runs a transfer
// in real time and is skipped in short mode.
func TestOwnEcho(t *testing.T) {
	sent := [][]byte{{1, 2, 3}, {4, 5, 6}}
	newRadio := func() *Radio {
		r := &Radio{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		r.echo = append(r.echo, sent...)
		// A budget in captured samples, as the capture goroutine sets it.
		r.echoLeft = echoWindowSeconds * 48000
		return r
	}

	t.Run("a frame we transmitted is ours", func(t *testing.T) {
		r := newRadio()
		if !r.ownEcho([]byte{4, 5, 6}) {
			t.Error("a frame byte-identical to one just transmitted was not recognised as this station's own")
		}
	})

	t.Run("a frame we did not transmit is not ours", func(t *testing.T) {
		r := newRadio()
		// One byte different is a different frame, and the far end's traffic
		// must pass however much it resembles ours.
		if r.ownEcho([]byte{4, 5, 7}) {
			t.Error("a frame this station never transmitted was discarded as its own echo")
		}
	})

	t.Run("a match is consumed", func(t *testing.T) {
		r := newRadio()
		if !r.ownEcho([]byte{1, 2, 3}) {
			t.Fatal("first pass did not match")
		}
		// One transmission can be heard once. A second identical frame is a
		// genuine retransmission by the peer, or our own frame heard twice by
		// a path that does not exist; either way, refusing it twice would let
		// this filter swallow real traffic.
		if r.ownEcho([]byte{1, 2, 3}) {
			t.Error("the same frame was discarded twice, so one transmission can silence two arrivals")
		}
	})

	t.Run("the window closes on captured audio, not the clock", func(t *testing.T) {
		r := newRadio()
		// Spending the budget is what closes it, and only the capture
		// goroutine can spend it -- one chunk of delivered audio at a time.
		// Wall time must not: the budget bounds a buffer, and a buffer drains
		// at the sample rate however slow the host is.
		for spent := 0; spent < echoWindowSeconds*48000; spent += 4800 {
			r.drainEcho(4800)
		}
		if r.ownEcho([]byte{1, 2, 3}) {
			t.Error("a frame arriving after the capture budget was spent was still treated as this station's own")
		}
	})

	t.Run("the budget covers CoreAudio alone", func(t *testing.T) {
		r := newRadio()
		// CoreAudio is the deep one and it is the reason the constant is what
		// it is: at 100 ms a chunk its backlog is 2.9 s (16 ring + 4 queue
		// buffers + 8 + 1 chunks: the Go channel behind every backend and the
		// chunk its reader has in hand), and unlike ALSA -- which stops the
		// stream on overrun, destroying anything older than its ring --
		// CoreAudio drops its oldest chunk and keeps running, so stale audio
		// really is delivered there. A budget that did not reach 2.9 s would
		// admit a station's own frame on a Mac while covering it on a Pi.
		//
		// CoreAudio with -record (3.8 s) is not covered, by this test or by
		// the constant: that is an open decision, see echoWindowSeconds.
		for spent := 0; spent < 29*4800; spent += 4800 {
			r.drainEcho(4800)
		}
		if !r.ownEcho([]byte{1, 2, 3}) {
			t.Error("after 2.9 s of captured audio (16 ring + 4 queue buffers + " +
				"8 + 1 chunks), the deepest CoreAudio alone can deliver, a frame " +
				"this station transmitted was no longer recognised as its own")
		}
	})

	t.Run("time passing does not close it", func(t *testing.T) {
		r := newRadio()
		time.Sleep(10 * time.Millisecond)
		if !r.ownEcho([]byte{1, 2, 3}) {
			t.Error("the echo window expired on wall-clock time; a loaded host would " +
				"then admit its own transmission, which is the bug this exists to stop")
		}
	})
}
