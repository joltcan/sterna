package arq

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// keyupRecorder is a batch-capable endpoint that records each transmission —
// one keyup — as the frame types it carried, in order. It is the unit that
// matters here: two frames in one keyup share one carrier, and two keyups have
// a carrier drop between them that a far radio can mute on.
type keyupRecorder struct {
	*endpoint
	mu     sync.Mutex
	keyups [][]wire.Type
}

func (k *keyupRecorder) record(t *testing.T, frames [][]byte) {
	var kinds []wire.Type
	for _, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil {
			t.Errorf("a frame that went on the air did not decode: %v", err)
			return
		}
		kinds = append(kinds, f.Type)
	}
	k.mu.Lock()
	k.keyups = append(k.keyups, kinds)
	k.mu.Unlock()
}

func (k *keyupRecorder) transmissions() [][]wire.Type {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([][]wire.Type(nil), k.keyups...)
}

// keyupEndpoint carries the test so Send and SendBatch can report decode
// failures to it without widening the Transceiver interface.
type keyupEndpoint struct {
	*keyupRecorder
	t *testing.T

	// refuseDone makes a send on a context already done fail with nothing
	// keyed, as the radio's does: its carrier sense refuses a cancelled
	// context before the first draw. Without it this fake transmits on any
	// context, and a transmission handed a cancelled one passes here and is
	// never sent on the air.
	refuseDone bool
}

func (k *keyupEndpoint) Send(ctx context.Context, frame []byte) error {
	if k.refuseDone && ctx.Err() != nil {
		return ctx.Err()
	}
	k.record(k.t, [][]byte{frame})
	return k.endpoint.Send(ctx, frame)
}

func (k *keyupEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	if k.refuseDone && ctx.Err() != nil {
		return ctx.Err()
	}
	k.record(k.t, frames)
	for _, f := range frames {
		if err := k.endpoint.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func newKeyupEndpoint(t *testing.T, ep *endpoint) *keyupEndpoint {
	return &keyupEndpoint{keyupRecorder: &keyupRecorder{endpoint: ep}, t: t}
}

func keyupString(k []wire.Type) string { return fmt.Sprint(k) }

// A call identifies in the same keyup as its first CONNECT, the ID first, and
// the retries after it carry the CONNECT alone, up to the last: that one ends
// the exchange if nobody answers, and identifies as the first does (see
// TestAnUnansweredCallIdentifiesWithItsLastConnect).
//
// Sent as two keyups, the carrier dropped between the ID and the CONNECT, and
// on the air (2026-09-25) the answering radio muted its receiver for
// 0.86-0.93 s after that drop: the first CONNECT landed in the mute in two of
// four transfers, and the call cost a retry and a rate step before any data.
// The ID is owed at the start of a call attempt and at its end, not once per
// CONNECT.
func TestACallIdentifiesInTheSameKeyupAsItsFirstConnect(t *testing.T) {
	ea, _, _ := newPair() // nobody answers: every attempt goes out
	tx := newKeyupEndpoint(t, ea)
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.Connect("W1AW"); err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	got := tx.transmissions()
	if want := caller.sess.cfg.Retries + 1; len(got) != want {
		t.Fatalf("the call made %d transmissions %v, want %d attempts", len(got), got, want)
	}
	if k := keyupString(got[0]); k != keyupString([]wire.Type{wire.TypeID, wire.TypeConnect}) {
		t.Errorf("the first attempt went out as %s; want the ID and the CONNECT in one keyup, ID first", k)
	}
	for i, k := range got[1 : len(got)-1] {
		if keyupString(k) != keyupString([]wire.Type{wire.TypeConnect}) {
			t.Errorf("retry %d went out as %s; want the CONNECT alone", i+1, keyupString(k))
		}
	}
	if k := keyupString(got[len(got)-1]); k != keyupString([]wire.Type{wire.TypeID, wire.TypeConnect}) {
		t.Errorf("the last attempt went out as %s; want the ID and the CONNECT in one keyup, ID first", k)
	}
}

// Accepting identifies in the same keyup as the CONNACK, ahead of it, so the
// CONNACK ends the transmission; a re-answer to a repeated call does not
// identify again.
//
// Keyed after the CONNACK, the ID overlapped the caller's first data group in
// all four transfers recorded on 2026-09-25: the caller keys as soon as the
// CONNACK decodes, and carrier sense cannot see an FM carrier through an open
// squelch. Ending on the CONNACK means the caller's data follows the end of
// our carrier, as every reply does.
func TestAcceptingIdentifiesAheadOfTheConnackInOneKeyup(t *testing.T) {
	_, eb, _ := newPair()
	tx := newKeyupEndpoint(t, eb)
	st := newStation(t, "W1AW", tx, true)

	call := &wire.Frame{Version: wire.Version, Type: wire.TypeConnect, Src: "SM0ABC", Dst: "W1AW", Session: 0x5a}
	raw, err := call.Encode()
	if err != nil {
		t.Fatal(err)
	}
	eb.inbox <- raw
	waitState(t, st.sess, StateConnected)

	got := tx.transmissions()
	if len(got) != 1 || keyupString(got[0]) != keyupString([]wire.Type{wire.TypeID, wire.TypeConnAck}) {
		t.Fatalf("accepting went out as %v; want one keyup of the ID then the CONNACK", got)
	}

	eb.inbox <- raw // the caller did not hear us and calls again
	deadline := time.Now().Add(3 * time.Second)
	for len(tx.transmissions()) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("a repeated call drew no answer")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if k := tx.transmissions()[1]; keyupString(k) != keyupString([]wire.Type{wire.TypeConnAck}) {
		t.Errorf("the re-answer went out as %s; want the CONNACK alone, the first answer having identified", keyupString(k))
	}
}

// A CQ goes out with its identification in one keyup, the ID first.
func TestACQIdentifiesInTheSameKeyup(t *testing.T) {
	ea, _, _ := newPair()
	tx := newKeyupEndpoint(t, ea)
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}
	got := tx.transmissions()
	if len(got) != 1 || keyupString(got[0]) != keyupString([]wire.Type{wire.TypeID, wire.TypeCQ}) {
		t.Fatalf("the CQ went out as %v; want one keyup of the ID then the CQ", got)
	}
}

// plainEndpoint records keyups like keyupEndpoint but cannot batch: every
// frame is a transmission of its own.
type plainEndpoint struct {
	*keyupRecorder
	t *testing.T
}

func (p *plainEndpoint) Send(ctx context.Context, frame []byte) error {
	p.record(p.t, [][]byte{frame})
	return p.endpoint.Send(ctx, frame)
}

// budgetKeyupEndpoint batches, but its transmit-time limit has room for only
// one frame per keyup.
type budgetKeyupEndpoint struct{ *keyupEndpoint }

func (b *budgetKeyupEndpoint) MaxBatch(sizes []int) int { return 1 }

// Where the ID and its frame cannot share a transmission they go as two, in
// the order that keeps the carrier drop away from the frame the far station
// waits for: a call identifies first, an answer after its CONNACK. A routed
// session is no longer one of those places. Its relay used to repeat each
// frame as a keyup of its own, so sharing at the endpoint only put the
// relay's carrier drop just ahead of the CONNACK; now the relay repeats each
// transmission whole (TestARoutedHandshakeCrossesTheRelayAsWholeTransmissions)
// and a routed session shares as a direct one does.
func TestWhereTheIDCannotShareATransmissionTheOrderProtectsTheAwaitedFrame(t *testing.T) {
	type keyups = [][]wire.Type
	id, connect, connack := wire.TypeID, wire.TypeConnect, wire.TypeConnAck
	for _, c := range []struct {
		name       string
		wrap       func(*testing.T, *endpoint) Transceiver
		via        []string
		wantCall   keyups
		wantAnswer keyups
	}{
		{"direct, batching", func(t *testing.T, e *endpoint) Transceiver { return newKeyupEndpoint(t, e) },
			nil, keyups{{id, connect}}, keyups{{id, connack}}},
		{"cannot batch", func(t *testing.T, e *endpoint) Transceiver {
			return &plainEndpoint{keyupRecorder: &keyupRecorder{endpoint: e}, t: t}
		}, nil, keyups{{id}, {connect}}, keyups{{connack}, {id}}},
		{"transmit limit fits one frame", func(t *testing.T, e *endpoint) Transceiver {
			return &budgetKeyupEndpoint{newKeyupEndpoint(t, e)}
		}, nil, keyups{{id}, {connect}}, keyups{{connack}, {id}}},
		{"routed, batching", func(t *testing.T, e *endpoint) Transceiver { return newKeyupEndpoint(t, e) },
			[]string{"SM2DIGI"}, keyups{{id, connect}}, keyups{{id, connack}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := func(tx Transceiver) *keyupRecorder {
				switch v := tx.(type) {
				case *keyupEndpoint:
					return v.keyupRecorder
				case *plainEndpoint:
					return v.keyupRecorder
				case *budgetKeyupEndpoint:
					return v.keyupRecorder
				}
				t.Fatalf("no recorder in %T", tx)
				return nil
			}

			// The call: nobody answers; the first attempt is what identifies.
			ea, _, _ := newPair()
			ctx := c.wrap(t, ea)
			caller := newStation(t, "SM0ABC", ctx, false)
			_ = caller.sess.Connect("W1AW", c.via...)
			got := rec(ctx).transmissions()
			if len(got) > len(c.wantCall) {
				got = got[:len(c.wantCall)] // then the retries, and the ID that ends the call
			}
			if fmt.Sprint(got) != fmt.Sprint(c.wantCall) {
				t.Errorf("the call's first attempt went out as %v, want %v", got, c.wantCall)
			}

			// The answer.
			_, eb, _ := newPair()
			atx := c.wrap(t, eb)
			st := newStation(t, "W1AW", atx, true)
			call := &wire.Frame{Version: wire.Version, Type: wire.TypeConnect, Src: "SM0ABC", Dst: "W1AW", Session: 0x6b}
			if len(c.via) > 0 {
				// Delivered: every hop made, so this station is the destination.
				if err := wire.SetPath(call, wire.Path{Hops: c.via, Next: len(c.via), Origin: "SM0ABC"}); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := call.Encode()
			if err != nil {
				t.Fatal(err)
			}
			eb.inbox <- raw
			waitState(t, st.sess, StateConnected)
			deadline := time.Now().Add(3 * time.Second)
			for len(rec(atx).transmissions()) < len(c.wantAnswer) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := rec(atx).transmissions(); fmt.Sprint(got) != fmt.Sprint(c.wantAnswer) {
				t.Errorf("the answer went out as %v, want %v", got, c.wantAnswer)
			}
		})
	}
}
