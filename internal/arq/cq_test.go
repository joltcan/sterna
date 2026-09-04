package arq

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// monitorTransceiver refuses every transmission the way a monitor-only radio
// does, and counts the attempts. Asserting that SendCQ returns an error is not
// enough on its own — the point of an interlock is that nothing reaches the
// hardware — so this also records what was offered to it, and the tests below
// require the refusal to come from the choke point rather than from a check
// somewhere above it.
type monitorTransceiver struct {
	mu      sync.Mutex
	offered [][]byte
	inbox   chan []byte
}

var errMonitorOnly = errors.New("radio: station is monitor-only, transmission is disabled")

func newMonitorTransceiver() *monitorTransceiver {
	return &monitorTransceiver{inbox: make(chan []byte)}
}

func (m *monitorTransceiver) Send(_ context.Context, frame []byte) error {
	m.mu.Lock()
	m.offered = append(m.offered, append([]byte(nil), frame...))
	m.mu.Unlock()
	return errMonitorOnly
}
func (m *monitorTransceiver) Frames() <-chan []byte { return m.inbox }
func (m *monitorTransceiver) Busy() bool            { return false }

func (m *monitorTransceiver) types(t *testing.T) []wire.Type {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	return decodeAll(t, m.offered)
}

// recorder keeps a copy of everything a station transmits and passes it on.
//
// Reading the far endpoint's queue directly would race the station sitting on
// it — the session's own run loop is the consumer there — so a test that needs
// to inspect what went on the air taps the sending side instead.
type recorder struct {
	Transceiver
	mu   sync.Mutex
	sent [][]byte
}

func (r *recorder) Send(ctx context.Context, frame []byte) error {
	r.mu.Lock()
	r.sent = append(r.sent, append([]byte(nil), frame...))
	r.mu.Unlock()
	return r.Transceiver.Send(ctx, frame)
}

func (r *recorder) frames(t *testing.T) []*wire.Frame {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*wire.Frame, 0, len(r.sent))
	for _, raw := range r.sent {
		f, err := wire.Decode(raw)
		if err != nil {
			t.Fatalf("a frame that went on the air did not decode: %v", err)
		}
		out = append(out, f)
	}
	return out
}

func decodeAll(t *testing.T, raws [][]byte) []wire.Type {
	t.Helper()
	var out []wire.Type
	for _, raw := range raws {
		f, err := wire.Decode(raw)
		if err != nil {
			t.Fatalf("a frame offered to the transmitter did not decode: %v", err)
		}
		out = append(out, f.Type)
	}
	return out
}

// The headline behaviour: a station hearing somebody else's general call
// surfaces it. This is the whole discovery loop the chat applications are built
// on — without it a client never learns that anyone is out there.
func TestCQFromAnotherStationIsSurfaced(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "SM0ABC", ea, false)
	listener := newStation(t, "W1AW", eb, true)

	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}
	ev := listener.await(t, EventCQ, 2*time.Second)
	if !wire.SameCall(ev.Peer, "SM0ABC") {
		t.Fatalf("CQ reported from %q; want SM0ABC", ev.Peer)
	}
	if ev.Bandwidth != "NARROW" {
		t.Fatalf("CQ advertised %q; want the caller's own token NARROW", ev.Bandwidth)
	}
}

// The bandwidth token has to survive the air in both directions, or a client
// cannot tell whether it can work the station it just heard.
func TestCQBandwidthRoundTrips(t *testing.T) {
	for _, want := range []string{"NARROW", "WIDE"} {
		ea, eb, _ := newPair()
		caller := newStation(t, "SM0ABC", ea, false)
		listener := newStation(t, "W1AW", eb, true)

		if err := caller.sess.SendCQ(want); err != nil {
			t.Fatalf("SendCQ(%q): %v", want, err)
		}
		if ev := listener.await(t, EventCQ, 2*time.Second); ev.Bandwidth != want {
			t.Fatalf("sent %q, heard %q", want, ev.Bandwidth)
		}
	}
}

// A CQ belongs to no session, so it must be accepted from a station we have
// never spoken to. Matching it by session identifier — the rule for every other
// frame that names no station — would drop every CQ ever heard.
func TestCQIsAcceptedFromAStrangerWithNoSession(t *testing.T) {
	ea, _, _ := newPair()
	listener := newStation(t, "W1AW", ea, true)
	if listener.sess.State() == StateConnected {
		t.Fatal("this test needs an idle station")
	}

	raw, err := (&wire.Frame{Type: wire.TypeCQ, Src: "SM0XYZ", Dst: "CQ",
		Payload: []byte("WIDE")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	f, err := wire.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !listener.sess.forMe(f) {
		t.Fatal("a stranger's CQ was rejected; nothing would ever be discovered")
	}
}

// The broadcast pseudo-call is not a way in. It used to be: every addressed
// type took the same exemption, so a CONNECT to "CQ" was accepted as though it
// had named us and a station could open a session here without knowing the
// callsign it was calling.
func TestBroadcastDestinationDoesNotOpenASession(t *testing.T) {
	ea, _, _ := newPair()
	listener := newStation(t, "W1AW", ea, true)

	for _, dst := range []string{"CQ", "ALL", ""} {
		raw, err := (&wire.Frame{Type: wire.TypeConnect, Src: "SM0XYZ", Dst: dst,
			Session: 0x1234}).Encode()
		if err != nil {
			t.Fatal(err)
		}
		f, err := wire.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if listener.sess.forMe(f) {
			t.Fatalf("a CONNECT addressed to %q was accepted; it names no station of ours", dst)
		}
	}
}

// A CQ is a transmission by this station, so it carries the same
// identification obligation as any other. It is in fact the case that needs it
// most: a CQ is typically the first thing an otherwise silent station puts on
// the air.
func TestCQIdentifiesTheStation(t *testing.T) {
	ea, _, _ := newPair()
	tx := &recorder{Transceiver: ea}
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}

	// The order matters, not merely the presence: the identification has to
	// precede the call.
	got := tx.frames(t)
	if len(got) != 2 || got[0].Type != wire.TypeID || got[1].Type != wire.TypeCQ {
		var kinds []wire.Type
		for _, f := range got {
			kinds = append(kinds, f.Type)
		}
		t.Fatalf("frames on the air were %v; want an ID then a CQ", kinds)
	}
	if string(got[0].Payload) != "SM0ABC" {
		t.Fatalf("identification carried %q; want the station callsign", got[0].Payload)
	}
}

// PENDING brackets the send and CANCELPENDING releases it, so a chat client can
// treat a CQ as an operation in progress. A host that sees the first and never
// the second stays parked forever.
func TestCQIsBracketedByPendingAndCancelPending(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStation(t, "SM0ABC", ea, false)
	_ = newStation(t, "W1AW", eb, true)

	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}

	var order []EventKind
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-caller.events:
			switch ev.Kind {
			case EventPending, EventCancelPending:
				order = append(order, ev.Kind)
			}
			if len(order) == 2 {
				if order[0] != EventPending || order[1] != EventCancelPending {
					t.Fatalf("event order was %v; want PENDING then CANCELPENDING", order)
				}
				return
			}
		case <-deadline:
			t.Fatalf("a CQ produced %v; want PENDING then CANCELPENDING", order)
		}
	}
}

// The release has to survive a failed send too, or a refused CQ leaves the host
// parked on a PENDING that never clears.
func TestCQReleasesPendingEvenWhenTheSendFails(t *testing.T) {
	tx := newMonitorTransceiver()
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.SendCQ("NARROW"); err == nil {
		t.Fatal("SendCQ should have failed on a transceiver that refuses to transmit")
	}
	var order []EventKind
	deadline := time.After(2 * time.Second)
	for len(order) < 2 {
		select {
		case ev := <-caller.events:
			switch ev.Kind {
			case EventPending, EventCancelPending:
				order = append(order, ev.Kind)
			}
		case <-deadline:
			t.Fatalf("a failed CQ produced %v; the PENDING must still be released", order)
		}
	}
	if order[0] != EventPending || order[1] != EventCancelPending {
		t.Fatalf("event order was %v; want PENDING then CANCELPENDING", order)
	}
}

// A monitor-only station must not transmit a CQ, and the refusal has to come
// from the transmit choke point rather than from a check the link layer could
// forget: everything the session offers goes through Transceiver.Send, so a
// station whose Send refuses puts nothing on the air.
//
// The identification frame is offered first and refused first, which is what
// aborts the call — so the CQ itself is never even built.
func TestCQIsRefusedByAMonitorOnlyStation(t *testing.T) {
	tx := newMonitorTransceiver()
	caller := newStation(t, "SM0ABC", tx, false)

	err := caller.sess.SendCQ("NARROW")
	if !errors.Is(err, errMonitorOnly) {
		t.Fatalf("SendCQ = %v; want the transmitter's refusal", err)
	}
	for _, typ := range tx.types(t) {
		if typ == wire.TypeCQ {
			t.Fatal("a CQ was offered to the transmitter of a monitor-only station")
		}
	}
}

// A bandwidth token is echoed into a line-oriented host protocol at the far
// end, so a station may not put whitespace, control characters or an unbounded
// string on the air — the same rule the wire format applies to callsigns.
func TestCQRefusesAnUnusableBandwidthToken(t *testing.T) {
	tx := newMonitorTransceiver()
	caller := newStation(t, "SM0ABC", tx, false)

	for _, tok := range []string{"", "NAR ROW", "WIDE\r", strings.Repeat("N", maxCQBandwidth+1)} {
		if err := caller.sess.SendCQ(tok); err == nil {
			t.Fatalf("SendCQ(%q) was accepted; the token must be refused before anything is keyed", tok)
		}
	}
	if got := tx.types(t); len(got) != 0 {
		t.Fatalf("a refused CQ still offered %v to the transmitter", got)
	}
}

// The reverse of the rule above, for a token that arrives from a station that
// does not follow it. The call is still worth surfacing — a station heard is
// the point of the frame — but the token is dropped rather than passed on.
func TestHeardCQWithAnUnusableTokenStillSurfaces(t *testing.T) {
	ea, eb, _ := newPair()
	listener := newStation(t, "W1AW", eb, true)

	raw, err := (&wire.Frame{Type: wire.TypeCQ, Src: "SM0XYZ", Dst: "CQ",
		Payload: []byte("WIDE\rDISCONNECTED")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := ea.Send(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	ev := listener.await(t, EventCQ, 2*time.Second)
	if !wire.SameCall(ev.Peer, "SM0XYZ") {
		t.Fatalf("CQ reported from %q; want SM0XYZ", ev.Peer)
	}
	if ev.Bandwidth != "" {
		t.Fatalf("bandwidth = %q; a token carrying a carriage return must not be passed on", ev.Bandwidth)
	}
}

// A general call belongs to no session, so it must not be stamped with one.
// Labelling a frame meant for everybody with the name of a conversation
// between two stations is wrong even where nothing currently reads it.
func TestCQCarriesNoSessionIdentifier(t *testing.T) {
	ea, eb, _ := newPair()
	tx := &recorder{Transceiver: ea}
	caller := newStation(t, "SM0ABC", tx, false)
	answerer := newStation(t, "W1AW", eb, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	if err := caller.sess.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ: %v", err)
	}

	var cqs int
	for _, f := range tx.frames(t) {
		if f.Type != wire.TypeCQ {
			continue
		}
		cqs++
		if f.Session != 0 {
			t.Fatalf("CQ carried session 0x%08x; a general call belongs to no session", f.Session)
		}
		if !wire.IsBroadcast(f.Dst) {
			t.Fatalf("CQ was addressed to %q; a general call is addressed to everyone", f.Dst)
		}
	}
	if cqs != 1 {
		t.Fatalf("%d CQ frames went out; want exactly one", cqs)
	}
}

// A liveness timer anyone on the frequency can reset is not a liveness timer.
//
// heard() used to record any frame that passed forMe, which was harmless
// while the only unaddressed frames accepted were identification and beacons.
// Accepting general calls changed that: on a busy channel a stranger's CQ
// arrives every few seconds, and each one postponed the peer-gone backstop.
// Measured before the fix: a vanished peer was written off after three
// identification intervals on a silent channel, and never at all with one
// unrelated station calling CQ.
func TestAStrangersCQDoesNotKeepADeadPeerAlive(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStationWindow(t, "N0CALL", ea, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	waitState(t, answerer.sess, StateConnected)

	before := lastHeardOf(answerer.sess)
	time.Sleep(20 * time.Millisecond)

	// A CQ from somebody else entirely, exactly as it arrives off the air.
	cq := &wire.Frame{
		Type: wire.TypeCQ, Version: wire.Version,
		Src: "K2XYZ", Dst: "CQ", Payload: []byte("NARROW"),
	}
	raw, err := cq.Encode()
	if err != nil {
		t.Fatal(err)
	}
	eb.inbox <- raw
	// It must still be surfaced to the host — discovery is the whole point.
	answerer.await(t, EventCQ, 3*time.Second)

	if after := lastHeardOf(answerer.sess); !after.Equal(before) {
		t.Errorf("a stranger's CQ moved the peer-liveness clock (%v -> %v): any "+
			"station on the frequency can now hold a dead session open", before, after)
	}
}

func lastHeardOf(s *Session) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastHeard
}
