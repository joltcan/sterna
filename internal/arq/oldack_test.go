package arq

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// An acknowledgement is accepted however old it is, up to 32767 behind the
// highest frame sent (acksUnsent). The chunks of a message that have not gone
// out are above that frame, so they can be more than half the number space from
// an Ack that is itself in range, and compare as at or before it. These tests
// are about those chunks: an acknowledgement says nothing of them at any age.

// An old Ack, by either way it can reach the sender, at the ages where the
// comparison with an unsent chunk turns over.
func TestAnOldAckConfirmsNoFrameThatWasNotSent(t *testing.T) {
	const first, sent = 20001, 20004 // the group in hand is the part's first four
	ways := []struct {
		name string
		fold func(s *Session, ack uint16, confirmed []bool)
	}{
		{"as a reply", func(s *Session, ack uint16, confirmed []bool) {
			s.applyAck(&wire.Frame{Type: wire.TypeAck, Ack: ack}, first, sent, confirmed)
		}},
		{"on the far end's data", func(s *Session, ack uint16, confirmed []bool) {
			s.notePeerAck(ack)
			s.foldPeerAck(first, []int{0, 1, 2, 3}, confirmed)
		}},
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			for _, behind := range []uint16{0, 1, 3, 4, 16384, 16385, 17004, 32755, 32764, 32767} {
				ea, _, _ := newPair()
				s := newSessionPiggyback(t, "N0CALL", ea)
				s.noteSent(sent)
				ack := sent - behind
				if s.acksUnsent(&wire.Frame{Type: wire.TypeAck, Ack: ack}) {
					t.Fatalf("an Ack %d behind was dropped, so this proves nothing", behind)
				}
				confirmed := make([]bool, maxSpan)
				way.fold(s, ack, confirmed)
				want := max(0, 4-int(behind)) // the sent frames at or below it
				wrong := 0
				for i, c := range confirmed {
					if c != (i < want) {
						wrong++
					}
				}
				if wrong != 0 {
					t.Errorf("an Ack %d behind the last frame sent got %d chunks wrong; it covers the first %d and no other",
						behind, wrong, want)
				}
			}
		})
	}
}

// The remembered Ack is judged when it is heard, and again when it is used. A
// session drops it before the numbers move (forgetPeerAck), so the second check
// is a safeguard and this test calls the parts by hand: an Ack as old as can be
// accepted, and then a group counted as sent, is out of range of that group.
func TestARememberedAckIsJudgedAgainWhenItIsUsed(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	s.noteSent(40000)
	s.notePeerAck(40000 - 32767)
	s.noteSent(40004)
	confirmed := make([]bool, 4)
	if s.foldPeerAck(40001, []int{0, 1, 2, 3}, confirmed) {
		t.Error("the group was reported answered")
	}
	for i, c := range confirmed {
		if c {
			t.Errorf("frame %d was confirmed by an acknowledgement of frame 7233", 40001+i)
		}
	}
}

// playsBack puts one old frame of the session in its station's own inbox when
// that station next transmits data, as a recording of it played back would.
type playsBack struct {
	*endpoint
	mu  sync.Mutex
	old *wire.Frame // nil when there is nothing to play
	err error
}

func (p *playsBack) Send(ctx context.Context, raw []byte) error {
	p.mu.Lock()
	if f, err := wire.Decode(raw); p.old != nil && err == nil && f.Type == wire.TypeData {
		p.old.Session = f.Session
		var b []byte
		if b, p.err = p.old.Encode(); p.err == nil {
			p.inbox <- b
		}
		p.old = nil
	}
	p.mu.Unlock()
	return p.endpoint.Send(ctx, raw)
}

// Two whole sessions, a message of three groups, and one acknowledgement from
// 32764 frames before it heard during the first. Send must not report the
// message delivered until the far end holds all of it.
func TestAnOldAckPlayedBackEndsNoMessageEarly(t *testing.T) {
	const last, frames = 40000, 12
	for _, tc := range []struct {
		name string
		old  wire.Frame
		lose int // frames of the first group that never arrive
	}{
		{"an ACK", wire.Frame{Type: wire.TypeAck}, 0},
		{"the Ack of a DATA frame, the first group lost",
			wire.Frame{Type: wire.TypeData, Seq: 1, Payload: []byte("early")}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ea, eb, ch := newPair()
			tx := &playsBack{endpoint: ea}
			caller := newStation(t, "N0CALL", tx, false)
			answerer := newStation(t, "W1AW", eb, true)
			if err := caller.sess.Connect("W1AW"); err != nil {
				t.Fatal(err)
			}
			answerer.await(t, EventConnected, 2*time.Second)
			if err := answerer.sess.Send([]byte("early")); err != nil {
				t.Fatal(err)
			}
			caller.await(t, EventData, 2*time.Second)

			moveNumbers(caller, answerer, last)
			old := tc.old
			old.Flags, old.Ack = wire.FlagAnswerer, last+4-32767
			tx.mu.Lock()
			tx.old = &old
			tx.mu.Unlock()
			ch.drop(tc.lose)
			size := caller.sess.cfg.MaxPayload
			if err := caller.sess.Send(bytes.Repeat([]byte("x"), frames*size)); err != nil {
				t.Fatalf("send: %v", err)
			}
			if got := receivedThrough(answerer); got != last+frames {
				t.Fatalf("Send reported frames through %d delivered, and the far end holds them through %d",
					last+frames, got)
			}
			tx.mu.Lock()
			defer tx.mu.Unlock()
			if tx.old != nil || tx.err != nil {
				t.Fatalf("the old frame was never played back, so this proved nothing: %v", tx.err)
			}
		})
	}
}
