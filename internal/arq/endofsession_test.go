package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Every way a session ends with something of ours on the air ends with an
// identification, and where a frame of the ending goes out anyway the
// identification shares its transmission, ahead of it.
//
// The answering station's DISCACK used to be the last thing it sent, with no
// identification after it, and so was the shutdown DISC; a DISCACK answering a
// crossing DISC was followed by a closing identification of its own, a third
// keyup that met the peer's. Each is now one transmission, the ID first, and
// the transmission still ends on the frame the far station waits for. Where a
// transmit-time limit has no room for both, the ID goes alone, first: an ID
// keyed after the DISCACK would land on the closing identification the
// disconnecting station keys as soon as the DISCACK decodes.
func TestTheFramesThatEndASessionCarryTheIdentification(t *testing.T) {
	type keyups = [][]wire.Type
	id, disc, discack := wire.TypeID, wire.TypeDisc, wire.TypeDiscAck
	disconnecting := func(ctx context.Context, s *Session) { _ = s.disconnect(ctx) }
	for _, c := range []struct {
		name  string
		heard []*wire.Frame
		drive func(ctx context.Context, s *Session)
		one   keyups // a transceiver that batches
		split keyups // a transmit-time limit with room for one frame
	}{
		{"answering the peer's DISC", nil,
			func(ctx context.Context, s *Session) {
				s.dispatch(ctx, &wire.Frame{Type: disc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
			},
			keyups{{id, discack}}, keyups{{id}, {discack}}},
		{"the peer's DISC crossing ours",
			[]*wire.Frame{{Type: disc, Src: "N0CALL", Dst: "W1AW", Session: 0x11}},
			disconnecting,
			keyups{{disc}, {id, discack}}, keyups{{disc}, {id}, {discack}}},
		{"disconnecting, and answered",
			[]*wire.Frame{{Type: discack, Src: "N0CALL", Dst: "W1AW", Session: 0x11}},
			disconnecting,
			keyups{{disc}, {id}}, keyups{{disc}, {id}}},
		{"shutting down while connected", nil,
			func(ctx context.Context, s *Session) {
				done, cancel := context.WithCancel(ctx)
				cancel()
				_ = s.Run(done)
			},
			keyups{{id, disc}}, keyups{{id}, {disc}}},
		// A shutdown that lands while the DISCACK is awaited cancels the
		// context the closing identification used to be sent on, and a radio
		// whose carrier sense gives up on a cancelled context then sent it or
		// not by chance.
		{"disconnecting, and shut down during the wait", nil,
			func(ctx context.Context, s *Session) {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				sent := s.tx.(interface{ transmissions() [][]wire.Type })
				go func() {
					for len(sent.transmissions()) == 0 && ctx.Err() == nil {
						time.Sleep(time.Millisecond)
					}
					cancel() // the DISC is out: the wait has begun
				}()
				_ = s.disconnect(ctx)
			},
			keyups{{disc}, {id}}, keyups{{disc}, {id}}},
	} {
		for _, limited := range []bool{false, true} {
			name := c.name
			want := c.one
			if limited {
				name, want = name+", one frame per keyup", c.split
			}
			t.Run(name, func(t *testing.T) {
				ea, _, _ := newPair()
				k := newKeyupEndpoint(t, ea)
				// Every frame of an ending must go out on a context that
				// is live, or on one detached for the purpose: the radio
				// may refuse one already cancelled.
				k.refuseDone = true
				var tx Transceiver = k
				if limited {
					tx = &budgetKeyupEndpoint{k}
				}
				cfg := DefaultConfig()
				cfg.MyCall = "W1AW"
				cfg.AckTimeout = 500 * time.Millisecond
				s, err := New(cfg, tx)
				if err != nil {
					t.Fatal(err)
				}
				putIn(s, StateConnected, "N0CALL", 0x11)
				s.markIdentified() // the handshake identified; what follows is the teardown's own
				for _, f := range c.heard {
					hear(t, ea, f)
				}

				c.drive(context.Background(), s)

				if got := k.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("the teardown went out as %v, want %v", got, want)
				}
			})
		}
	}
}

// A session that ends without a teardown — the link lost, the peer gone —
// identifies once on the way out, at the calling rung, when anything has gone
// out since the last identification. A lost link used to end on the last
// retry of a DATA group, which names nobody, so the station's last
// transmission of the communication identified nothing. A station with
// nothing on the air since identifying stays silent: a peer-gone backstop
// that fires after the station's own timer identified sends nothing more.
func TestASessionThatEndsWithoutATeardownIdentifiesOnTheWayOut(t *testing.T) {
	newStepping := func(t *testing.T) (*Session, *hearingRecorder) {
		t.Helper()
		tx := &hearingRecorder{
			ackRecorder: &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: len(teardownLadder) - 1, ceil: len(teardownLadder) - 1}},
			inbox:       make(chan []byte, 4),
		}
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		cfg.Adapt = true
		cfg.AckTimeout = 20 * time.Millisecond
		cfg.Retries = 1
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		if s.rate == nil {
			t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
		}
		putIn(s, StateConnected, "N0CALL", 0x11)
		s.markIdentified()
		return s, tx
	}
	const callingRung = 1 // QPSK-1/2 on teardownLadder
	rungOf := func(name string) int {
		for i, n := range teardownLadder {
			if n == name {
				return i
			}
		}
		return -1
	}
	afterLastData := func(sends []recordedSend) []recordedSend {
		for i := len(sends) - 1; i >= 0; i-- {
			if sends[i].typ == wire.TypeData {
				return sends[i+1:]
			}
		}
		return sends
	}

	t.Run("the link lost", func(t *testing.T) {
		s, tx := newStepping(t)
		if err := s.sendData(context.Background(), []byte("nobody is listening")); err == nil {
			t.Fatal("a send nobody answered succeeded")
		}
		tail := afterLastData(tx.recorded())
		if len(tail) != 1 || tail[0].typ != wire.TypeID {
			t.Fatalf("after the last DATA the station sent %+v, want one identification", tail)
		}
		if rungOf(tail[0].mode) > callingRung {
			t.Errorf("the closing identification went out at %s, above the calling rung", tail[0].mode)
		}
		if st := s.State(); st == StateConnected {
			t.Error("the lost link left the station connected")
		}
	})

	gone := func(s *Session) {
		s.mu.Lock()
		s.lastHeard = time.Now().Add(-2 * s.peerGoneAfter())
		s.mu.Unlock()
		s.dropIfPeerHasGone(context.Background())
	}
	t.Run("the peer gone, after an acknowledgement of ours", func(t *testing.T) {
		s, tx := newStepping(t)
		if err := s.sendAckOrSREJ(context.Background()); err != nil {
			t.Fatal(err)
		}
		gone(s)
		sends := tx.recorded()
		if len(sends) != 2 || sends[0].typ != wire.TypeAck || sends[1].typ != wire.TypeID {
			t.Fatalf("transmitted %+v, want the acknowledgement and then one identification", sends)
		}
		if rungOf(sends[1].mode) > callingRung {
			t.Errorf("the closing identification went out at %s, above the calling rung", sends[1].mode)
		}
		if st := s.State(); st == StateConnected {
			t.Error("the backstop left the station connected")
		}
	})
	t.Run("the peer gone, nothing of ours since identifying", func(t *testing.T) {
		s, tx := newStepping(t)
		gone(s)
		if sends := tx.recorded(); len(sends) != 0 {
			t.Errorf("transmitted %+v with nothing of ours on the air since the last identification", sends)
		}
		if st := s.State(); st == StateConnected {
			t.Error("the backstop left the station connected")
		}
	})
}
