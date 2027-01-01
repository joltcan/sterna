package arq

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A relay that is waiting for a reply of its own does not repeat what it is
// named to carry, and says so (SPEC §10.10.4). Repeating would key on top of
// the reply it waits for, and assembling the repeat drains the receive channel
// into the run loop's hold, where the wait would never see the reply that
// followed — it would time out with its answer in hand. So the relay leaves the
// frame to the endpoints' own retransmission, and the reply that arrives next
// is still taken as the answer.
func TestARelayWaitingForItsOwnReplyLeavesTheRepeatAndKeepsTheReply(t *testing.T) {
	ea, eb, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "SM3RLY"
	cfg.Digipeat = true
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	s.SetLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo})))
	putIn(s, StateConnected, "W1AW", 0x11)
	s.noteSent(1) // the frame the awaited ACK answers

	routed := &wire.Frame{Type: wire.TypeData, Session: 0x77, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("onward")}
	if err := wire.SetPath(routed, wire.Path{Hops: []string{"SM3RLY"}, Origin: "N0CALL"}); err != nil {
		t.Fatal(err)
	}
	ea.inbox <- encoded(t, routed)
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeAck, Session: 0x11, Ack: 1})

	f, err := s.awaitAny(context.Background(), time.Second, wire.TypeAck, wire.TypeSREJ)
	if err != nil {
		t.Fatalf("the wait lost its own reply behind a frame it was named to relay: %v", err)
	}
	if f.Type != wire.TypeAck || f.Session != 0x11 {
		t.Fatalf("the wait returned %+v, want its own session's ACK", f)
	}
	if sent := sentSince(eb.inbox); len(sent) != 0 {
		t.Errorf("the relay keyed %d frames while waiting for its own reply", len(sent))
	}
	if !strings.Contains(log.String(), "not repeating a frame while waiting") {
		t.Errorf("the relay left a frame it was named to carry without a word at the default level:\n%s", log.String())
	}
}
