package arq

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A session frame says which end of the session sent it, and a station drops
// one that bears its own end's mark (M-3 of the 2026-12-28 security review).
//
// DATA, ACK and SREJ carry no callsigns: the session identifier is the whole
// of their address, and it is the same in both directions. A station that
// heard one of its own again had nothing to tell it by. The radio discards
// an exact copy of what it has just sent, for three seconds; a repeater that
// plays back what it heard, or anybody with a recording, is later than that.
// The frame was then the peer's as far as this layer could see.
//
// Both ends, since the mark differs between them: the station that made the
// call sends its session frames with FlagAnswerer clear, and the one that
// answered sends them with it set.

// keptTx keeps every frame a station transmits, as it went out.
type keptTx struct {
	Transceiver
	mu  sync.Mutex
	raw [][]byte
}

func (k *keptTx) Send(ctx context.Context, frame []byte) error {
	k.mu.Lock()
	k.raw = append(k.raw, append([]byte(nil), frame...))
	k.mu.Unlock()
	return k.Transceiver.Send(ctx, frame)
}

// last is the last frame of a type the station sent, and its octets.
func (k *keptTx) last(t *testing.T, typ wire.Type) (*wire.Frame, []byte) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	for i := len(k.raw) - 1; i >= 0; i-- {
		if f, err := wire.Decode(k.raw[i]); err == nil && f.Type == typ {
			return f, k.raw[i]
		}
	}
	t.Fatalf("the station sent no %v", typ)
	return nil, nil
}

// A station's own DATA frame, played back to it octet for octet, is not
// delivered to its host as data from its peer. The peer's next frame, which
// has the same sequence number, is: that it arrives intact also says the
// played-back frame took no place in the receive window.
func TestAStationsOwnDataPlayedBackIsNotThePeers(t *testing.T) {
	for _, c := range []struct {
		name     string
		answered bool // the station under test answered the call
	}{
		{"the station that called", false},
		{"the station that answered", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			tx := &keptTx{Transceiver: ea}
			st := newStationWindow(t, "W1AW", tx, true, 4)
			far := newScriptedPeer(eb, 0)
			if c.answered {
				far.call("N0CALL", "W1AW", 0x5ec2e700)
				st.await(t, EventConnected, 2*time.Second)
			} else if err := st.sess.Connect("N0CALL"); err != nil {
				t.Fatal(err)
			}
			if err := sendWithin(t, st.sess, []byte("my own words"), 10*time.Second); err != nil {
				t.Fatal(err)
			}
			own, raw := tx.last(t, wire.TypeData)
			if got := own.Flags&wire.FlagAnswerer != 0; got != c.answered {
				t.Fatalf("the station's DATA frame has FlagAnswerer %v; it answered the call: %v", got, c.answered)
			}

			ea.inbox <- raw // the playback
			// And then the peer's own first frame, marked as the peer's end.
			far.send(&wire.Frame{Type: wire.TypeData, Version: 1, Session: own.Session, Seq: 1, Ack: 1,
				Flags: wire.FlagPoll, Payload: []byte("the peer's words")})
			ev := st.await(t, EventData, 3*time.Second)
			if string(ev.Data) != "the peer's words" {
				t.Fatalf("the host was given %q as data from %s: the station's own transmission, played back", ev.Data, ev.Peer)
			}
		})
	}
}

// The same for an acknowledgement, where what is lost is not privacy but
// the data. A station that has received a frame has sent an ACK for it, and
// that ACK, played back while the station is itself waiting for one, read as
// its peer confirming what the station had just sent: Send reported
// delivered a frame the far end never took in.
//
// The far end here sends one frame, loses the first copy of the one it is
// then sent, and answers that poll only with the station's own ACK.
func TestAStationsOwnAcknowledgementPlayedBackConfirmsNothing(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &keptTx{Transceiver: ea}
	caller, peer := callScripted(t, tx, eb, 1, 0)

	peer.send(&wire.Frame{Type: wire.TypeData, Version: 1, Session: peer.sessionID(), Seq: 1,
		Flags: wire.FlagPoll, Payload: []byte("one frame the other way")})
	caller.await(t, EventData, 3*time.Second)
	// The ACK follows the delivery, so it is waited for.
	deadline := time.Now().Add(3 * time.Second)
	var own *wire.Frame
	for own == nil {
		tx.mu.Lock()
		for _, raw := range tx.raw {
			if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeAck {
				own = f
			}
		}
		tx.mu.Unlock()
		if own == nil {
			if time.Now().After(deadline) {
				t.Fatal("the station never acknowledged the frame it was sent")
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	_, ownRaw := tx.last(t, wire.TypeAck)
	if own.Ack != 1 || own.Flags&wire.FlagAnswerer != 0 {
		t.Fatalf("the station's own ACK is Ack=%d flags %#x; want Ack=1 from the calling end", own.Ack, own.Flags)
	}

	peer.mu.Lock()
	peer.lose[1] = 1
	peer.onPoll = func(n int, _, _ *wire.Frame) []*wire.Frame {
		if n != 1 {
			return nil // honestly from here on
		}
		peer.play(ownRaw)      // the playback,
		return []*wire.Frame{} // and no reply of the far end's own
	}
	peer.mu.Unlock()
	err := sendWithin(t, caller.sess, []byte("one frame"), 20*time.Second)
	if got := peer.taken(1); err == nil && got != 1 {
		t.Fatal("Send returned nil and the far end does not hold the frame: " +
			"the station's own acknowledgement, played back, confirmed it")
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}
