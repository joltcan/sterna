package arq

import (
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Traffic that is not ours — an undecodable burst, or a frame addressed to
// another station — must not make the link layer emit a host notification.
// It used to emit a one-directional "busy" event with no matching "clear",
// which a host that gates transmit on the busy signal would latch on forever,
// unable to transmit on a channel that had long gone quiet. Channel occupancy
// is the radio squelch's job (internal/radio), which reports both edges; the
// energy that carried this traffic already tripped it. So the link layer stays
// silent here, and this test holds it to that.
func TestForeignTrafficEmitsNoHostEvent(t *testing.T) {
	ea, eb, _ := newPair()
	_ = ea
	// A quiet station: not connected, not listening, so nothing it hears is
	// its business and nothing should reach the host.
	s := newStation(t, "W1AW", eb, false)

	var mu sync.Mutex
	var kinds []EventKind
	go func() {
		for ev := range s.sess.Events() {
			mu.Lock()
			kinds = append(kinds, ev.Kind)
			mu.Unlock()
		}
	}()

	// An undecodable burst.
	eb.inbox <- []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}
	// A well-formed frame addressed to somebody else.
	foreign := &wire.Frame{Type: wire.TypeData, Version: wire.Version,
		Src: "K2XYZ", Dst: "N0CALL", Session: 0x1234, Seq: 1, Payload: []byte("not for us")}
	raw, err := foreign.Encode()
	if err != nil {
		t.Fatal(err)
	}
	eb.inbox <- raw

	// Absence has to be waited for: give the receive path time to process both
	// frames and emit anything it would, then assert it emitted nothing.
	time.Sleep(200 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(kinds) != 0 {
		t.Errorf("foreign traffic produced %d host event(s) %v; the link layer must stay silent and leave occupancy to the squelch", len(kinds), kinds)
	}
}
