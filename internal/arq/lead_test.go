package arq

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// leadEndpoint is a test endpoint with a lead-in the session can lengthen,
// clamped the way the radio clamps it. sendDelay stands in for a reply that
// takes its time getting onto the air.
type leadEndpoint struct {
	*endpoint
	mu         sync.Mutex
	base, lead time.Duration
	sendDelay  time.Duration
}

func newLeadEndpoint(ep *endpoint, base time.Duration) *leadEndpoint {
	return &leadEndpoint{endpoint: ep, base: base, lead: base}
}

func (l *leadEndpoint) Send(ctx context.Context, frame []byte) error {
	l.mu.Lock()
	d := l.sendDelay
	l.mu.Unlock()
	time.Sleep(d)
	return l.endpoint.Send(ctx, frame)
}

func (l *leadEndpoint) LeadTime() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lead
}

func (l *leadEndpoint) SetLeadTime(d time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lead = min(max(d, l.base), 2*time.Second)
	return l.lead
}

func injectFrame(t *testing.T, ep *leadEndpoint, f *wire.Frame) {
	t.Helper()
	f.Version = wire.Version
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ep.inbox <- raw
}

// waitLead waits for the lead to reach want, failing with what it did reach.
func waitLead(t *testing.T, ep *leadEndpoint, want time.Duration, why string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for ep.LeadTime() != want {
		if time.Now().After(deadline) {
			t.Fatalf("%s: lead is %v, want %v", why, ep.LeadTime(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// holdLead checks that the lead is still want once the session has had time
// to act on everything injected.
func holdLead(t *testing.T, ep *leadEndpoint, want time.Duration, why string) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if got := ep.LeadTime(); got != want {
		t.Fatalf("%s: lead is %v, want it left at %v", why, got, want)
	}
}

// A caller repeating the very call we answered did not hear the answer, and the
// answer already went out at the calling rung, so the rung was not the reason.
// Each repeat is evidence the caller's radio was still coming back to receive
// when our preamble arrived: the answerer holds carrier one step longer.
func TestARepeatedCallLengthensTheAnswerersLead(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	newStation(t, "W1AW", ep, true)

	call := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x51}
	injectFrame(t, ep, call)
	holdLead(t, ep, 500*time.Millisecond, "one call is no evidence of anything")
	injectFrame(t, ep, call) // the same call again: our answer was not heard
	waitLead(t, ep, 700*time.Millisecond, "after one repeated call")
	injectFrame(t, ep, call)
	waitLead(t, ep, 900*time.Millisecond, "after two repeated calls")
}

// An answer that took most of the caller's wait to get onto the air may have
// arrived after the caller gave up on it, and its repeat is then about
// lateness, not about the caller's receiver. A longer lead would only make the
// next answer later still.
func TestARepeatAfterALateAnswerLeavesTheLeadAlone(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	ep.sendDelay = 200 * time.Millisecond // over half of newStation's 300 ms AckTimeout
	newStation(t, "W1AW", ep, true)

	call := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x52}
	injectFrame(t, ep, call)
	time.Sleep(300 * time.Millisecond)
	injectFrame(t, ep, call)
	injectFrame(t, ep, call)
	time.Sleep(500 * time.Millisecond) // two late re-answers
	holdLead(t, ep, 500*time.Millisecond, "repeats of calls we answered late")
}

// A repeat arriving by a relay may be the relay's copy of a call we also heard
// directly, and a relay's own turnaround is in the loop: neither says anything
// about the caller's receiver.
func TestARoutedRepeatLeavesTheLeadAlone(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	newStation(t, "W1AW", ep, true)

	call := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x53}
	injectFrame(t, ep, call)
	holdLead(t, ep, 500*time.Millisecond, "the direct call")
	routed := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x53}
	if err := wire.SetPath(routed, wire.Path{Origin: "N0CALL", Hops: []string{"RELAY"}, Next: 1}); err != nil {
		t.Fatal(err)
	}
	injectFrame(t, ep, routed)
	injectFrame(t, ep, routed)
	holdLead(t, ep, 500*time.Millisecond, "repeats that came by a relay")
}

// What a peer's radio was learned to need outlives the session, so calling
// again does not rediscover it on the retry budget. Between sessions, and for
// any other station, the lead is the configured one.
func TestTheLeadIsRememberedPerPeerAndRestoredBetweenSessions(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	st := newStation(t, "W1AW", ep, true)

	first := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x61}
	injectFrame(t, ep, first)
	injectFrame(t, ep, first)
	injectFrame(t, ep, first)
	waitLead(t, ep, 900*time.Millisecond, "while learning N0CALL's turnaround")

	injectFrame(t, ep, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x61})
	waitState(t, st.sess, StateListening)
	waitLead(t, ep, 500*time.Millisecond, "after the session ended")

	injectFrame(t, ep, &wire.Frame{Type: wire.TypeConnect, Src: "K2XYZ", Dst: "W1AW", Session: 0x62})
	waitState(t, st.sess, StateConnected)
	holdLead(t, ep, 500*time.Millisecond, "a session with another station; N0CALL's turnaround is not K2XYZ's")
	injectFrame(t, ep, &wire.Frame{Type: wire.TypeDisc, Src: "K2XYZ", Dst: "W1AW", Session: 0x62})
	waitState(t, st.sess, StateListening)

	injectFrame(t, ep, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x63})
	waitLead(t, ep, 900*time.Millisecond, "a new session with N0CALL")
}

// group injects frames first..last as one group, the poll on the last, the
// way sendGroup sends them.
func group(t *testing.T, ep *leadEndpoint, sess uint32, first, last uint16) {
	t.Helper()
	for seq := first; seq <= last; seq++ {
		flags := uint8(wire.FlagHasData)
		if seq == last {
			flags = wire.FlagPoll
		}
		injectFrame(t, ep, &wire.Frame{Type: wire.TypeData, Session: sess, Seq: seq,
			Flags: flags, Payload: []byte("data")})
	}
}

// A lost acknowledgement makes the sender repeat its whole group, which is
// several already-delivered frames but one unheard reply, and it counts as
// one. Two in a row lengthen the lead: one could be a single unlucky frame on a
// floor-rung link, which a longer lead does nothing for.
func TestUnheardAcknowledgementsCountOncePerGroup(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	newStation(t, "W1AW", ep, true)

	const sess = 0x71
	injectFrame(t, ep, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: sess})
	group(t, ep, sess, 1, 4) // delivered and acknowledged
	group(t, ep, sess, 1, 4) // repeated whole: our acknowledgement was not heard
	holdLead(t, ep, 500*time.Millisecond, "one unheard acknowledgement, however many frames it repeated")
	group(t, ep, sess, 1, 4) // and again
	waitLead(t, ep, 700*time.Millisecond, "after two unheard acknowledgements in a row")

	// A fresh group in between says the reply before it was heard.
	group(t, ep, sess, 5, 8)
	group(t, ep, sess, 5, 8)
	group(t, ep, sess, 9, 12)
	group(t, ep, sess, 9, 12)
	holdLead(t, ep, 700*time.Millisecond, "unheard acknowledgements that were not in a row")

	// Repeats of frames that never asked for a reply say nothing about one.
	for range 4 {
		injectFrame(t, ep, &wire.Frame{Type: wire.TypeData, Session: sess, Seq: 10,
			Flags: wire.FlagHasData, Payload: []byte("data")})
	}
	holdLead(t, ep, 700*time.Millisecond, "repeated frames without a poll")
}

// After a long run of heard replies at a lengthened lead, the session tries a
// step shorter, so a lead learned on a bad moment does not cost every later
// keyup. An unheard reply at the shorter lead goes straight back, and waits
// twice as long before trying again; enough heard ones keep it.
func TestALengthenedLeadProbesShorterAndBacksOffWhenItFails(t *testing.T) {
	_, eb, _ := newPair()
	ep := newLeadEndpoint(eb, 500*time.Millisecond)
	newStation(t, "W1AW", ep, true)

	const sess = 0x81
	call := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: sess}
	injectFrame(t, ep, call)
	injectFrame(t, ep, call)
	injectFrame(t, ep, call)
	waitLead(t, ep, 900*time.Millisecond, "learning the caller's turnaround")

	seq := uint16(0)
	fresh := func(n int) {
		for range n {
			seq++
			group(t, ep, sess, seq, seq)
		}
	}
	fresh(leadProbeAfter - 1)
	holdLead(t, ep, 900*time.Millisecond, "one short of the run that earns a probe")
	fresh(1)
	waitLead(t, ep, 700*time.Millisecond, "the probe after a run of heard replies")

	group(t, ep, sess, seq, seq) // unheard at the shorter lead
	waitLead(t, ep, 900*time.Millisecond, "reverting a probe whose first reply went unheard")

	fresh(2*leadProbeAfter - 1)
	holdLead(t, ep, 900*time.Millisecond, "the doubled wait after a failed probe")
	fresh(1)
	waitLead(t, ep, 700*time.Millisecond, "the next probe, after twice the run")
	fresh(leadProbeJudge)
	holdLead(t, ep, 700*time.Millisecond, "a probe whose replies were heard")
}

// rungEndpoint reports rungs the way the radio does, so robustReply can be
// checked against each case it distinguishes.
type rungEndpoint struct {
	*endpoint
	tx, ack, rx int
	ok          bool
}

func (r *rungEndpoint) TxRungIndex() (int, bool)  { return r.tx, r.ok }
func (r *rungEndpoint) AckRungIndex() (int, bool) { return r.ack, r.ok }
func (r *rungEndpoint) RxRungIndex() (int, bool)  { return r.rx, r.ok }

// A lost reply lengthens the lead only where its rung cannot be the reason. At
// a high rung with a rate controller, the rate steps first; with the rate
// pinned, a reply no more fragile than what just arrived from the far station
// was not lost to its rung.
func TestOnlyARobustReplyIsEvidenceOfTurnaround(t *testing.T) {
	ep, _, _ := newPair()
	for _, c := range []struct {
		name        string
		adapt       bool
		tx, ack, rx int
		ok, handsh  bool
		want        bool
	}{
		{"no ladder to report", true, 0, 0, 0, false, false, true},
		{"adapting, ack at the calling rung", true, 5, 1, 5, true, false, true},
		{"adapting, ack at the floor", true, 5, 0, 5, true, false, true},
		{"adapting, ack high: the rate steps first", true, 5, 3, 3, true, false, false},
		{"adapting, answer to a call: sent at the calling rung", true, 5, 5, 5, true, true, true},
		{"pinned, ack no higher than what arrived", false, 4, 4, 4, true, false, true},
		{"pinned, answer at the rung the call came on", false, 4, 4, 4, true, true, true},
		{"pinned, answer above the rung the call came on", false, 4, 2, 2, true, true, false},
	} {
		re := &rungEndpoint{endpoint: ep, tx: c.tx, ack: c.ack, rx: c.rx, ok: c.ok}
		s := &Session{tx: re}
		if c.adapt {
			s.rate = &rater{}
		}
		if got := s.robustReply(!c.handsh); got != c.want {
			t.Errorf("%s: robustReply = %v, want %v", c.name, got, c.want)
		}
	}
}
