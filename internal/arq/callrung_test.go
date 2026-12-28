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

// Every frame of a call goes at the calling rung: the identification ahead of
// its first CONNECT, each CONNECT of the retry budget, and the identification
// it ends on.
//
// At the shipped settings the fifth and sixth did not. Each unanswered CONNECT
// steps the ladder down (rater.silence), four of them take a QAM16-3/4
// ceiling to the bottom, and a ladder below the calling rung was left where
// it stood: the call went ID and CONNECT at QPSK-1/2, three CONNECTs at
// QPSK-1/2, one at BPSK-1/2, and ID and CONNECT at BPSK-1/2.
func TestEveryConnectOfACallGoesAtTheCallingRung(t *testing.T) {
	ea, _, _ := newPair() // nobody answers: every attempt goes out
	tx := &callLog{openEndpoint: newOpen(ea, "QAM16-3/4", nil)}
	caller := shippedCaller(t, tx)

	if err := caller.sess.Connect("W1AW"); err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	got := tx.taken()
	if len(got) != 6 {
		t.Fatalf("the call made %d transmissions, want the 6 attempts of Retries 5: %v", len(got), got)
	}
	for i, k := range got {
		for _, f := range strings.Split(k, ",") {
			if !strings.HasSuffix(f, "@QPSK-1/2") {
				t.Errorf("attempt %d went out as %s, want every frame at QPSK-1/2, the calling rung\nthe call: %s",
					i+1, k, strings.Join(got, " | "))
				break
			}
		}
	}
}

// A call from a ladder that already stands at the bottom goes at the calling
// rung all the same, and the ladder gets back the rung it held.
//
// That is where a station's ladder is after a session that ended there, with
// whatever station that was. The call that followed went wholly at BPSK-1/2,
// identification included, which is 508 ms a CONNECT on the air against 312
// and was decoded no more often on any path measured (callAtTheCallingRung).
func TestACallFromTheBottomRungGoesAtTheCallingRung(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &callLog{openEndpoint: newOpen(ea, "QAM16-3/4", nil)}
	for tx.StepDown() {
	}
	if tx.TxMode() != "BPSK-1/2" {
		t.Fatalf("the ladder stands at %s, not at the bottom", tx.TxMode())
	}
	caller := shippedCaller(t, tx)
	answerer := openStation(t, "W1AW", newOpen(eb, "QAM16-3/4", nil), 4, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("the call failed: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	if got := tx.taken(); len(got) != 1 || got[0] != "ID@QPSK-1/2,CONNECT@QPSK-1/2" {
		t.Errorf("the call went out as %v, want one transmission, ID@QPSK-1/2,CONNECT@QPSK-1/2", got)
	}
	if at := tx.TxMode(); at != "BPSK-1/2" {
		t.Errorf("the call left the ladder at %s, want the BPSK-1/2 it borrowed from: "+
			"a call does not choose where data goes", at)
	}
}
