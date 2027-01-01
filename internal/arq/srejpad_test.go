package arq

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A selective reject's bitmap is a whole number of octets, and the bits of
// its last octet past the highest frame the receiver holds are padding. They
// are sent as ones (H-2 of the 2026-12-28 security review).
//
// A clear bit says a frame arrived, and that stays true for as long as the
// session lasts. A set bit says a frame is missing, which a later reply can
// correct at the cost of one retransmission. So every bit of a conforming
// bitmap can be believed whenever it is read, however late the reply and
// however many copies of it arrive, provided no bit is clear for a frame
// the receiver does not hold. Padding sent as zeros was exactly that: the
// bits after the last frame held said "arrived" about frames that had not
// been sent yet when the reply was made.
func TestASelectiveRejectPadsItsBitmapWithOnes(t *testing.T) {
	const ours = 0x5ec2e700
	for _, c := range []struct {
		name  string
		point uint16   // the contiguous delivery point before the frames arrive
		held  []uint16 // frames that arrive above a hole, the last one polled
		ack   uint16
		want  []byte
	}{
		// SPEC §30.5.5's example.
		{"6 missing, 7 and 8 held", 5, []uint16{7, 8}, 5, []byte{0b1111_1001}},
		{"1 missing, 2 to 4 held", 0, []uint16{2, 3, 4}, 0, []byte{0b1111_0001}},
		{"1 missing, 2 held", 0, []uint16{2}, 0, []byte{0b1111_1101}},
		// A bitmap that fills its octets has no padding to set.
		{"1 missing, 2 to 8 held", 0, []uint16{2, 3, 4, 5, 6, 7, 8}, 0, []byte{0b0000_0001}},
		{"1 and 9 missing, 2 to 8 and 10 held", 0, []uint16{2, 3, 4, 5, 6, 7, 8, 10}, 0, []byte{0b0000_0001, 0b1111_1101}},
		{"across the wrap: 65535 missing, 0 and 1 held", 65534, []uint16{0, 1}, 65534, []byte{0b1111_1001}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			cfg.Window = 8
			tx := &recordingTx{}
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", ours)
			s.markIdentified()
			s.mu.Lock()
			s.rxSeq, s.answered = c.point, true
			s.mu.Unlock()
			ctx := context.Background()
			for i, seq := range c.held {
				f := &wire.Frame{Type: wire.TypeData, Session: ours, Seq: seq, Payload: []byte("x")}
				if i == len(c.held)-1 {
					f.Flags = wire.FlagPoll
				}
				s.handleIncoming(ctx, encoded(t, f))
			}
			tx.mu.Lock()
			sent := append([][]byte(nil), tx.sent...)
			tx.mu.Unlock()
			if len(sent) != 1 {
				t.Fatalf("the poll drew %d frames, want one reply", len(sent))
			}
			reply, err := wire.Decode(sent[0])
			if err != nil {
				t.Fatal(err)
			}
			if reply.Type != wire.TypeSREJ || reply.Ack != c.ack {
				t.Fatalf("the reply is %v Ack=%d, want a SREJ at %d", reply.Type, reply.Ack, c.ack)
			}
			if !bytes.Equal(reply.Payload, c.want) {
				t.Fatalf("the bitmap is %08b, want %08b: a clear bit past the highest frame held "+
					"says a frame arrived that had not been sent", reply.Payload, c.want)
			}
		})
	}
}

// lossyAir joins two running stations and lets the test lose a DATA frame on
// its way out, and put one reply in place of another on its way back.
type lossyAir struct {
	mu sync.Mutex
	// lose is how many more times each DATA sequence number is lost.
	lose map[uint16]int
	// poll is the sequence number of the last polled DATA frame sent.
	poll uint16
	// swap says what goes on the air for a reply: the reply itself, other
	// frames in its place, or others with it. Nil leaves it.
	swap func(poll uint16, reply *wire.Frame, raw []byte) [][]byte
}

// sender is the transceiver of the station that sends data.
type lossySender struct {
	*endpoint
	air *lossyAir
}

func (l lossySender) Send(ctx context.Context, raw []byte) error {
	if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeData {
		l.air.mu.Lock()
		if f.Flags&wire.FlagPoll != 0 {
			l.air.poll = f.Seq
		}
		lost := l.air.lose[f.Seq] > 0
		if lost {
			l.air.lose[f.Seq]--
		}
		l.air.mu.Unlock()
		if lost {
			return nil // transmitted, and not heard
		}
	}
	return l.endpoint.Send(ctx, raw)
}

// receiver is the transceiver of the station that receives it.
type lossyReceiver struct {
	*endpoint
	air *lossyAir
}

func (l lossyReceiver) Send(ctx context.Context, raw []byte) error {
	out := [][]byte{raw}
	if f, err := wire.Decode(raw); err == nil && (f.Type == wire.TypeAck || f.Type == wire.TypeSREJ) {
		l.air.mu.Lock()
		if l.air.swap != nil {
			out = l.air.swap(l.air.poll, f, raw)
		}
		l.air.mu.Unlock()
	}
	for _, raw := range out {
		if err := l.endpoint.Send(ctx, raw); err != nil {
			return err
		}
	}
	return nil
}

// The whole exchange, between two stations of this build. Window 4, nothing
// trimmed. Frames 1 to 4 go out and 1 is lost: the reply is a SREJ at 0
// naming frame 1. The next group is 1, 5, 6, 7 and 6 is lost. What arrives
// as the reply to it is a second copy of the first reply, octet for octet,
// as one held up on the way, or one drawn by a poll sent twice, would
// arrive. Its bits for 5 to 7 are padding.
//
// Sent as zeros and read up to the poll, which is 7, they confirmed frame 6.
// It was never sent again, and Send returned nil with the far host holding
// five frames of twelve. No attacker is in this, and no transmit-time limit.
//
// Twice: with the copy in place of the reply to that group, the reply itself
// lost; and with the copy arriving just ahead of it, both heard.
func TestALateSelectiveRejectConfirmsNothingItsReceiverDoesNotHold(t *testing.T) {
	for _, c := range []struct {
		name    string
		andThen bool // the reply the copy displaced is heard after it
	}{
		{"the copy in place of the reply", false},
		{"the copy ahead of the reply", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			air := &lossyAir{lose: map[uint16]int{1: 1, 6: 1}}
			var first []byte
			played := false
			air.swap = func(poll uint16, reply *wire.Frame, raw []byte) [][]byte {
				switch {
				case first == nil:
					if reply.Type != wire.TypeSREJ || reply.Ack != 0 || poll != 4 {
						t.Errorf("the exchange is not the one this test is about: the first reply is %v Ack=%d "+
							"to poll %d, want a SREJ at 0 to poll 4", reply.Type, reply.Ack, poll)
					}
					first = append([]byte(nil), raw...)
				case !played && poll == 7:
					played = true
					if c.andThen {
						return [][]byte{first, raw}
					}
					return [][]byte{first}
				}
				return [][]byte{raw}
			}
			caller := newStationWindow(t, "N0CALL", lossySender{ea, air}, false, 4)
			answerer := newStationWindow(t, "W1AW", lossyReceiver{eb, air}, true, 4)
			if err := caller.sess.Connect("W1AW"); err != nil {
				t.Fatal(err)
			}
			answerer.await(t, EventConnected, 2*time.Second)

			msg := make([]byte, 12*128)
			for i := range msg {
				msg[i] = byte('a' + i/128)
			}
			err := sendWithin(t, caller.sess, msg, 60*time.Second)
			air.mu.Lock()
			wasPlayed := played
			air.mu.Unlock()
			if !wasPlayed {
				t.Fatal("frame 7 was never the poll; the late reply was not played")
			}
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			// Send has returned nil, so every octet has been acknowledged,
			// and what was acknowledged had been handed to the host first.
			var got []byte
			for len(got) < len(msg) {
				select {
				case ev := <-answerer.events:
					if ev.Kind == EventData {
						got = append(got, ev.Data...)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("Send returned nil and the far host holds %d of %d octets (%d of 12 frames): "+
						"a late selective reject's pad bits confirmed a frame that was lost",
						len(got), len(msg), len(got)/128)
				}
			}
			if !bytes.Equal(got, msg) {
				t.Fatal("the far host was given something other than what was sent")
			}
		})
	}
}
