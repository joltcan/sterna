package arq

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// sentFrame is one frame of a transmission: its type and the rung it went at.
type sentFrame struct {
	typ  wire.Type
	rung string
	seq  uint16
}

// idWatch is a rungedEndpoint that also records every transmission whole, so
// a test can see where an identification went: in which keyup, in what
// position, and at which rung.
type idWatch struct {
	*rungedEndpoint
	keyMu  sync.Mutex
	keyups [][]sentFrame
}

func (w *idWatch) record(frames [][]byte, modes []string) {
	cur := w.TxMode()
	var k []sentFrame
	for i, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil {
			continue
		}
		rung := cur
		if i < len(modes) && modes[i] != "" {
			rung = modes[i]
		}
		k = append(k, sentFrame{typ: f.Type, rung: rung, seq: f.Seq})
	}
	w.keyMu.Lock()
	w.keyups = append(w.keyups, k)
	w.keyMu.Unlock()
}

func (w *idWatch) Send(ctx context.Context, frame []byte) error {
	w.record([][]byte{frame}, nil)
	return w.rungedEndpoint.Send(ctx, frame)
}

func (w *idWatch) SendBatch(ctx context.Context, frames [][]byte) error {
	w.record(frames, nil)
	return w.rungedEndpoint.SendBatch(ctx, frames)
}

func (w *idWatch) SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error {
	w.record(frames, modes)
	return w.rungedEndpoint.SendBatchAt(ctx, frames, modes)
}

func (w *idWatch) transmissions() [][]sentFrame {
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	return append([][]sentFrame(nil), w.keyups...)
}

// The identification interval is kept inside one host write, retries and all.
//
// It was kept only by the run loop's timer, which a host write does not return
// to until every group of it has gone: a slow transfer put callsign-less data
// frames on the air for as long as the write lasted, and a group retried to
// its deadline is the longest part of one. Here the interval is shorter than
// the wait for one group's reply, and the first group is lost on its first two
// attempts, so every retry is sent after the interval has lapsed and must carry
// the identification: first in the transmission, so the poll still ends it,
// and at the calling rung, where the far end of a poor path can still read it.
func TestTheIdentificationIntervalIsKeptInsideOneHostWrite(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &idWatch{rungedEndpoint: newRunged(ea, func(d dataTx) bool { return d.seq <= 4 && d.copy < 2 })}
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 150 * time.Millisecond
	cfg.Retries = 4
	cfg.Window = 4
	cfg.Adapt = true
	cfg.IDInterval = 300 * time.Millisecond // under one four-frame group's 600 ms reply wait
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	caller := runStation(t, sess)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	var msg []byte
	for i := 0; i < 8; i++ {
		msg = append(msg, bytes.Repeat([]byte{byte('A' + i)}, 128)...)
	}
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		got = append(got, answerer.await(t, EventData, 10*time.Second).Data...)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d of %d bytes, and not intact", len(got), len(msg))
	}

	calling := callingRungIndex
	seen := map[uint16]int{}
	retries, lowered := 0, 0
	for _, k := range tx.transmissions() {
		var repeat bool
		top := -1 // the highest rung a data frame of this transmission went at
		for _, f := range k {
			if f.typ == wire.TypeData {
				repeat = repeat || seen[f.seq] > 0
				seen[f.seq]++
				top = max(top, rungIndex(f.rung))
			}
		}
		if k[0].typ == wire.TypeID && rungIndex(k[0].rung) < top {
			lowered++
		}
		for i, f := range k {
			if f.typ != wire.TypeID {
				continue
			}
			if i != 0 {
				t.Errorf("an identification went out at position %d of %v; it goes first, so the poll ends the "+
					"transmission", i, k)
			}
			if at := rungIndex(f.rung); at > calling {
				t.Errorf("an identification went out at %s in %v, above the calling rung %s", f.rung, k,
					ladderNames8[calling])
			}
		}
		if repeat {
			retries++
			if k[0].typ != wire.TypeID {
				t.Errorf("a retry went out as %v, more than the interval after the last identification, "+
					"without one", k)
			}
		}
	}
	if retries < 2 {
		t.Fatalf("saw %d retries of the first group, want its two lost attempts repeated; the test proves nothing", retries)
	}
	if lowered == 0 {
		t.Error("no identification went at a rung below the data it travelled with, so the rung it is named " +
			"at went untested")
	}
}

// A station that is only receiving identifies with its reply once the interval
// has lapsed, ahead of the acknowledgement and in the same keyup, rather than
// on its timer as a keyup of its own at whatever moment the timer fires. Where
// a transmit-time limit leaves no room for both, the identification goes alone,
// first, and the acknowledgement still goes.
func TestAReplyCarriesTheIdentificationOnceTheIntervalHasLapsed(t *testing.T) {
	for _, c := range []struct {
		name string
		wrap func(*testing.T, *endpoint) (Transceiver, *keyupRecorder)
		want string
	}{
		{"one keyup", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			k := newKeyupEndpoint(t, e)
			return k, k.keyupRecorder
		}, fmt.Sprint([][]wire.Type{{wire.TypeID, wire.TypeAck}})},
		{"a limit with room for one frame", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			k := &budgetKeyupEndpoint{newKeyupEndpoint(t, e)}
			return k, k.keyupRecorder
		}, fmt.Sprint([][]wire.Type{{wire.TypeID}, {wire.TypeAck}})},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, eb, _ := newPair()
			tx, rec := c.wrap(t, eb)
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			cfg.IDInterval = 200 * time.Millisecond
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", 0x11)
			s.markIdentified()

			// Inside the interval: the reply goes alone.
			s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeData, Session: 0x11, Seq: 1,
				Flags: wire.FlagPoll, Payload: []byte("a")}))
			if got := rec.transmissions(); fmt.Sprint(got) != fmt.Sprint([][]wire.Type{{wire.TypeAck}}) {
				t.Fatalf("inside the interval the reply went out as %v, want the ACK alone", got)
			}

			time.Sleep(cfg.IDInterval)
			s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeData, Session: 0x11, Seq: 2,
				Flags: wire.FlagPoll, Payload: []byte("b")}))
			if got := rec.transmissions()[1:]; fmt.Sprint(got) != c.want {
				t.Errorf("once the interval had lapsed the reply went out as %v, want %s", got, c.want)
			}
			if s.idLapsed() {
				t.Error("the identification that went with the reply was not counted")
			}
		})
	}
}
