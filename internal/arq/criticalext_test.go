package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// unknownCriticalExt is a critical extension no build implements yet.
var unknownCriticalExt = wire.TLV{Type: 0x85, Value: []byte{1}}

// A frame carrying a critical extension this build does not implement is not
// acted on, whatever its type (SPEC §10.10.2). Only a CONNECT has a reply that
// can say why, and it is refused out loud (see the CONNECT case beside the
// other guards); a DATA, an ACK or a DISC is dropped and nothing is sent. Before,
// only the CONNECT was checked: the payload of such a DATA reached the host,
// and such a DISC tore the session down.
func TestAFrameWithAnUnknownCriticalExtensionIsNotActedOn(t *testing.T) {
	newConnected := func(t *testing.T) (*Session, *endpoint, *endpoint) {
		t.Helper()
		ea, eb, _ := newPair()
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		s, err := New(cfg, ea)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, "N0CALL", 0x11)
		return s, ea, eb
	}
	ctx := context.Background()

	t.Run("DATA", func(t *testing.T) {
		s, _, eb := newConnected(t)
		data := &wire.Frame{Type: wire.TypeData, Session: 0x11, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("critical")}
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: data.Type, Session: data.Session, Seq: data.Seq,
			Flags: data.Flags, Payload: data.Payload, Extensions: []wire.TLV{unknownCriticalExt}}))
		if n := len(s.events); n != 0 {
			t.Errorf("the DATA was acted on: %d events for the host, want none", n)
		}
		if sent := sentSince(eb.inbox); len(sent) != 0 {
			t.Errorf("the DATA was answered with %d frames, want nothing on the air", len(sent))
		}
		// The same frame without the extension is delivered and acknowledged:
		// the drop is the extension's doing, not something else about it.
		s.handleIncoming(ctx, encoded(t, data))
		if n := len(s.events); n != 1 {
			t.Errorf("an ordinary DATA gave %d events, want its payload", n)
		}
		if sent := sentSince(eb.inbox); len(sent) == 0 {
			t.Error("an ordinary polled DATA drew no acknowledgement")
		}
	})

	t.Run("DISC", func(t *testing.T) {
		s, _, eb := newConnected(t)
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11,
			Extensions: []wire.TLV{unknownCriticalExt}}))
		if st := s.State(); st != StateConnected {
			t.Errorf("the DISC tore the session down: the station is %s", st)
		}
		if sent := sentSince(eb.inbox); len(sent) != 0 {
			t.Errorf("the DISC was answered with %d frames, want nothing on the air", len(sent))
		}
	})

	t.Run("ACK while waiting for one", func(t *testing.T) {
		s, ea, _ := newConnected(t)
		s.noteSent(1) // the frame these acknowledge: one of a frame never sent is ignored for that alone
		ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeAck, Session: 0x11, Ack: 1,
			Extensions: []wire.TLV{unknownCriticalExt}})
		if f, err := s.awaitAny(ctx, 100*time.Millisecond, wire.TypeAck, wire.TypeSREJ); err == nil {
			t.Fatalf("the ACK was taken as the answer: %+v", f)
		}
		ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeAck, Session: 0x11, Ack: 1})
		if _, err := s.awaitAny(ctx, time.Second, wire.TypeAck, wire.TypeSREJ); err != nil {
			t.Errorf("an ordinary ACK was not taken as the answer: %v", err)
		}
	})
}

// A relay carries what it is named to carry, whatever else the frame says: it
// acts on the route alone, which it implements, and a relay that dropped the
// frames its own build could not read would cut off every newer pair of
// endpoints routed through it (SPEC §10.10.4).
func TestARelayRepeatsAFrameWithAnUnknownCriticalExtension(t *testing.T) {
	ea, eb, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "SM3RLY"
	cfg.Digipeat = true
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	f := &wire.Frame{Type: wire.TypeData, Session: 0x77, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("onward")}
	if err := wire.SetPath(f, wire.Path{Hops: []string{"SM3RLY"}, Origin: "N0CALL"}); err != nil {
		t.Fatal(err)
	}
	f.Extensions = append(f.Extensions, unknownCriticalExt)

	s.handleIncoming(context.Background(), encoded(t, f))

	var repeated bool
	for _, got := range sentSince(eb.inbox) {
		if got.Type == wire.TypeData && got.Seq == 1 {
			if _, ok := got.Extension(unknownCriticalExt.Type); !ok {
				t.Error("the repeat lost the extension; a relay must not otherwise alter the frame")
			}
			repeated = true
		}
	}
	if !repeated {
		t.Fatal("the relay did not repeat a frame it was named to carry because of an extension it does not implement")
	}
}
