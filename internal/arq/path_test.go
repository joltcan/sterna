package arq

import (
	"strings"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// A call answered by a route has to go home by that route, reversed: the
// caller's path names the hops out, and the answer must name them back.
// Otherwise the CONNACK is addressed to a station no relay will carry it to,
// and the caller times out having been heard perfectly.
func TestReversePathTurnsTheRouteAround(t *testing.T) {
	in := wire.Path{Hops: []string{"D1", "D2"}, Next: 2}
	out := reversePath(in)
	if len(out.Hops) != 2 || out.Hops[0] != "D2" || out.Hops[1] != "D1" {
		t.Fatalf("A->D1->D2->B reversed to %v, want [D2 D1]", out.Hops)
	}
	if out.Next != 0 {
		t.Errorf("the reversed route starts at hop %d; an answer has made no hops yet", out.Next)
	}
	if in.Next != 2 || in.Hops[0] != "D1" {
		t.Error("reversePath modified the route it was given")
	}
	if got := reversePath(wire.Path{}); len(got.Hops) != 0 {
		t.Errorf("a direct call reversed into %v", got.Hops)
	}
}

// Routes that cannot mean what they say are refused before a session id is
// minted, so they fail as a rejected request rather than as a call that goes
// out and is never answered.
func TestConnectRefusesAnImpossibleRoute(t *testing.T) {
	a, _, _ := newPair()
	st := newStation(t, "SM0ABC", a, false)

	for _, tc := range []struct {
		name string
		dst  string
		via  []string
		want string
	}{
		{"a hop that is also the destination", "SM1XYZ", []string{"SM1XYZ"}, "both the destination"},
		{"a hop that is this station", "SM1XYZ", []string{"sm0abc"}, "its own path"},
		{"more hops than the format carries", "SM1XYZ", []string{"A", "B", "C"}, "exceeds"},
		{"the same relay twice", "SM1XYZ", []string{"D1", "d1"}, "twice"},
	} {
		err := st.sess.Connect(tc.dst, tc.via...)
		if err == nil {
			t.Errorf("%s: connect was accepted", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not mention %q", tc.name, err, tc.want)
		}
		if got := st.sess.State(); got != StateIdle {
			t.Errorf("%s: a refused route left the session in %v", tc.name, got)
		}
	}
}

// The property that keeps a relayed call honest: a station must not answer a
// call that has not finished travelling, even when it can hear it perfectly
// and its own callsign is on the envelope.
//
// This harness delivers frames straight across with no relay in between, so a
// routed CONNECT arrives at the destination with its path untraversed — which
// is exactly the case. Answering it would hand the caller a contact by a
// route that was never taken, which is the failure docs/TNC.md refuses a
// flattened VIA to avoid.
func TestAStationDoesNotAnswerACallStillInTransit(t *testing.T) {
	a, b, _ := newPair()
	caller := newStation(t, "SM0ABC", a, false)
	_ = newStation(t, "SM1XYZ", b, true) // listening, and will hear every frame

	err := caller.sess.Connect("SM1XYZ", "SM2DIGI")
	if err == nil {
		t.Fatal("the destination answered a call that had not been relayed to it; " +
			"a contact by a route nobody took is exactly what the path exists to prevent")
	}
	if caller.sess.State() != StateIdle {
		t.Errorf("a failed routed call left the caller in %v", caller.sess.State())
	}
}

// And the control: the same two stations, no route, connect normally. Without
// this the test above would pass on a harness that simply could not connect.
func TestTheSamePairStillConnectsDirectly(t *testing.T) {
	a, b, _ := newPair()
	caller := newStation(t, "SM0ABC", a, false)
	_ = newStation(t, "SM1XYZ", b, true)

	if err := caller.sess.Connect("SM1XYZ"); err != nil {
		t.Fatalf("a direct call between the same stations failed: %v", err)
	}
	if got := caller.sess.State(); got != StateConnected {
		t.Fatalf("state after a direct connect is %v", got)
	}
}
