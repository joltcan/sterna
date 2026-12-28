package arq

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// routed puts f on a one-hop route through via, first sent by its own source:
// delivered, as the relay's repeat arrives, or still in transit, as the
// destination overhears it straight from the sender.
func routed(t *testing.T, f *wire.Frame, via string, delivered bool) *wire.Frame {
	t.Helper()
	p := wire.Path{Hops: []string{via}, Origin: f.Src}
	if delivered {
		p.Next = 1
	}
	if err := wire.SetPath(f, p); err != nil {
		t.Fatal(err)
	}
	return f
}

// A routed frame that has not completed its route is not its destination's to
// act on, whatever its type (SPEC §10.10.4; L-9 of the 2026-12-28 security
// review). Only a CONNECT and the session frames were held to that. Where
// the two ends of a routed session also hear each other, a DISC, a DISCACK,
// a CONNACK, a probe and an identification were taken from the direct copy,
// answered into the relay's repeat of it, and then taken again from the
// relay.
func TestARoutedFrameStillInTransitIsNotActedOn(t *testing.T) {
	ea, _, _ := newPair()
	st := newStation(t, "W1AW", ea, true)
	putIn(st.sess, StateConnected, "N0CALL", 0x1234, "SM2DIGI")

	for _, typ := range []wire.Type{wire.TypeID, wire.TypeConnAck, wire.TypeDisc, wire.TypeDiscAck, wire.TypePing, wire.TypePong} {
		frame := func() *wire.Frame {
			f := &wire.Frame{Type: typ, Src: "N0CALL", Dst: "W1AW", Session: 0x1234}
			if typ == wire.TypeID {
				f.Dst, f.Payload = "", []byte("N0CALL")
			}
			return f
		}
		if st.sess.forMe(routed(t, frame(), "SM2DIGI", false)) {
			t.Errorf("a routed %s still in transit was taken as this station's to act on", typ)
		}
		if !st.sess.forMe(routed(t, frame(), "SM2DIGI", true)) {
			t.Errorf("a routed %s that completed its route was not taken", typ)
		}
		unreadable := frame()
		unreadable.Extensions = []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}
		if st.sess.forMe(unreadable) {
			t.Errorf("a %s whose route cannot be read was taken as this station's to act on", typ)
		}
	}
	data := &wire.Frame{Type: wire.TypeData, Session: 0x1234, Seq: 1,
		Extensions: []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}}
	if st.sess.forMe(data) {
		t.Error("a session frame whose route cannot be read was taken as this station's to act on")
	}
}

// What that cost, at each end of a teardown: the station answered the DISC
// it overheard and then the relay's copy of it, two transmissions for one
// frame, the first keyed while the relay was repeating.
func TestADiscOverheardInTransitIsAnsweredOnce(t *testing.T) {
	ea, eb, _ := newPair()
	st := newStation(t, "W1AW", ea, true)
	putIn(st.sess, StateConnected, "N0CALL", 0x1234, "SM2DIGI")

	disc := func(delivered bool) *wire.Frame {
		return routed(t, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x1234}, "SM2DIGI", delivered)
	}
	hear(t, ea, disc(false))
	hear(t, ea, disc(true))
	// Behind both, a call: its answer marks where the two DISCs' answers end.
	hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x77})

	answers := 0
	deadline := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case raw := <-eb.inbox:
			f, err := wire.Decode(raw)
			if err != nil {
				t.Fatal(err)
			}
			switch f.Type {
			case wire.TypeDiscAck:
				answers++
			case wire.TypeConnAck:
				done = true
			}
		case <-deadline:
			t.Fatal("the call behind the two DISCs was never answered")
		}
	}
	if answers != 1 {
		t.Fatalf("one routed DISC, overheard in transit and then delivered, drew %d DISCACKs; want 1", answers)
	}
}

// And at the calling end: a refusal still in transit ended the call before
// the relay had carried it, so a frame anybody sent with a route not yet
// walked was taken as the called station's answer.
func TestAConnackOverheardInTransitDoesNotEndTheCall(t *testing.T) {
	ea, eb, _ := newPair()
	st := newPatientStation(t, "W1AW", ea, false)
	done := make(chan error, 1)
	go func() { done <- st.sess.Connect("N0CALL", "SM2DIGI") }()
	call := readFrame(t, eb.inbox, wire.TypeConnect)

	answer := func(reason wire.Reason, delivered bool) *wire.Frame {
		return routed(t, &wire.Frame{Type: wire.TypeConnAck, Src: "N0CALL", Dst: "W1AW",
			Session: call.Session, Reason: reason}, "SM2DIGI", delivered)
	}
	hear(t, ea, answer(wire.ReasonBusy, false))
	hear(t, ea, answer(wire.ReasonNormal, true))
	if err := callReturns(t, done, 5*time.Second); err != nil {
		if strings.Contains(err.Error(), "refused") {
			t.Fatalf("a refusal overheard in transit ended the call: %v", err)
		}
		t.Fatal(err)
	}
}
