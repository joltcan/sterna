package arq

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// callLog is a ladder endpoint that writes down every transmission as its
// frames' types and the rungs they went at.
type callLog struct {
	*openEndpoint
	logMu  sync.Mutex
	keyups []string
}

func (c *callLog) note(frames [][]byte, modes []string) {
	cur := c.TxMode()
	var parts []string
	for i, raw := range frames {
		rung := cur
		if i < len(modes) && modes[i] != "" {
			rung = modes[i]
		}
		typ := "?"
		if f, err := wire.Decode(raw); err == nil {
			typ = fmt.Sprint(f.Type)
		}
		parts = append(parts, typ+"@"+rung)
	}
	c.logMu.Lock()
	c.keyups = append(c.keyups, strings.Join(parts, ","))
	c.logMu.Unlock()
}

func (c *callLog) Send(ctx context.Context, f []byte) error {
	c.note([][]byte{f}, nil)
	return c.openEndpoint.Send(ctx, f)
}

func (c *callLog) SendBatch(ctx context.Context, f [][]byte) error {
	c.note(f, nil)
	return c.openEndpoint.SendBatch(ctx, f)
}

func (c *callLog) SendBatchAt(ctx context.Context, f [][]byte, m []string) error {
	c.note(f, m)
	return c.openEndpoint.SendBatchAt(ctx, f, m)
}

// taken returns the transmissions made so far and forgets them.
func (c *callLog) taken() []string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	out := c.keyups
	c.keyups = nil
	return out
}

// shippedCaller is a calling station at the shipped settings that bear on a
// call: a QAM16-3/4 ceiling, adapting, Retries 5. Only the wait for an answer
// is shortened.
func shippedCaller(t *testing.T, e *callLog) *station {
	t.Helper()
	cfg := DefaultConfig()
	if cfg.Retries != 5 {
		t.Fatalf("the default is %d retries: this test is written for the shipped 5", cfg.Retries)
	}
	cfg.MyCall = "SM0ABC"
	cfg.AckTimeout = 40 * time.Millisecond
	cfg.Adapt = true
	cfg.MaxPayload = e.maximum
	sess, err := New(cfg, e)
	if err != nil {
		t.Fatal(err)
	}
	return runStation(t, sess)
}

// The attempts of a call follow the ladder below the calling rung: at the
// shipped settings four CONNECTs at QPSK-1/2 and then two at BPSK-1/2, the
// last with the identification the call ends on.
//
// Each unanswered CONNECT steps the ladder down (rater.silence), four of them
// take a QAM16-3/4 ceiling to the bottom, and a ladder below the calling rung
// is left where it stands (atTheCallingRung). Sending all six at QPSK-1/2
// instead was built and taken out again, 2026-12-28: where noise is what ends
// a CONNECT the two at BPSK-1/2 are the ones that get through
// (atTheCallingRung has the figures). The ladder itself comes back
// (rater.giveBack), so the next call starts at QPSK-1/2 again.
func TestTheLastAttemptsOfACallGoAtTheBottomRung(t *testing.T) {
	ea, _, _ := newPair() // nobody answers: every attempt goes out
	tx := &callLog{openEndpoint: newOpen(ea, "QAM16-3/4", nil)}
	caller := shippedCaller(t, tx)

	for call := 1; call <= 2; call++ {
		if err := caller.sess.Connect("W1AW"); err == nil {
			t.Fatal("a call nobody answered succeeded")
		}
		want := []string{
			"ID@QPSK-1/2,CONNECT@QPSK-1/2",
			"CONNECT@QPSK-1/2",
			"CONNECT@QPSK-1/2",
			"CONNECT@QPSK-1/2",
			"CONNECT@BPSK-1/2",
			"ID@BPSK-1/2,CONNECT@BPSK-1/2",
		}
		if got := tx.taken(); strings.Join(got, " | ") != strings.Join(want, " | ") {
			t.Errorf("call %d went out as\n  %s\nwant\n  %s", call, strings.Join(got, " | "), strings.Join(want, " | "))
		}
		if at := tx.TxMode(); at != "QAM16-3/4" {
			t.Errorf("call %d left the ladder at %s, want the QAM16-3/4 it found it on", call, at)
		}
	}
}
