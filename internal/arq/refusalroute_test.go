package arq

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// putIn sets what a station is doing when a call arrives: a state, a peer, a
// session and that session's route. By hand, because what matters here is how
// the station answers a CONNECT in each of them, not how it got there.
func putIn(s *Session, st State, peer string, sess uint32, via ...string) {
	s.mu.Lock()
	s.state, s.peer, s.sessID = st, peer, sess
	// As the end that answered, unless it is making the call: a session
	// frame a test then writes by hand, with no mark on it, is the peer's
	// (wire.FlagAnswerer), and one marked would be this station's own.
	s.answered = st != StateConnecting
	s.path = wire.Path{}
	if len(via) > 0 {
		s.path = wire.Path{Hops: via}
	}
	s.mu.Unlock()
}

// routedCall is a CONNECT from src to dst that came by the relay via, which
// has repeated it (delivered), or not yet (in transit).
func routedCall(t *testing.T, src, dst string, sess uint32, via string, delivered bool) *wire.Frame {
	t.Helper()
	f := &wire.Frame{Version: wire.Version, Type: wire.TypeConnect, Src: src, Dst: dst, Session: sess}
	p := wire.Path{Hops: []string{via}, Origin: src}
	if delivered {
		p.Next = 1
	}
	if err := wire.SetPath(f, p); err != nil {
		t.Fatal(err)
	}
	return f
}

// A refusal is for the caller, and a caller that came through a relay hears
// only what comes back through it. Every refusal used to go out stamped with
// the refusing station's own route instead — none when it was idle or in a
// direct session, and its session's or its call's when it had one — so a
// routed caller never heard it and spent its whole retry budget on a station
// that had answered, which is the silence the answering rules exist to
// prevent; and a relay on the refuser's route repeated it the wrong way.
func TestARoutedCallerHearsItsRefusalThroughItsRelay(t *testing.T) {
	for _, c := range []struct {
		name   string
		listen bool
		set    func(*Session)
		want   wire.Reason
	}{
		{"not listening", false, nil, wire.ReasonNotAccepting},
		{"in a direct session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11) }, wire.ReasonBusy},
		{"in a routed session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11, "SM3RLY") }, wire.ReasonBusy},
		{"calling by a route", true, func(s *Session) { putIn(s, StateConnecting, "SM1ABC", 0x22, "SM3RLY") }, wire.ReasonBusy},
		{"closing a routed session", true, func(s *Session) { putIn(s, StateDisconnecting, "N0CALL", 0x11, "SM3RLY") }, wire.ReasonBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			air := &airwaves{}
			kPort, dPort, wPort := air.join("K9XYZ"), air.join("SM2DIGI"), air.join("W1AW")
			air.link("K9XYZ", "SM2DIGI")
			air.link("SM2DIGI", "W1AW")
			caller := newDigiStation(t, "K9XYZ", kPort, false, false)
			_ = newDigiStation(t, "SM2DIGI", dPort, false, true)
			w := newDigiStation(t, "W1AW", wPort, c.listen, false)
			if c.set != nil {
				c.set(w.sess)
			}

			err := caller.sess.Connect("W1AW", "SM2DIGI")
			if err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), c.want.String()) {
				t.Fatalf("the routed call to W1AW, %s, ended with %v; want it refused %s", c.name, err, c.want)
			}
		})
	}
}

// What the refusal carries, whatever the refusing station is in the middle of:
// the caller's own route turned around, or none when the call came direct —
// never the route of the refuser's session or call. And the session field
// §30.4.2 describes: the identifier of the call refused, never the one the
// refuser holds.
//
// A CONNECT whose route cannot be read has no way back to reverse, so it is
// refused direct, and for what it is — a protocol error — whatever else the
// station is doing.
func TestARefusalCarriesTheCallersRouteNotOurs(t *testing.T) {
	type situation struct {
		name   string
		listen bool
		set    func(*Session)
		reason wire.Reason
	}
	situations := []situation{
		{"idle, not listening", false, nil, wire.ReasonNotAccepting},
		{"calling by a route", true, func(s *Session) { putIn(s, StateConnecting, "SM1ABC", 0x1234, "SM2DIGI") }, wire.ReasonBusy},
		{"in a routed session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x1234, "SM2DIGI") }, wire.ReasonBusy},
		{"closing a routed session", true, func(s *Session) { putIn(s, StateDisconnecting, "N0CALL", 0x1234, "SM2DIGI") }, wire.ReasonBusy},
	}
	for _, sit := range situations {
		for _, via := range []string{"", "SM3RLY", "a malformed route"} {
			t.Run(fmt.Sprintf("%s, caller via %q", sit.name, via), func(t *testing.T) {
				ea, eb, _ := newPair()
				w := newStation(t, "W1AW", ea, sit.listen)
				if sit.set != nil {
					sit.set(w.sess)
				}

				call := &wire.Frame{Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33}
				want, wantRoute := sit.reason, []string(nil)
				switch via {
				case "":
				case "a malformed route":
					call.Extensions = []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}
					want = wire.ReasonProtocolError
				default:
					call = routedCall(t, "K9XYZ", "W1AW", 0x33, via, true)
					wantRoute = []string{via}
				}
				hear(t, ea, call)

				refusal := readFrame(t, eb.inbox, wire.TypeConnAck)
				if !wire.SameCall(refusal.Dst, "K9XYZ") || refusal.Reason != want {
					t.Fatalf("answered %v to %s, want %v to K9XYZ", refusal.Reason, refusal.Dst, want)
				}
				p, routed, err := wire.PathOf(refusal)
				if err != nil {
					t.Fatalf("the refusal's route does not decode: %v", err)
				}
				switch {
				case wantRoute == nil && routed:
					t.Errorf("the refusal to a caller that came direct went by the route %v", p.Hops)
				case wantRoute != nil && (!routed || fmt.Sprint(p.Hops) != fmt.Sprint(wantRoute) || p.Next != 0 || p.Origin != "W1AW"):
					t.Errorf("the refusal went by %+v (routed=%v), want back through %v from W1AW", p, routed, wantRoute)
				}
				if refusal.Session != 0x33 {
					t.Errorf("the refusal cited session %#x, want 0x33, the call's own", refusal.Session)
				}
			})
		}
	}
}

// A routed CONNECT can be heard twice by its destination: straight from the
// caller before the relay has repeated it, and again from the relay. Only the
// second is the call — the first is still in transit — and that holds for
// every answer, not only for accepting one. Refusals and re-answers used to
// go out for both copies: twice the airtime, the first keyed straight into
// the relay's repeat, and without the route back.
func TestAStationAnswersARoutedCallOnceItHasArrived(t *testing.T) {
	for _, c := range []struct {
		name   string
		listen bool
		set    func(*Session)
		want   wire.Reason
	}{
		{"not listening", false, nil, wire.ReasonNotAccepting},
		{"in a session", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11) }, wire.ReasonBusy},
		{"calling out", true, func(s *Session) { putIn(s, StateConnecting, "SM0ABC", 0x11) }, wire.ReasonBusy},
		{"closing a session", true, func(s *Session) { putIn(s, StateDisconnecting, "N0CALL", 0x11) }, wire.ReasonBusy},
		{"in the caller's session, its retry", true, func(s *Session) { putIn(s, StateConnected, "K9XYZ", 0x33, "SM2DIGI") }, wire.ReasonNormal},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			w := newStation(t, "W1AW", ea, c.listen)
			if c.set != nil {
				c.set(w.sess)
			}

			hear(t, ea, routedCall(t, "K9XYZ", "W1AW", 0x33, "SM2DIGI", false))
			hear(t, ea, routedCall(t, "K9XYZ", "W1AW", 0x33, "SM2DIGI", true))
			// Something that is certainly answered, heard after both: once its
			// answer is out, anything owed to the two copies is out too.
			hear(t, ea, &wire.Frame{Type: wire.TypeConnect, Src: "SM5END", Dst: "W1AW", Session: 0x55})

			var answers []*wire.Frame
			deadline := time.After(3 * time.Second)
		collect:
			for {
				select {
				case raw := <-eb.inbox:
					f, err := wire.Decode(raw)
					if err != nil || f.Type != wire.TypeConnAck {
						continue
					}
					if wire.SameCall(f.Dst, "SM5END") {
						break collect
					}
					answers = append(answers, f)
				case <-deadline:
					t.Fatal("the marker call was never answered")
				}
			}
			if len(answers) != 1 {
				t.Fatalf("one routed CONNECT, heard in transit and delivered, drew %d answers; want 1", len(answers))
			}
			if a := answers[0]; a.Reason != c.want {
				t.Errorf("it was answered %v, want %v", a.Reason, c.want)
			}
			if p, routed, _ := wire.PathOf(answers[0]); !routed || len(p.Hops) != 1 || p.Hops[0] != "SM2DIGI" || p.Next != 0 {
				t.Errorf("the answer went by %+v (routed=%v), want back through SM2DIGI", p, routed)
			}
		})
	}
}
