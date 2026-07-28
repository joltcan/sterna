package arq

import (
	"context"
	"sync"
	"testing"
	"time"

	"sterna/wire"
)

// channel is a shared half-duplex medium joining two stations in memory.
//
// This is the seam the whole contributor story rests on: the ARQ state machine
// is the most bug-prone code in the tree and the least pleasant to debug on the
// air, and here two complete stations exchange traffic with no radio, no sound
// card and no waveform. The loss and corruption knobs are what turn it into a
// channel simulator.
type channel struct {
	mu sync.Mutex
	// dropNext discards the next n transmissions, simulating a fade.
	dropNext int
	sent     int
}

type endpoint struct {
	ch    *channel
	peer  chan []byte
	inbox chan []byte
}

func newPair() (*endpoint, *endpoint, *channel) {
	ch := &channel{}
	a := &endpoint{ch: ch, inbox: make(chan []byte, 64)}
	b := &endpoint{ch: ch, inbox: make(chan []byte, 64)}
	a.peer, b.peer = b.inbox, a.inbox
	return a, b, ch
}

func (e *endpoint) Send(ctx context.Context, frame []byte) error {
	e.ch.mu.Lock()
	e.ch.sent++
	drop := e.ch.dropNext > 0
	if drop {
		e.ch.dropNext--
	}
	e.ch.mu.Unlock()
	if drop {
		return nil // transmitted, but nobody heard it
	}
	cp := append([]byte(nil), frame...)
	select {
	case e.peer <- cp:
	default: // receiver is not keeping up; on the air this is a lost frame
	}
	return nil
}

func (e *endpoint) Frames() <-chan []byte { return e.inbox }
func (e *endpoint) Busy() bool            { return false }

func (c *channel) drop(n int) {
	c.mu.Lock()
	c.dropNext = n
	c.mu.Unlock()
}

// station wires a session to one end of the channel and runs it.
type station struct {
	sess   *Session
	events chan Event
	cancel context.CancelFunc
}

func newStation(t *testing.T, call string, tx Transceiver, listen bool, aliases ...string) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.Aliases = aliases
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 4
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(ctx) }()

	st := &station{sess: sess, events: make(chan Event, 64), cancel: cancel}
	go func() {
		for ev := range sess.Events() {
			select {
			case st.events <- ev:
			default:
			}
		}
	}()
	return st
}

func (s *station) await(t *testing.T, kind EventKind, within time.Duration) Event {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case ev := <-s.events:
			if ev.Kind == kind {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event kind %d", kind)
		}
	}
}

// The headline test: two complete stations establish a session, move data and
// tear it down, with no hardware anywhere.
func TestTwoStationsCompleteASession(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer := newStation(t, "W1AW", eb, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	inbound := answerer.await(t, EventConnected, 2*time.Second)
	if !inbound.Inbound || !wire.SameCall(inbound.Peer, "N0CALL") {
		t.Fatalf("answerer saw %+v; want an inbound session from N0CALL", inbound)
	}

	msg := []byte("MBL TNR:0001 PRI:R TXT:the whole chain works end to end")
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	got := answerer.await(t, EventData, 2*time.Second)
	if string(got.Data) != string(msg) {
		t.Fatalf("received %q, want %q", got.Data, msg)
	}

	if err := caller.sess.Disconnect(); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	answerer.await(t, EventDisconnected, 2*time.Second)
}

// Retransmission has to actually work, so drop frames and check the data still
// arrives exactly once.
func TestDataSurvivesLostFrames(t *testing.T) {
	ea, eb, ch := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer := newStation(t, "W1AW", eb, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	ch.drop(2) // the next two transmissions are swallowed by a fade
	msg := []byte("this has to get through anyway")
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send through a lossy channel: %v", err)
	}
	got := answerer.await(t, EventData, 3*time.Second)
	if string(got.Data) != string(msg) {
		t.Fatalf("received %q, want %q", got.Data, msg)
	}

	// A duplicate delivery would mean the receiver acknowledged a resend and
	// passed it up twice; the host must never see the message twice.
	select {
	case ev := <-answerer.events:
		if ev.Kind == EventData {
			t.Fatal("the same payload was delivered to the host twice")
		}
	case <-time.After(400 * time.Millisecond):
	}
}

// Payload larger than one frame must be split and reassembled in order.
func TestLargePayloadIsFragmentedInOrder(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer := newStation(t, "W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := make([]byte, 500) // several frames at the 128-byte default
	for i := range msg {
		msg[i] = byte('A' + i%26)
	}
	go func() { _ = caller.sess.Send(msg) }()

	var assembled []byte
	deadline := time.After(5 * time.Second)
	for len(assembled) < len(msg) {
		select {
		case ev := <-answerer.events:
			if ev.Kind == EventData {
				assembled = append(assembled, ev.Data...)
			}
		case <-deadline:
			t.Fatalf("only %d of %d bytes arrived", len(assembled), len(msg))
		}
	}
	if string(assembled) != string(msg) {
		t.Fatal("the reassembled payload does not match what was sent")
	}
}

// A station answers on any of its callsigns and reports which one was called,
// because hosts route an inbound session to an application by that name.
func TestAnswersOnAliasAndReportsWhichWasCalled(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer := newStation(t, "W1AW", eb, true, "W1AW-RMS", "W1AW-CHAT")

	if err := caller.sess.Connect("W1AW-CHAT"); err != nil {
		t.Fatalf("connecting to an alias: %v", err)
	}
	ev := answerer.await(t, EventConnected, 2*time.Second)
	if !wire.SameCall(ev.CalledAs, "W1AW-CHAT") {
		t.Fatalf("CalledAs = %q; want the alias that was called", ev.CalledAs)
	}
	if got := answerer.sess.CalledAs(); !wire.SameCall(got, "W1AW-CHAT") {
		t.Fatalf("CalledAs() = %q; want W1AW-CHAT", got)
	}
}

// A station that is not listening must refuse rather than stay silent: silence
// is indistinguishable from an absent station and costs the caller its whole
// retry budget to discover.
func TestNotListeningRefusesPromptly(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	_ = newStation(t, "W1AW", eb, false) // deliberately not listening

	start := time.Now()
	err := caller.sess.Connect("W1AW")
	if err == nil {
		t.Fatal("connecting to a station that is not listening should fail")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("refusal took %s; a reason code should make it prompt", time.Since(start))
	}
}

// Aborting drops the session without transmitting anything.
func TestAbortIsSilentAndImmediate(t *testing.T) {
	ea, eb, ch := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer := newStation(t, "W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	ch.mu.Lock()
	before := ch.sent
	ch.mu.Unlock()

	if err := caller.sess.Abort(); err != nil {
		t.Fatal(err)
	}
	if caller.sess.State() == StateConnected {
		t.Fatal("abort should have dropped the session immediately")
	}
	ch.mu.Lock()
	after := ch.sent
	ch.mu.Unlock()
	if after != before {
		t.Fatalf("abort transmitted %d frames; it must be silent", after-before)
	}
}

func TestMyCallIsRequired(t *testing.T) {
	ea, _, _ := newPair()
	if _, err := New(DefaultConfig(), ea); err == nil {
		t.Fatal("a session without a callsign must be refused")
	}
}

// Sub-nodes are addressed by SSID: a station registers its base callsign plus
// one per service, and each is a separate destination. The suffix must never be
// stripped or folded away — that is what keeps the services distinct.
func TestSSIDsAddressSeparateSubNodes(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	// The full AX.25-style range, plus the letter suffixes some software uses.
	answerer := newStation(t, "W1AW", eb, true,
		"W1AW-1", "W1AW-2", "W1AW-7", "W1AW-15", "W1AW-T", "W1AW-R")

	for _, target := range []string{"W1AW", "W1AW-1", "W1AW-7", "W1AW-15", "W1AW-T"} {
		if err := caller.sess.Connect(target); err != nil {
			t.Fatalf("connecting to %s: %v", target, err)
		}
		ev := answerer.await(t, EventConnected, 2*time.Second)
		if ev.CalledAs != target {
			t.Fatalf("called %s but the station answered as %q — the SSID must be preserved exactly",
				target, ev.CalledAs)
		}
		if err := caller.sess.Disconnect(); err != nil {
			t.Fatal(err)
		}
		answerer.await(t, EventDisconnected, 2*time.Second)
	}
}

// A call to an SSID this station does not carry must go unanswered, or every
// sub-node would answer for every other one.
func TestUnregisteredSSIDIsNotAnswered(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	_ = newStation(t, "W1AW", eb, true, "W1AW-1")

	if err := caller.sess.Connect("W1AW-9"); err == nil {
		t.Fatal("a station answered for an SSID it does not carry")
	}
}
