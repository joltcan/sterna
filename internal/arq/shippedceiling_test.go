package arq

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A session's opening rung, from the side of the shipped ceiling: nothing
// moves. Above a QAM16-3/4 ceiling a session opens at QAM16-3/4 and climbs
// (rater.begin); at it, every frame must go where it went before that existed,
// first session and every later one. These traces were recorded on the tree
// before the change (ba4b235) with STERNA_GOLDEN_PRINT=1 and are compared
// frame by frame.

// chunkByRung is the fake's preferred frame per rung, in bytes. QAM16-3/4 and
// QAM64-3/4 are the sizes logged on the air on 2026-11-14 (448 and 704); the
// rest only have to rise with the rung, as the waveform's PayloadHint does.
var chunkByRung = map[string]int{
	"BPSK-1/2": 128, "QPSK-1/2": 192, "QPSK-3/4": 256, "QAM16-1/2": 320,
	"QAM16-3/4": 448, "QAM64-1/2": 512, "QAM64-3/4": 704, "QAM256-3/4": 896,
}

// openEndpoint is rungedEndpoint with what internal/radio adds and the arq
// fakes otherwise lack: a ceiling other than QAM16-3/4, a preferred chunk that
// follows the rung (PayloadHinter), and absolute rung indices (RungReporter).
// Opt-in, so no existing test is re-chunked or gains a RungReporter.
type openEndpoint struct {
	*rungedEndpoint
	maximum int
}

func newOpen(e *endpoint, ceiling string, lose func(d dataTx) bool) *openEndpoint {
	r := newRunged(e, lose)
	c := rungIndex(ceiling)
	r.idx, r.ceil = c, c
	return &openEndpoint{rungedEndpoint: r, maximum: chunkByRung[ceiling]}
}

func (e *openEndpoint) PayloadHint() (preferred, maximum int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return min(chunkByRung[ladderNames8[e.idx]], e.maximum), e.maximum
}

func (e *openEndpoint) TxRungIndex() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.idx, true
}

func (e *openEndpoint) AckRungIndex() (int, bool) { return e.TxRungIndex() }
func (e *openEndpoint) RxRungIndex() (int, bool)  { return e.TxRungIndex() }

// openStation is a session over an openEndpoint, adapting.
func openStation(t *testing.T, call string, e *openEndpoint, window int, listen bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 150 * time.Millisecond
	cfg.Retries = 4
	cfg.Window = window
	cfg.Adapt = true
	cfg.MaxPayload = e.maximum
	sess, err := New(cfg, e)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
}

// sendAll hands the caller each message as one Send, as the TNC hands it a
// socket read of up to 4096 bytes, and waits until the answerer has every
// byte intact.
func sendAll(t *testing.T, caller, answerer *station, sizes ...int) {
	t.Helper()
	var msg []byte
	for _, n := range sizes {
		part := make([]byte, n)
		for i := range part {
			part[i] = byte('A' + (len(msg)+i)%26)
		}
		if err := caller.sess.Send(part); err != nil {
			t.Fatalf("send of %d bytes: %v", n, err)
		}
		msg = append(msg, part...)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 20*time.Second)
		got = append(got, ev.Data...)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d of %d bytes, and not intact", len(got), len(msg))
	}
}

// traceOf writes each data frame as seq:rung, with p for a poll and the copy
// number after a slash, transmissions separated by " | ".
func traceOf(ds []dataTx) string {
	var b strings.Builder
	tx := 0
	for _, d := range ds {
		if d.tx != tx {
			if tx != 0 {
				b.WriteString(" | ")
			}
			tx = d.tx
		} else {
			b.WriteString(" ")
		}
		fmt.Fprintf(&b, "%d:%s", d.seq, d.rung)
		if d.poll {
			b.WriteString("p")
		}
		if d.copy > 0 {
			fmt.Fprintf(&b, "/%d", d.copy)
		}
	}
	return b.String()
}

// shippedCase is one scenario at the shipped ceiling.
type shippedCase struct {
	name string
	run  func(t *testing.T) string
}

// connectOpen opens a session from a caller on e to an answerer on the far
// end of the pair, both adapting at the ceiling.
func connectOpen(t *testing.T, e *openEndpoint, far *openEndpoint, window int) (caller, answerer *station) {
	t.Helper()
	caller = openStation(t, "N0CALL", e, window, false)
	answerer = openStation(t, "W1AW", far, window, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	return caller, answerer
}

// disconnectOpen ends a session from the caller and waits until both ends
// have closed it.
func disconnectOpen(t *testing.T, caller, answerer *station) {
	t.Helper()
	if err := caller.sess.Disconnect(); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	answerer.await(t, EventDisconnected, 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for caller.sess.State() != StateIdle && caller.sess.State() != StateListening {
		if time.Now().After(deadline) {
			t.Fatalf("the caller is still %v", caller.sess.State())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func shippedCases() []shippedCase {
	const ceil = "QAM16-3/4"
	return []shippedCase{
		{"2000 B clean", func(t *testing.T) string {
			ea, eb, _ := newPair()
			e := newOpen(ea, ceil, nil)
			caller, answerer := connectOpen(t, e, newOpen(eb, ceil, nil), 4)
			sendAll(t, caller, answerer, 2000)
			return traceOf(e.data())
		}},
		{"8000 B, every fifth first copy at the ceiling lost", func(t *testing.T) string {
			ea, eb, _ := newPair()
			e := newOpen(ea, ceil, func(d dataTx) bool {
				return d.copy == 0 && d.rung == ceil && d.seq%5 == 1
			})
			caller, answerer := connectOpen(t, e, newOpen(eb, ceil, nil), 4)
			sendAll(t, caller, answerer, 4096, 3904)
			return traceOf(e.data())
		}},
		{"a step down, then an ordinary probe under lone frames", func(t *testing.T) string {
			ea, eb, _ := newPair()
			e := newOpen(ea, ceil, func(d dataTx) bool {
				return d.copy == 0 && d.rung == ceil && d.seq < 12 && d.seq%2 == 0
			})
			caller, answerer := connectOpen(t, e, newOpen(eb, ceil, nil), 4)
			sendAll(t, caller, answerer, 4096)
			for i := 0; i < 30; i++ {
				sendAll(t, caller, answerer, 100)
			}
			return traceOf(e.data())
		}},
		{"two sessions in sequence, the first ending walked down", func(t *testing.T) string {
			// Every first copy at the ceiling dies in the first session, so it
			// steps down and ends there; the second loses nothing, and shows
			// where the next session opens and with what counters.
			var second atomic.Bool
			ea, eb, _ := newPair()
			e := newOpen(ea, ceil, func(d dataTx) bool {
				return !second.Load() && d.copy == 0 && d.rung == ceil
			})
			far := newOpen(eb, ceil, nil)
			caller, answerer := connectOpen(t, e, far, 4)
			sendAll(t, caller, answerer, 4096, 3904)
			disconnectOpen(t, caller, answerer)
			second.Store(true)
			n := len(e.data())
			if err := caller.sess.Connect("W1AW"); err != nil {
				t.Fatalf("second connect: %v", err)
			}
			answerer.await(t, EventConnected, 2*time.Second)
			sendAll(t, caller, answerer, 2000)
			return traceOf(e.data()[:n]) + " || " + traceOf(e.data()[n:])
		}},
	}
}

// shippedGolden is each case's trace on ba4b235.
var shippedGolden = map[string]string{
	"2000 B clean": "1:QAM16-3/4 2:QAM16-3/4 3:QAM16-3/4 4:QAM16-1/2p | 5:QAM16-3/4p",
	"8000 B, every fifth first copy at the ceiling lost":     "1:QAM16-3/4 2:QAM16-3/4 3:QAM16-3/4 4:QAM16-1/2p | 1:QAM16-1/2/1 5:QAM16-3/4 6:QAM16-3/4 7:QAM16-1/2p | 6:QAM16-1/2/1 8:QAM16-3/4 9:QAM16-3/4 10:QAM16-1/2p | 11:QAM16-3/4 12:QAM16-3/4 13:QAM16-3/4 14:QAM16-1/2p | 11:QAM16-1/2/1 15:QAM16-1/2 16:QAM16-1/2 17:QPSK-3/4p | 18:QAM16-1/2 19:QAM16-1/2p",
	"a step down, then an ordinary probe under lone frames":  "1:QAM16-3/4 2:QAM16-3/4 3:QAM16-3/4 4:QAM16-1/2p | 2:QAM16-1/2/1 5:QAM16-3/4 6:QAM16-3/4 7:QAM16-1/2p | 6:QAM16-1/2/1 8:QAM16-3/4 9:QAM16-3/4 10:QAM16-1/2p | 8:QAM16-1/2p/1 | 11:QAM16-3/4p | 12:QAM16-1/2p | 13:QAM16-1/2p | 14:QAM16-1/2p | 15:QAM16-1/2p | 16:QAM16-1/2p | 17:QAM16-1/2p | 18:QAM16-1/2p | 19:QAM16-1/2p | 20:QAM16-1/2p | 21:QAM16-1/2p | 22:QAM16-1/2p | 23:QAM16-1/2p | 24:QAM16-1/2p | 25:QAM16-1/2p | 26:QAM16-1/2p | 27:QAM16-1/2p | 28:QAM16-3/4p | 29:QAM16-3/4p | 30:QAM16-3/4p | 31:QAM16-3/4p | 32:QAM16-3/4p | 33:QAM16-3/4p | 34:QAM16-3/4p | 35:QAM16-3/4p | 36:QAM16-3/4p | 37:QAM16-3/4p | 38:QAM16-3/4p | 39:QAM16-3/4p | 40:QAM16-3/4p",
	"two sessions in sequence, the first ending walked down": "1:QAM16-3/4 2:QAM16-3/4 3:QAM16-3/4 4:QAM16-1/2p | 1:QAM16-1/2/1 2:QAM16-1/2/1 3:QAM16-1/2/1 5:QAM16-1/2p | 6:QAM16-3/4 7:QAM16-3/4 8:QAM16-3/4 9:QAM16-1/2p | 6:QAM16-1/2/1 7:QAM16-1/2/1 8:QAM16-1/2/1 10:QAM16-1/2p | 11:QAM16-3/4 12:QAM16-3/4 13:QAM16-3/4 14:QAM16-1/2p | 11:QAM16-1/2/1 12:QAM16-1/2/1 13:QAM16-1/2/1 15:QAM16-1/2p | 16:QAM16-1/2 17:QAM16-1/2 18:QAM16-1/2 19:QAM16-1/2p || 1:QAM16-1/2/2 2:QAM16-1/2/2 3:QAM16-1/2/2 4:QPSK-3/4p/1 | 5:QAM16-1/2/1 6:QAM16-1/2/2 7:QPSK-3/4p/2",
}

func TestAtTheShippedCeilingNoFrameMoves(t *testing.T) {
	printGolden := os.Getenv("STERNA_GOLDEN_PRINT") == "1"
	for _, c := range shippedCases() {
		t.Run(c.name, func(t *testing.T) {
			got := c.run(t)
			if printGolden {
				t.Logf("GOLDEN %q: %q,", c.name, got)
				return
			}
			want, ok := shippedGolden[c.name]
			if !ok {
				t.Fatalf("no golden trace for %q; record one on the unchanged tree", c.name)
			}
			if got != want {
				t.Errorf("at the shipped ceiling a frame moved:\n got %s\nwant %s", got, want)
			}
		})
	}
}
