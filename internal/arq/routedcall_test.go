package arq

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A routed call waits for its CONNACK as a one-frame group waits for its reply:
// the acknowledgement timeout times one plus the relays. The answer crosses
// every relay on the way back, as the CONNECT did on the way out, and with an
// unscaled wait a CONNACK still on its way was taken for silence and the call
// spent another attempt. Here the answer arrives one and a half timeouts after
// the CONNECT through one relay: inside the scaled wait, after the old one.
func TestARoutedCallWaitsForItsConnackThroughEveryRelay(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	ack := caller.sess.cfg.AckTimeout

	done := make(chan error, 1)
	go func() { done <- caller.sess.Connect("W1AW", "SM3RLY") }()
	call := readFrame(t, eb.inbox, wire.TypeConnect)
	time.Sleep(ack * 3 / 2)

	answer := &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL", Session: call.Session}
	if err := wire.SetPath(answer, wire.Path{Hops: []string{"SM3RLY"}, Next: 1, Origin: "W1AW"}); err != nil {
		t.Fatal(err)
	}
	hear(t, ea, answer)
	if err := callReturns(t, done, 3*ack); err != nil {
		t.Fatalf("the routed call failed with its answer on the way: %v", err)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeConnect {
			t.Fatalf("the call was repeated %v after its first CONNECT, inside the wait one relay is owed",
				ack*3/2)
		}
	}
}
