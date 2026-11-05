package arq

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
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

func (e *endpoint) Send(_ context.Context, frame []byte) error {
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

// Aborting has ended the session by the time Abort returns, and sends no
// DISC. It used to send nothing at all, and here that left the session's
// last transmission naming nobody: this caller cannot batch, so its CONNECT
// went out after its ID, in a transmission of its own. The abort sends the
// identification that is owed.
func TestAbortEndsTheSessionAndSendsNoDISC(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &sendLog{endpoint: ea}
	caller := newStation(t, "N0CALL", tx, false)
	answerer := newStation(t, "W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	before := len(tx.frames())

	if err := caller.sess.Abort(); err != nil {
		t.Fatal(err)
	}
	if caller.sess.State() == StateConnected {
		t.Fatal("abort returned with the session still up")
	}
	if after := tx.frames()[before:]; len(after) != 1 || after[0].Type != wire.TypeID {
		t.Fatalf("abort transmitted %v; want the identification it owed, alone, and no DISC", frameTypes(after))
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

// Establishment refuses what the session could not honour, and says which.
// All three of these were accepted silently until the specification draft's
// audit went looking (Appendix B, Q15/Q22/Q25); none is reachable from this
// implementation, which is the point — they are what arrives from a station
// speaking something else, or from a stranger.
func TestEstablishmentRefusesWhatItCannotHonour(t *testing.T) {
	send := func(t *testing.T, f *wire.Frame) *wire.Frame {
		t.Helper()
		ea, eb, _ := newPair()
		newStation(t, "TESTA", ea, true)
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := eb.Send(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		deadline := time.After(3 * time.Second)
		for {
			select {
			case got := <-eb.Frames():
				d, err := wire.Decode(got)
				if err != nil || d.Type != wire.TypeConnAck {
					continue
				}
				return d
			case <-deadline:
				t.Fatal("no CONNACK: a refusal must be spoken, or the caller burns its whole retry budget finding out")
				return nil
			}
		}
	}

	// Q25: session zero is the sentinel for "no session". A session whose own
	// identifier says it is not one cannot be told from connectionless
	// traffic, and the peer-gone backstop keys on that distinction.
	t.Run("session zero", func(t *testing.T) {
		got := send(t, &wire.Frame{Type: wire.TypeConnect, Version: 1,
			Src: "TESTB", Dst: "TESTA", Session: 0})
		if got.Reason == wire.ReasonNormal {
			t.Fatal("a call with session identifier zero was accepted")
		}
	})

	// Q22: a critical extension is one the sender says must be understood.
	// Ignoring it and carrying on is the subtly broken session the wire
	// package's own comment warns about.
	t.Run("unknown critical extension", func(t *testing.T) {
		got := send(t, &wire.Frame{Type: wire.TypeConnect, Version: 1,
			Src: "TESTB", Dst: "TESTA", Session: 0x5EED,
			Extensions: []wire.TLV{{Type: 0x81, Value: []byte{1}}}})
		if got.Reason != wire.ReasonUnsupportedCritical {
			t.Fatalf("a call carrying an unimplemented critical extension answered %s; want unsupported-critical", got.Reason)
		}
	})

	// A well-formed call still connects: the guards must refuse the broken
	// cases and nothing else.
	t.Run("ordinary call still accepted", func(t *testing.T) {
		got := send(t, &wire.Frame{Type: wire.TypeConnect, Version: 1,
			Src: "TESTB", Dst: "TESTA", Session: 0x5EED})
		if got.Reason != wire.ReasonNormal {
			t.Fatalf("an ordinary call was refused with %s", got.Reason)
		}
		if got.Session != 0x5EED {
			t.Fatalf("the answer carried session %#x, not the caller's %#x — the caller now verifies this", got.Session, 0x5EED)
		}
	})
}

// Q15, the caller's half: an accepting answer carrying somebody else's
// session identifier must not open a session. The answerer adopts the
// caller's identifier and echoes it, so a mismatch is an answer to another
// station's call that happens to be addressed here, or a stale one from a
// session already torn down — and adopting it leaves the two ends numbering
// the same conversation differently for its whole life.
func TestACallerIgnoresAnAcknowledgementForAnotherSession(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "TESTA", ea, false)

	// A far end that always answers, always accepting, always with the wrong
	// session identifier.
	go func() {
		for raw := range eb.Frames() {
			f, err := wire.Decode(raw)
			if err != nil || f.Type != wire.TypeConnect {
				continue
			}
			ack := &wire.Frame{Type: wire.TypeConnAck, Version: 1,
				Src: "TESTB", Dst: f.Src, Session: f.Session ^ 0xFFFF,
				Reason: wire.ReasonNormal}
			if out, err := ack.Encode(); err == nil {
				_ = eb.Send(context.Background(), out)
			}
		}
	}()

	err := caller.sess.Connect("TESTB")
	if err == nil {
		t.Fatal("a CONNACK for a different session opened a session; the two ends would number the conversation differently for its whole life")
	}
	if got := caller.sess.State(); got == StateConnected {
		t.Fatalf("state is %v after a mismatched acknowledgement", got)
	}
}

// Two stations calling each other in the same moment. Until the tiebreak
// existed, which session survived was decided by which frame landed first:
// a coin flip that could leave the pair numbering two different
// conversations, or bouncing refusals off each other while both retry
// budgets drained. The rule has to be one both ends can apply alone and
// reach opposite answers from — the alphabetically lower callsign's call
// wins — and the test that matters is exactly that they disagree in the
// right direction.
func TestCrossedCallsAreSettledByCallsignNotByTiming(t *testing.T) {
	// TESTA < TESTZ, so A's call must win and Z's must yield, whichever
	// order the frames happen to arrive in.
	ea, eb, _ := newPair()
	a := newStation(t, "TESTA", ea, true)
	z := newStation(t, "TESTZ", eb, true)

	var wg sync.WaitGroup
	wg.Add(2)
	var aErr, zErr error
	go func() { defer wg.Done(); aErr = a.sess.Connect("TESTZ") }()
	go func() { defer wg.Done(); zErr = z.sess.Connect("TESTA") }()
	wg.Wait()

	if aErr != nil {
		t.Fatalf("the lower callsign's call did not complete: %v", aErr)
	}
	if zErr != nil {
		t.Fatalf("the higher callsign yielded but did not end up connected: %v", zErr)
	}
	if got := a.sess.State(); got != StateConnected {
		t.Fatalf("TESTA state = %v, want connected", got)
	}
	if got := z.sess.State(); got != StateConnected {
		t.Fatalf("TESTZ state = %v, want connected", got)
	}
	// One conversation, not two: both ends must hold the same session
	// identifier, which is the whole point of settling the race.
	if a.sess.SessionID() != z.sess.SessionID() {
		t.Fatalf("the pair settled on two different sessions (%#x and %#x); "+
			"the tiebreak exists so that cannot happen",
			a.sess.SessionID(), z.sess.SessionID())
	}
}

// The deterministic half of the crossed call above, which reached this case
// only by racing: a host asking for a call to the station we are already
// talking to has got what it asked for, and refusing makes the answer depend
// on which microsecond the peer's CONNECT landed in. Asking for a *different*
// station while busy is still refused, because that one cannot be honoured.
func TestCallingTheStationWeAreAlreadyTalkingToIsNotAFailure(t *testing.T) {
	for _, c := range []struct {
		name    string
		call    string
		wantErr bool
	}{
		{"the same station", "TESTZ", false},
		{"the same station in lower case", "testz", false},
		{"somebody else", "TESTQ", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			s := newStation(t, "TESTA", ea, false).sess
			s.mu.Lock()
			s.state, s.peer, s.sessID = StateConnected, "TESTZ", 0x1234
			s.mu.Unlock()

			err := s.Connect(c.call)
			if c.wantErr && err == nil {
				t.Fatalf("calling %s while connected to TESTZ was allowed", c.call)
			}
			if !c.wantErr && err != nil {
				t.Fatalf("calling the station we are connected to failed: %v", err)
			}
			// Either way the live session must be untouched: a call that
			// renumbers the conversation it declined to make is worse than
			// the refusal.
			if got := s.SessionID(); got != 0x1234 {
				t.Errorf("the live session was renumbered to %#x", got)
			}
			if got := s.State(); got != StateConnected {
				t.Errorf("state = %v, want still connected", got)
			}
		})
	}
}
