package arq

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// failingEndpoint refuses transmissions after the first n frames, the way a
// radio does when carrier sense gives up on a busy channel.
type failingEndpoint struct {
	*endpoint
	allow atomic.Int32 // frames permitted before every send fails
}

var errChannelBusy = errors.New("radio: channel busy for 30s, giving up on this transmission")

func (f *failingEndpoint) Send(ctx context.Context, frame []byte) error {
	if f.allow.Add(-1) < 0 {
		return errChannelBusy
	}
	return f.endpoint.Send(ctx, frame)
}

// A Send that fails after sequence numbers were reserved must end the
// session, not merely return an error. The numbers are burned — reserved
// before the first transmission so retransmissions are never renumbered —
// and a later Send uses fresh numbers the far end will hold forever while
// it waits for the gap. Caught live on the bench: a 30-second carrier-sense
// give-up returned an error, the session stayed "connected", the peer
// buffered sixteen frames it could never deliver, and both stations
// beaconed identification into a dead link for two hours.
func TestFailedSendTearsTheSessionDown(t *testing.T) {
	ea, eb, _ := newPair()
	fe := &failingEndpoint{endpoint: ea}
	fe.allow.Store(2) // ID and CONNECT get out; then the radio dies
	caller := newStationWindow(t, "N0CALL", fe, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	err := caller.sess.Send([]byte("this transmission will be refused by the radio"))
	if err == nil {
		t.Fatal("Send succeeded through a radio that refuses to transmit")
	}

	// The caller's session must be down, promptly — not after a timeout.
	deadline := time.Now().Add(2 * time.Second)
	for caller.sess.State() == StateConnected {
		if time.Now().After(deadline) {
			t.Fatal("the session is still connected after a failed send; " +
				"its sequence space is burned and the peer can never heal — " +
				"this is the zombie that beacons identification into a dead link")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The teardown must not fire when nothing failed — a session that
// disconnects after every successful transfer would be its own bug.
func TestSuccessfulSendLeavesTheSessionUp(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStationWindow(t, "N0CALL", ea, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	if err := caller.sess.Send([]byte("an ordinary transfer")); err != nil {
		t.Fatalf("send: %v", err)
	}
	answerer.await(t, EventData, 5*time.Second)
	if caller.sess.State() != StateConnected {
		t.Fatal("a successful send tore the session down")
	}
}
