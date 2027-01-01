package arq

import (
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A refusal identifies the station that refuses, in the same transmission as
// its CONNACK and ahead of it, as the acceptance does, so the transmission
// still ends on the frame the caller is waiting for. It used to go out
// alone, naming nobody: for a station that only ever refuses, a whole run of
// transmissions with no identification in any of them. And the ID goes the
// way the CONNACK goes: back along a routed caller's relay, stamped with the
// same route, so the relay that carries the one carries the other.
func TestARefusalIdentifiesInTheSameKeyupAsItsConnack(t *testing.T) {
	for _, c := range []struct {
		name   string
		listen bool
		set    func(*Session)
		via    string
		want   wire.Reason
	}{
		{"not listening, a direct caller", false, nil, "", wire.ReasonNotAccepting},
		{"busy, a direct caller", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11) }, "", wire.ReasonBusy},
		{"busy, a routed caller", true, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x11) }, "SM2DIGI", wire.ReasonBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			k := newKeyupEndpoint(t, ea)
			w := newStation(t, "W1AW", k, c.listen)
			if c.set != nil {
				c.set(w.sess)
			}
			call := &wire.Frame{Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33}
			if c.via != "" {
				call = routedCall(t, "K9XYZ", "W1AW", 0x33, c.via, true)
			}
			hear(t, ea, call)

			deadline := time.Now().Add(3 * time.Second)
			for len(k.transmissions()) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("the call was never answered")
				}
				time.Sleep(5 * time.Millisecond)
			}
			want := [][]wire.Type{{wire.TypeID, wire.TypeConnAck}}
			if got := k.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("the refusal went out as %v, want %v: one keyup, the CONNACK last", got, want)
			}
			heard := sentSince(eb.inbox)
			if len(heard) != 2 {
				t.Fatalf("the caller heard %d frames, want 2", len(heard))
			}
			id, ack := heard[0], heard[1]
			if string(id.Payload) != "W1AW" {
				t.Errorf("the identification named %q, want W1AW", id.Payload)
			}
			if !wire.SameCall(ack.Dst, "K9XYZ") || ack.Reason != c.want {
				t.Errorf("the CONNACK refused %s with %v, want K9XYZ with %v", ack.Dst, ack.Reason, c.want)
			}
			idPath, idRouted, _ := wire.PathOf(id)
			ackPath, ackRouted, _ := wire.PathOf(ack)
			if idRouted != ackRouted || fmt.Sprint(idPath.Hops) != fmt.Sprint(ackPath.Hops) {
				t.Errorf("the identification went by %v (routed=%v); the CONNACK by %v (routed=%v)",
					idPath.Hops, idRouted, ackPath.Hops, ackRouted)
			}
			// The CONNACK cites the call it refuses and the identification
			// none; neither the session this station is in
			// (TestARefusalCitesTheCallItRefusesAndNothingOfOurs).
			if ack.Session != 0x33 || id.Session != 0 {
				t.Errorf("the CONNACK cites %#x and the identification %#x; want the call's 0x33 and none",
					ack.Session, id.Session)
			}
		})
	}
}
