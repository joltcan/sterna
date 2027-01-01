package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// cappingEndpoint is an endpoint that also offers AckRungCapper, recording
// whether the session routed an acknowledgement through the rung cap.
type cappingEndpoint struct {
	*endpoint
	capped int
}

func (c *cappingEndpoint) AtRxCappedRung(fn func() error) error {
	c.capped++
	return fn()
}

// When the transceiver can cap the acknowledgement rung, the session must send
// its acknowledgement through that cap and not straight down Send. This is the
// wiring the answerer-step-down fix depends on; a refactor that bypassed it
// would put every acknowledgement back at the ceiling with no test failing and
// only a 25% real-time flake to show for it.
func TestAPolledFrameIsAcknowledgedThroughTheRungCap(t *testing.T) {
	ea, eb, _ := newPair()
	capped := &cappingEndpoint{endpoint: ea}
	s := newSessionPiggyback(t, "N0CALL", capped)
	s.SetListen(true)

	s.mu.Lock()
	s.state, s.peer, s.sessID = StateConnected, "W1AW", 99
	s.mu.Unlock()

	// A data frame that asks for a reply.
	s.dispatch(context.Background(), &wire.Frame{
		Type: wire.TypeData, Session: 99, Seq: 0, Flags: wire.FlagPoll, Payload: []byte("hi")})

	if capped.capped != 1 {
		t.Fatalf("the acknowledgement was sent through the rung cap %d times, want exactly 1: "+
			"a polled frame must be answered through AtRxCappedRung so the reply is held to the "+
			"rung the far end can actually decode", capped.capped)
	}
	// And the acknowledgement really went out - the cap wraps a send, it does
	// not replace it.
	if got := len(transmitted(eb)); got == 0 {
		t.Error("no acknowledgement was transmitted at all")
	}
}

// A transceiver without the capability still acknowledges - the capability is
// optional and its absence must not silence the reply.
func TestAPolledFrameIsStillAcknowledgedWithoutTheCap(t *testing.T) {
	ea, eb, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea) // plain endpoint, no AckRungCapper
	s.SetListen(true)

	s.mu.Lock()
	s.state, s.peer, s.sessID = StateConnected, "W1AW", 99
	s.mu.Unlock()

	s.dispatch(context.Background(), &wire.Frame{
		Type: wire.TypeData, Session: 99, Seq: 0, Flags: wire.FlagPoll, Payload: []byte("hi")})

	if got := len(transmitted(eb)); got == 0 {
		t.Error("a station whose transceiver cannot cap the rung sent no acknowledgement at all")
	}
}
