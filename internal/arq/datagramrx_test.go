package arq

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

func encode(t *testing.T, f *wire.Frame) []byte {
	t.Helper()
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// kind2 is a well-formed datagram from src.
func kind2(src string, content ...byte) *wire.Frame {
	return &wire.Frame{Type: wire.TypeBeacon, Src: src, Dst: "ALL",
		Payload: append([]byte{DatagramKindOctets}, content...)}
}

// notDatagrams is every way a BEACON can fail to be a datagram of this
// revision, one per receiver rule of SPEC 30.15.3, and why. The sources
// differ so that the heard list can be counted.
func notDatagrams() []struct {
	why string
	f   *wire.Frame
} {
	pl := []byte{DatagramKindOctets, 'h', 'i'}
	routed := &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAH", Dst: "ALL", Payload: pl}
	if err := wire.SetPath(routed, wire.Path{Origin: "SM0AAH", Hops: []string{"RELAY"}, Next: 1}); err != nil {
		panic(err)
	}
	return []struct {
		why string
		f   *wire.Frame
	}{
		{"no destination", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAA", Payload: pl}},
		{"addressed to CQ", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAB", Dst: "CQ", Payload: pl}},
		{"addressed to this station", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAC", Dst: "W1AW", Payload: pl}},
		{"addressed to a group name", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAD", Dst: "#NET", Payload: pl}},
		{"citing a session", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAE", Dst: "ALL", Session: 77, Payload: pl}},
		{"bearing FlagAuth", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAF", Dst: "ALL", Flags: wire.FlagAuth, Payload: pl}},
		{"an unknown critical extension", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAG", Dst: "ALL", Payload: pl,
			Extensions: []wire.TLV{{Type: 0xFA, Value: []byte{1}}}}},
		{"routed", routed},
		{"no payload", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAI", Dst: "ALL"}},
		{"a kind octet and no content", &wire.Frame{Type: wire.TypeBeacon, Src: "SM0AAJ", Dst: "ALL", Payload: pl[:1]}},
		{"content one octet over the receive limit", kind2("SM0AAK", make([]byte, DatagramMaxReceive+1)...)},
		{"no source", &wire.Frame{Type: wire.TypeBeacon, Dst: "ALL", Payload: pl}},
		{"a broadcast name as its source", &wire.Frame{Type: wire.TypeBeacon, Src: "CQ", Dst: "ALL", Payload: pl}},
		{"this station's own callsign as its source", &wire.Frame{Type: wire.TypeBeacon, Src: "w1aw", Dst: "ALL", Payload: pl}},
	}
}

// rxStation is an idle station fed by hand, with everything it transmits
// counted.
func rxStation(t *testing.T, optIn bool) (*station, *endpoint, *channel) {
	t.Helper()
	ea, _, ch := newPair()
	st := newStation(t, "W1AW", ea, true)
	st.sess.SetDatagrams(optIn)
	return st, ea, ch
}

func nextDatagram(t *testing.T, s *Session) Datagram {
	t.Helper()
	select {
	case d := <-s.Datagrams():
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no datagram was handed to the host")
		return Datagram{}
	}
}

// settle waits until the station has handled everything injected so far: a
// general call injected behind it comes out as an event, and frames are
// handled in order.
func settle(t *testing.T, st *station, inbox chan<- []byte) {
	t.Helper()
	inbox <- encode(t, &wire.Frame{Type: wire.TypeCQ, Src: "SM0END", Dst: "CQ", Payload: []byte("NARROW")})
	for {
		select {
		case ev := <-st.events:
			if ev.Kind == EventCQ && ev.Peer == "SM0END" {
				return
			}
			t.Fatalf("a host event was raised: kind %d from %q", ev.Kind, ev.Peer)
		case <-time.After(5 * time.Second):
			t.Fatal("the station never reached the end marker")
		}
	}
}

func sentOn(ch *channel) int {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.sent
}

// The behaviour of a station whose host has not asked for datagrams, which
// is also what a build from before datagrams did with a BEACON, run on that
// build before this file existed: it raises no host event, hands nothing to
// the datagram lane and transmits nothing, whatever the BEACON says, and it
// enters each sender in the heard list, its own callsign excepted.
func TestWithoutTheOptInABeaconRaisesNoEventAndTransmitsNothing(t *testing.T) {
	st, ea, ch := rxStation(t, false)
	frames := []*wire.Frame{
		kind2("SM0OK1", 'h', 'i'),
		kind2("SM0OK2", make([]byte, DatagramMaxContent)...),
		{Type: wire.TypeBeacon, Src: "SM0OK3", Dst: "ALL", Flags: wire.FlagPoll | wire.FlagHasData, Payload: []byte{2, 1}},
		{Type: wire.TypeBeacon, Src: "SM0OK4", Dst: "ALL", Payload: []byte{2, 1},
			Extensions: []wire.TLV{{Type: 0x7A, Value: []byte{1}}}},
	}
	strangers := map[string]bool{}
	for _, c := range notDatagrams() {
		frames = append(frames, c.f)
	}
	for _, f := range frames {
		ea.inbox <- encode(t, f)
		if f.Src != "" && !wire.SameCall(f.Src, "W1AW") {
			strangers[f.Src] = true
		}
	}
	// settle fails on any event that is not its own marker.
	settle(t, st, ea.inbox)
	select {
	case d := <-st.sess.Datagrams():
		t.Fatalf("a datagram from %s was queued for a host that had not asked", d.Source)
	default:
	}
	if n := sentOn(ch); n != 0 {
		t.Fatalf("the station transmitted %d frames on hearing BEACONs", n)
	}
	heard := map[string]bool{}
	for _, h := range st.sess.Heard() {
		heard[h.Call] = true
	}
	for call := range strangers {
		if !heard[call] {
			t.Errorf("%s sent a BEACON and is not in the heard list", call)
		}
	}
	if heard["w1aw"] || heard["W1AW"] {
		t.Error("the station's own callsign is in its heard list")
	}
	if st.sess.State() != StateListening {
		t.Errorf("the station is %s after hearing BEACONs; it was LISTENING", st.sess.State())
	}
}

// With the opt-in, a datagram is handed over with its source, its kind and
// its content, and still nothing is transmitted and no event raised.
func TestADatagramIsHandedToAHostThatAskedForIt(t *testing.T) {
	st, ea, ch := rxStation(t, true)
	content := []byte{0x00, '\r', '\n', ' ', 0xFF, 'D', 'A', 'T', 'A'}
	ea.inbox <- encode(t, kind2("SM0ABC-7", content...))
	d := nextDatagram(t, st.sess)
	if d.Source != "SM0ABC-7" || d.Kind != DatagramKindOctets || !bytes.Equal(d.Content, content) {
		t.Fatalf("handed over %+v", d)
	}
	// An optional extension this build does not know is ignored and the
	// datagram delivered; so are the advisory flags.
	ea.inbox <- encode(t, &wire.Frame{Type: wire.TypeBeacon, Src: "SM0OPT", Dst: "all", Flags: wire.FlagPoll,
		Payload: []byte{2, 'x'}, Extensions: []wire.TLV{{Type: 0x7A, Value: []byte{1}}}})
	if d := nextDatagram(t, st.sess); d.Source != "SM0OPT" || string(d.Content) != "x" {
		t.Fatalf("a datagram with an unknown optional extension was handed over as %+v", d)
	}
	settle(t, st, ea.inbox)
	if n := sentOn(ch); n != 0 {
		t.Fatalf("the station transmitted %d frames on receiving datagrams", n)
	}
}

// Each receiver rule of SPEC 30.15.3: a BEACON that breaks one is dropped,
// with no event and nothing transmitted, and the next good datagram is the
// first thing the host is handed.
func TestEachDatagramReceiverRuleDropsSilently(t *testing.T) {
	for _, c := range notDatagrams() {
		t.Run(c.why, func(t *testing.T) {
			st, ea, ch := rxStation(t, true)
			ea.inbox <- encode(t, c.f)
			ea.inbox <- encode(t, kind2("SM0GOOD", 'o', 'k'))
			if d := nextDatagram(t, st.sess); d.Source != "SM0GOOD" {
				t.Fatalf("a BEACON %s was handed to the host: %+v", c.why, d)
			}
			settle(t, st, ea.inbox)
			if n := sentOn(ch); n != 0 {
				t.Fatalf("the station transmitted %d frames", n)
			}
		})
	}
}

// The rules as a table over the frame alone, with the limits at their edges.
func TestDatagramRefusal(t *testing.T) {
	for _, c := range notDatagrams() {
		// Two of them are refused before this function is asked: forMe
		// refuses this station's own source, and unknownCritical a critical
		// extension it does not implement.
		if c.why == "this station's own callsign as its source" || c.why == "an unknown critical extension" {
			continue
		}
		if datagramRefusal(c.f) == "" {
			t.Errorf("a BEACON %s is taken for a datagram", c.why)
		}
	}
	for _, f := range []*wire.Frame{
		kind2("SM0ABC", 0),
		kind2("SM0ABC", make([]byte, DatagramMaxReceive)...),
		{Type: wire.TypeBeacon, Src: "SM0ABC", Dst: " all ", Payload: []byte{0xFF, 0}},
	} {
		if why := datagramRefusal(f); why != "" {
			t.Errorf("a datagram of %d payload octets to %q is refused: %s", len(f.Payload), f.Dst, why)
		}
	}
}

// The kind registry binds senders. A receiver hands over every kind with
// its number, so a kind assigned later needs no receiver changed.
func TestEveryDatagramKindIsDelivered(t *testing.T) {
	st, ea, _ := rxStation(t, true)
	for _, kind := range []uint8{0x00, 0x01, 0x02, 0x03, 0x7F, 0xEF, 0xF0, 0xFF} {
		ea.inbox <- encode(t, &wire.Frame{Type: wire.TypeBeacon, Src: "SM0ABC", Dst: "ALL", Payload: []byte{kind, 'x'}})
		if d := nextDatagram(t, st.sess); d.Kind != kind || string(d.Content) != "x" {
			t.Fatalf("kind %#x was handed over as %+v", kind, d)
		}
	}
}

// The receive limit: 423 content octets are handed over whole, though no
// station of this revision sends more than 128.
func TestADatagramAtTheReceiveLimitIsDelivered(t *testing.T) {
	st, ea, _ := rxStation(t, true)
	content := bytes.Repeat([]byte{0xA5}, DatagramMaxReceive)
	ea.inbox <- encode(t, kind2("SM0ABC", content...))
	if d := nextDatagram(t, st.sess); !bytes.Equal(d.Content, content) {
		t.Fatalf("%d content octets arrived as %d", len(content), len(d.Content))
	}
}

// Received datagrams have a lane of their own. A host that reads nothing
// loses datagrams and nothing else: the event queue holds none of them, so
// a session's own state events are not displaced by a stranger's frames.
func TestDatagramsNobodyReadsDoNotDisplaceStateEvents(t *testing.T) {
	ea, _, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	s.SetDatagrams(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	const sent = 200
	for i := 0; i < sent; i++ {
		ea.inbox <- encode(t, kind2("SM0ABC", byte(i)))
	}
	ea.inbox <- encode(t, &wire.Frame{Type: wire.TypeCQ, Src: "SM0END", Dst: "CQ", Payload: []byte("NARROW")})
	// The first event, with nothing having read the queue, is the marker.
	select {
	case ev := <-s.Events():
		if ev.Kind != EventCQ || ev.Peer != "SM0END" {
			t.Fatalf("the first event is kind %d from %q; datagrams must not travel in the event queue", ev.Kind, ev.Peer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the station stalled behind datagrams nobody read")
	}
	if n := len(s.Datagrams()); n != datagramQueue {
		t.Errorf("%d datagrams are waiting; the lane holds %d", n, datagramQueue)
	}
	// The oldest are kept: the lane drops what arrives when it is full.
	if d := <-s.Datagrams(); d.Content[0] != 0 {
		t.Errorf("the first datagram waiting is number %d; want the first sent", d.Content[0])
	}
}

// A BEACON says nothing about a session. One in the peer's callsign does
// not refresh the peer-gone backstop, and one citing the live session does
// not either, nor does it reset the count of unanswered transmissions.
// Datagrams are still handed over while the session is up.
func TestABeaconIsNotEvidenceOfASession(t *testing.T) {
	ea, eb, ch := newPair()
	a := newStation(t, "SM0ABC", ea, false)
	b := newStation(t, "W1AW", eb, true)
	b.sess.SetDatagrams(true)
	if err := a.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	b.await(t, EventConnected, 5*time.Second)
	a.await(t, EventConnected, 5*time.Second)

	read := func() (time.Time, int) {
		b.sess.mu.Lock()
		defer b.sess.mu.Unlock()
		return b.sess.lastHeard, b.sess.unheard
	}
	// Let the handshake's own frames settle, then mark the state.
	settleB := func() {
		eb.inbox <- encode(t, &wire.Frame{Type: wire.TypeCQ, Src: "SM0END", Dst: "CQ", Payload: []byte("NARROW")})
		b.await(t, EventCQ, 5*time.Second)
	}
	settleB()
	b.sess.mu.Lock()
	b.sess.unheard = 3
	b.sess.mu.Unlock()
	before, _ := read()
	sent := sentOn(ch)
	sess := b.sess.SessionID()

	for _, f := range []*wire.Frame{
		kind2("SM0ABC", 'p', 'e', 'e', 'r'),
		{Type: wire.TypeBeacon, Src: "SM0XYZ", Dst: "ALL", Session: sess, Payload: []byte{2, 1}},
		{Type: wire.TypeBeacon, Src: "SM0ABC", Dst: "ALL", Session: sess, Payload: []byte{2, 1}},
		kind2("SM0XYZ", 's', 't', 'r'),
	} {
		eb.inbox <- encode(t, f)
	}
	// The two with Session 0 are datagrams and are handed over mid-session.
	if d := nextDatagram(t, b.sess); d.Source != "SM0ABC" || string(d.Content) != "peer" {
		t.Fatalf("the peer's datagram arrived as %+v", d)
	}
	if d := nextDatagram(t, b.sess); d.Source != "SM0XYZ" || string(d.Content) != "str" {
		t.Fatalf("a stranger's datagram arrived as %+v", d)
	}
	settleB()
	after, unheard := read()
	if !after.Equal(before) {
		t.Error("a BEACON moved the peer-gone backstop")
	}
	if unheard != 3 {
		t.Errorf("a BEACON citing the session reset the count of unanswered transmissions to %d", unheard)
	}
	if b.sess.State() != StateConnected || b.sess.SessionID() != sess {
		t.Errorf("the session changed: %s, %#x", b.sess.State(), b.sess.SessionID())
	}
	if n := sentOn(ch) - sent; n != 0 {
		t.Errorf("%d frames were transmitted on hearing BEACONs mid-session", n)
	}
	// The control: the peer's identification citing the session is still
	// evidence that it is there, and says nothing about the exchange, so the
	// count of unanswered transmissions stays where it was.
	time.Sleep(2 * time.Millisecond)
	eb.inbox <- encode(t, &wire.Frame{Type: wire.TypeID, Src: "SM0ABC", Session: sess, Payload: []byte("SM0ABC")})
	settleB()
	now, unheard := read()
	if !now.After(before) {
		t.Error("the peer's identification citing the session no longer refreshes the backstop; the test measures nothing")
	}
	if unheard != 3 {
		t.Errorf("an identification reset the count of unanswered transmissions to %d; "+
			"heard by one end and not the other it would set the two ends' counts apart", unheard)
	}
}

// A datagram that arrives while the station waits for a reply of its own is
// handed over from inside the wait: here, the wait for an answer to a call
// nobody answers.
//
// The wait is made to outlast the test, and the call is withdrawn when the
// datagram has been read. With the ordinary second or so of waiting, a slow
// machine could read the datagram after the call had given up, when the run
// loop and not the wait had handed it over; the test then skipped, and a
// skip is a pass to anyone not reading the verbose output.
func TestADatagramIsDeliveredFromInsideAWait(t *testing.T) {
	tx := newDGRadio()
	st := newDGStationWith(t, "N0CALL", tx, false, func(cfg *Config) { cfg.AckTimeout = 10 * time.Minute })
	st.s.SetDatagrams(true)
	ctx, withdraw := context.WithCancel(context.Background())
	defer withdraw()
	called := make(chan error, 1)
	go func() { called <- st.s.ConnectContext(ctx, "W1AW") }()
	deadline := time.Now().Add(5 * time.Second)
	for len(tx.sent()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the call never transmitted")
		}
		time.Sleep(time.Millisecond)
	}
	tx.inbox <- encode(t, kind2("SM0ABC", 'w', 'a', 'i', 't'))
	d := nextDatagram(t, st.s)
	select {
	case err := <-called:
		t.Fatalf("the call ended (%v) before the datagram was read: it was not shown to come from inside the wait", err)
	default:
	}
	if got := st.s.State(); got != StateConnecting {
		t.Fatalf("the station is %s with its call unanswered and not withdrawn; want %s", got, StateConnecting)
	}
	if string(d.Content) != "wait" {
		t.Fatalf("handed over %+v", d)
	}
	// Before the call is withdrawn, so that what a withdrawal transmits is
	// not this test's to know.
	for _, k := range tx.sent() {
		for _, s := range k {
			if s.f.Type != wire.TypeID && s.f.Type != wire.TypeConnect {
				t.Fatalf("the station transmitted a %s; a datagram draws no transmission", s.f.Type)
			}
		}
	}
	withdraw()
	select {
	case <-called:
	case <-time.After(10 * time.Second):
		t.Fatal("the withdrawn call did not return")
	}
}

// Two stations, end to end: one sends, the other's host is handed the same
// octets, and the receiver transmits nothing.
func TestADatagramCrossesBetweenTwoStations(t *testing.T) {
	ea, eb, ch := newPair()
	a := newStation(t, "SM0ABC", ea, false)
	b := newStation(t, "W1AW", eb, true)
	b.sess.SetDatagrams(true)
	content := []byte("to everyone on the channel")
	if err := a.sess.SendDatagram(DatagramKindOctets, content); err != nil {
		t.Fatal(err)
	}
	d := nextDatagram(t, b.sess)
	if d.Source != "SM0ABC" || d.Kind != DatagramKindOctets || !bytes.Equal(d.Content, content) {
		t.Fatalf("handed over %+v", d)
	}
	if n := sentOn(ch); n != 2 {
		t.Fatalf("%d frames crossed the channel; want the sender's identification and datagram and nothing from the receiver", n)
	}
	// The sender, which did not ask for datagrams, is handed nothing.
	select {
	case d := <-a.sess.Datagrams():
		t.Fatalf("the sender was handed %+v", d)
	default:
	}
}

// The one transmission a BEACON can occasion is a relay's repeat: a relay
// carries every frame type it is named to (SPEC 10.10.4), and that rule is
// not the datagram's to change. So a station run as a relay repeats a
// routed BEACON that names it, with its identification, and hands its own
// host nothing; and the repeat, like any BEACON with a route, is a datagram
// to nobody. A conforming datagram carries no route, and one without is
// never repeated.
func TestARelayRepeatsARoutedBeaconAndDeliversItToNobody(t *testing.T) {
	tx := &recordingTx{}
	cfg := DefaultConfig()
	cfg.MyCall = "SM2DIGI"
	cfg.Digipeat = true
	relay, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	relay.SetDatagrams(true)
	ctx := context.Background()

	routed := kind2("SM0ABC", 'h', 'i')
	if err := wire.SetPath(routed, wire.Path{Hops: []string{"SM2DIGI"}, Next: 0, Origin: "SM0ABC"}); err != nil {
		t.Fatal(err)
	}
	relay.handleIncoming(ctx, encode(t, routed))
	if n := tx.countType(wire.TypeBeacon); n != 1 {
		t.Fatalf("the relay repeated a routed BEACON %d times, want once: a relay carries every frame type", n)
	}
	select {
	case d := <-relay.Datagrams():
		t.Fatalf("the relay handed its own host %+v", d)
	case ev := <-relay.Events():
		t.Fatalf("the relay raised event kind %d", ev.Kind)
	default:
	}

	// What it put on the air, arriving at a station that takes datagrams.
	var repeat []byte
	tx.mu.Lock()
	for _, raw := range tx.sent {
		if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeBeacon {
			repeat = raw
		}
	}
	tx.mu.Unlock()
	st, ea, ch := rxStation(t, true)
	ea.inbox <- repeat
	ea.inbox <- encode(t, kind2("SM0GOOD", 'o', 'k'))
	if d := nextDatagram(t, st.sess); d.Source != "SM0GOOD" {
		t.Fatalf("a relayed BEACON was handed to a host: %+v", d)
	}
	if n := sentOn(ch); n != 0 {
		t.Fatalf("the receiving station transmitted %d frames", n)
	}

	// An ordinary datagram, with no route, is not repeated by the relay and
	// is handed to its host.
	before := tx.countType(wire.TypeBeacon)
	relay.handleIncoming(ctx, encode(t, kind2("SM0ABC", 'h', 'i')))
	if n := tx.countType(wire.TypeBeacon); n != before {
		t.Fatalf("the relay repeated a datagram that carries no route")
	}
	if d := nextDatagram(t, relay); d.Source != "SM0ABC" || string(d.Content) != "hi" {
		t.Fatalf("the relay's host was handed %+v", d)
	}
	tx.mu.Lock()
	n := len(tx.sent)
	tx.mu.Unlock()
	if n != 2 || tx.countType(wire.TypeID) != 1 {
		t.Errorf("the relay made %d frames in all; want its identification and the one repeat", n)
	}
}
