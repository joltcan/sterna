package arq

import (
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Every callsign a stranger calls under, repeats its call under and hangs up
// under leaves an entry in the lead memory, and nothing bounded it.
func TestTheLeadMemoryIsBounded(t *testing.T) {
	_, eb, _ := newPair()
	radio := newLeadEndpoint(eb, 500*time.Millisecond)
	st := newStation(t, "W1AW", radio, true)
	st.sess.callerAir = newAirBudget(time.Hour, 1) // every call and every repeat of one here is to be answered
	const callers = 80
	for i := 0; i < callers; i++ {
		call, id := fmt.Sprintf("X%dX", i), uint32(0x1000+i)
		injectFrame(t, radio, &wire.Frame{Type: wire.TypeConnect, Src: call, Dst: "W1AW", Session: id})
		waitState(t, st.sess, StateConnected)
		injectFrame(t, radio, &wire.Frame{Type: wire.TypeConnect, Src: call, Dst: "W1AW", Session: id})
		waitLead(t, radio, 700*time.Millisecond, "a repeated call did not lengthen the lead")
		injectFrame(t, radio, &wire.Frame{Type: wire.TypeDisc, Src: call, Dst: "W1AW", Session: id})
		waitState(t, st.sess, StateListening)
	}
	st.sess.mu.Lock()
	got := len(st.sess.leadFor)
	st.sess.mu.Unlock()
	if got > heardCap {
		t.Fatalf("%d callsigns left %d entries in the lead memory; want at most %d", callers, got, heardCap)
	}
}

// Full, the memory forgets the station used longest ago, and being called by
// a station again counts as using what was learned about it.
func TestTheLeadMemoryForgetsTheStationUsedLongestAgo(t *testing.T) {
	var m leadMemory
	name := func(i int) string { return fmt.Sprintf("X%dX", i) }
	for i := 0; i < leadCap; i++ {
		m.learn(name(i), time.Duration(i+1))
	}
	if d := m.recall(name(0)); d != 1 {
		t.Fatalf("the first station's lead is %v, want 1ns", d)
	}
	m.learn("NEW", 999) // takes the place of station 1, the longest unused
	m.learn(name(2), 777)
	for call, want := range map[string]time.Duration{
		name(0): 1, name(1): 0, name(2): 777, name(3): 4, name(leadCap - 1): leadCap, "NEW": 999,
	} {
		if got := m.recall(call); got != want {
			t.Errorf("%s: recalled %v, want %v", call, got, want)
		}
	}
	if len(m) != leadCap {
		t.Errorf("%d entries, want %d", len(m), leadCap)
	}
}
