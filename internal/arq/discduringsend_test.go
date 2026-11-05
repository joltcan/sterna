package arq

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A DISC that arrives while a data group waits for its acknowledgement ends
// the send. The wait dispatches what it hears, so the DISC was answered and
// the session closed inside it, and the group was then retransmitted into
// the closed session for the whole retry budget: [DATA] [ID DISCACK], then
// [DATA] again until the budget ran out, then [ID], from the link-lost path
// finishing the session a second time and reporting a second disconnection,
// with no peer.
func TestAPeersDISCDuringTheAckWaitEndsTheSend(t *testing.T) {
	ea, _, _ := newPair()
	k := newKeyupEndpoint(t, ea)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.AckTimeout = 100 * time.Millisecond
	s, err := New(cfg, k)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	s.markIdentified()
	// Heard during the first acknowledgement wait, the only thing that reads
	// the channel while the group is outstanding.
	hear(t, ea, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})

	err = s.sendData(context.Background(), []byte("data the peer hung up on"))
	if !errors.Is(err, ErrNotConnected) {
		t.Errorf("sendData returned %v, want ErrNotConnected", err)
	}
	want := [][]wire.Type{{wire.TypeData}, {wire.TypeID, wire.TypeDiscAck}}
	if got := k.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("transmitted %v, want %v: nothing after the DISCACK", got, want)
	}
	disconnected := 0
	for done := false; !done; {
		select {
		case e := <-s.Events():
			if e.Kind == EventDisconnected {
				disconnected++
				if e.Peer != "N0CALL" {
					t.Errorf("the disconnection named peer %q, want N0CALL", e.Peer)
				}
			}
		default:
			done = true
		}
	}
	if disconnected != 1 {
		t.Errorf("the session reported %d disconnections, want 1", disconnected)
	}
}
