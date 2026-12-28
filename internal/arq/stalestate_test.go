package arq

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// refusingEndpoint is a batch-capable endpoint whose radio refuses any
// transmission carrying one frame type, the way carrier sense gives up on a
// channel that never clears. It records every keyup it is asked for, refused
// or not, with the lead-in it would have keyed at.
type refusingEndpoint struct {
	*endpoint
	refuse     wire.Type
	mu         sync.Mutex
	base, lead time.Duration
	keyups     []refusedKeyup
}

type refusedKeyup struct {
	frames  []*wire.Frame
	lead    time.Duration
	refused bool
}

func newRefusingEndpoint(ep *endpoint, refuse wire.Type) *refusingEndpoint {
	return &refusingEndpoint{endpoint: ep, refuse: refuse, base: 500 * time.Millisecond, lead: 500 * time.Millisecond}
}

func (r *refusingEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	var k refusedKeyup
	for _, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil {
			return err
		}
		k.frames = append(k.frames, f)
		k.refused = k.refused || f.Type == r.refuse
	}
	r.mu.Lock()
	k.lead = r.lead
	r.keyups = append(r.keyups, k)
	r.mu.Unlock()
	if k.refused {
		return errChannelBusy
	}
	for _, raw := range frames {
		if err := r.endpoint.Send(ctx, raw); err != nil {
			return err
		}
	}
	return nil
}

func (r *refusingEndpoint) Send(ctx context.Context, frame []byte) error {
	return r.SendBatch(ctx, [][]byte{frame})
}

func (r *refusingEndpoint) LeadTime() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lead
}

func (r *refusingEndpoint) SetLeadTime(d time.Duration) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lead = min(max(d, r.base), 2*time.Second)
	return r.lead
}

func (r *refusingEndpoint) attempted() []refusedKeyup {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]refusedKeyup(nil), r.keyups...)
}

func typesOf(frames []*wire.Frame) []wire.Type {
	out := make([]wire.Type, len(frames))
	for i, f := range frames {
		out[i] = f.Type
	}
	return out
}

// A call whose first transmission is refused fails at once, and leaves the
// station where it found it: listening, if it was. Every failure in connect()
// used to report idle, so a listening station that failed one outbound call
// told its host it was no longer answering (seen on a probe: state IDLE with
// listen on) while it went on answering calls regardless.
func TestARefusedCallReturnsTheStationToWhereItWas(t *testing.T) {
	for _, c := range []struct {
		name   string
		listen bool
		want   State
	}{
		{"listening", true, StateListening},
		{"not listening", false, StateIdle},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx := newRefusingEndpoint(ea, wire.TypeConnect)
			st := newStation(t, "SM0ABC", tx, c.listen)

			if err := st.sess.Connect("W1AW"); !errors.Is(err, errChannelBusy) {
				t.Fatalf("a call the radio refused returned %v, want the refusal", err)
			}
			got := tx.attempted()
			if len(got) != 1 {
				t.Fatalf("the call attempted %d keyups after its first was refused, want 1 and no retry", len(got))
			}
			if k := keyupString(typesOf(got[0].frames)); k != keyupString([]wire.Type{wire.TypeID, wire.TypeConnect}) {
				t.Errorf("the refused keyup was %s, want the ID and the CONNECT", k)
			}
			if s := st.sess.State(); s != c.want {
				t.Errorf("after the refused call the station is %s, want %s", s, c.want)
			}
			if id := st.sess.SessionID(); id != 0 {
				t.Errorf("the refused call left session %#x behind", id)
			}
		})
	}
}

// An answer the radio refuses opens no session, so the station is left as the
// CONNECT found it: nothing the call proposed — its session, the callsign it
// used for us, its route — may stay adopted. Kept, the route stamped every
// later frame sent outside a session, and a relay repeated them.
func TestARefusedAnswerLeavesTheStationAsItWas(t *testing.T) {
	for _, c := range []struct {
		name string
		via  []string
	}{
		{"direct", nil},                 // ID and CONNACK in one keyup, refused
		{"routed", []string{"SM2DIGI"}}, // the CONNACK in a keyup of its own, refused
	} {
		t.Run(c.name, func(t *testing.T) {
			_, eb, _ := newPair()
			tx := newRefusingEndpoint(eb, wire.TypeConnAck)
			st := newStation(t, "W1AW", tx, true, "W1AW-5")

			call := &wire.Frame{Version: wire.Version, Type: wire.TypeConnect,
				Src: "SM0ABC", Dst: "W1AW-5", Session: 0x5a}
			if len(c.via) > 0 {
				if err := wire.SetPath(call, wire.Path{Hops: c.via, Next: len(c.via), Origin: "SM0ABC"}); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := call.Encode()
			if err != nil {
				t.Fatal(err)
			}
			eb.inbox <- raw
			st.await(t, EventPending, 2*time.Second)
			st.await(t, EventCancelPending, 2*time.Second)

			got := tx.attempted()
			if len(got) != 1 || !got[0].refused {
				t.Fatalf("the answer made %d keyups; want the one refused", len(got))
			}
			if c.via == nil {
				if k := keyupString(typesOf(got[0].frames)); k != keyupString([]wire.Type{wire.TypeID, wire.TypeConnAck}) {
					t.Errorf("the refused keyup was %s, want the ID and the CONNACK", k)
				}
			}
			if s := st.sess.State(); s != StateListening {
				t.Errorf("after the refused answer the station is %s, want listening", s)
			}
			if id := st.sess.SessionID(); id != 0 {
				t.Errorf("the refused answer left the caller's session %#x adopted", id)
			}
			if as := st.sess.CalledAs(); as != "W1AW" {
				t.Errorf("the refused answer left the station called as %s", as)
			}
			if r := st.sess.route(); r != nil {
				t.Errorf("the refused answer left the caller's route %v adopted", r)
			}
		})
	}
}

// The case that made the adopted session harmful rather than untidy: two
// stations call each other, this one loses the tiebreak and answers, and its
// answer is refused. Its own call is still in flight, so its remaining
// CONNECTs must cite its own session — not the one it adopted from the peer's
// call — and go at the lead the call began with, not the configured one.
func TestARefusedAnswerToACrossedCallLeavesOurCallIntact(t *testing.T) {
	_, ez, _ := newPair() // nobody hears us: the call runs its whole budget
	tx := newRefusingEndpoint(ez, wire.TypeConnAck)
	z := newStation(t, "TESTZ", tx, false) // TESTA < TESTZ: A's call wins
	const learned = 900 * time.Millisecond
	z.sess.mu.Lock()
	z.sess.leadFor = leadMemory{{peer: "TESTA", lead: learned}} // learned on an earlier session
	z.sess.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- z.sess.Connect("TESTA") }()

	deadline := time.Now().Add(2 * time.Second)
	for len(tx.attempted()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the call never transmitted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	first := tx.attempted()[0]
	if first.refused || len(first.frames) != 2 || first.frames[1].Type != wire.TypeConnect {
		t.Fatalf("the call's first keyup was %v, want the ID and CONNECT sent", typesOf(first.frames))
	}
	ours := first.frames[1].Session

	theirs := &wire.Frame{Version: wire.Version, Type: wire.TypeConnect,
		Src: "TESTA", Dst: "TESTZ", Session: 0x77}
	raw, err := theirs.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ez.inbox <- raw
	z.await(t, EventCancelPending, 2*time.Second)

	if s := z.sess.State(); s != StateConnecting {
		t.Errorf("after the refused answer the station is %s; its own call is still in flight", s)
	}
	if id := z.sess.SessionID(); id != ours {
		t.Errorf("after the refused answer the session is %#x, want our call's own %#x", id, ours)
	}
	// And it is still the end that called, which decides the end of the
	// backoff span it draws from once the call is answered (retryBackoff):
	// left as the end that answered, it and the station that answers its
	// call would draw alike at every attempt.
	for attempt := 1; attempt <= 32; attempt++ {
		if late, want := z.sess.backsOffLate(attempt), ours>>(attempt%32)&1 == 1; late != want {
			t.Fatalf("after the refused answer the station backs off late=%v before retransmission %d "+
				"of session %#x, which is not what the station that called does", late, attempt, ours)
		}
	}

	if err := <-done; err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	var answered bool
	var retries int
	for _, k := range tx.attempted()[1:] {
		if k.refused {
			answered = true
			continue
		}
		if !answered {
			continue // retries before the crossing call arrived
		}
		retries++
		for _, f := range k.frames {
			if f.Type == wire.TypeConnect && f.Session != ours {
				t.Errorf("a CONNECT after the refused answer cited session %#x, want our own %#x", f.Session, ours)
			}
		}
		if k.lead != learned {
			t.Errorf("a CONNECT after the refused answer keyed at a %v lead, want the call's %v", k.lead, learned)
		}
	}
	if !answered || retries == 0 {
		t.Fatalf("answered=%v with %d retries after it; the test saw nothing to judge", answered, retries)
	}
}

// txLog records every frame a station puts on the air.
type txLog struct {
	Transceiver
	mu     sync.Mutex
	frames []*wire.Frame
}

func (l *txLog) Send(ctx context.Context, frame []byte) error {
	if f, err := wire.Decode(frame); err == nil {
		l.mu.Lock()
		l.frames = append(l.frames, f)
		l.mu.Unlock()
	}
	return l.Transceiver.Send(ctx, frame)
}

func (l *txLog) sent() []*wire.Frame {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*wire.Frame(nil), l.frames...)
}

// identifyOutsideASession makes the station's next transmission owe its
// identification, and sends one the way a probe does: outside any session.
func identifyOutsideASession(t *testing.T, s *Session) {
	t.Helper()
	s.mu.Lock()
	s.lastIDAt = time.Time{}
	s.mu.Unlock()
	s.probeWait, s.probeDeadline = 60*time.Millisecond, time.Second
	_, _ = s.Probe("SM3QRS") // nobody there; the identification is the point
}

// assertIDsCarryNoRoute checks the identifications among frames: at least one,
// and none stamped with a session or a route.
func assertIDsCarryNoRoute(t *testing.T, frames []*wire.Frame) {
	t.Helper()
	var ids int
	for _, f := range frames {
		if f.Type != wire.TypeID {
			continue
		}
		ids++
		if p, routed, _ := wire.PathOf(f); routed {
			t.Errorf("an identification outside any session carried the route %v; its relay would repeat it", p.Hops)
		}
		if f.Session != 0 {
			t.Errorf("an identification outside any session cited session %#x", f.Session)
		}
	}
	if ids == 0 {
		t.Fatal("no identification went out; the test saw nothing to judge")
	}
}

// The route ends with the session. Kept, an identification sent later outside
// any session — here a probe's — went out stamped with it, and the old route's
// relay repeated a frame that belonged to no conversation it was carrying.
func TestAnIDAfterARoutedSessionCarriesNoRoute(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("SM0ABC"), air.join("SM2DIGI"), air.join("SM1XYZ")
	air.link("SM0ABC", "SM2DIGI")
	air.link("SM2DIGI", "SM1XYZ")
	tx := &txLog{Transceiver: aPort}
	caller := newDigiStation(t, "SM0ABC", tx, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, true)
	_ = newDigiStation(t, "SM1XYZ", bPort, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("the routed call failed: %v", err)
	}
	if err := caller.sess.Disconnect(); err != nil {
		t.Fatal(err)
	}
	var routed bool
	for _, f := range tx.sent() {
		if _, ok, _ := wire.PathOf(f); ok {
			routed = true
		}
	}
	if !routed {
		t.Fatal("nothing in the session carried a route; the test would pass for the wrong reason")
	}
	mark := len(tx.sent())

	identifyOutsideASession(t, caller.sess)
	assertIDsCarryNoRoute(t, tx.sent()[mark:])
}

// The same for a routed call that never opened: its route goes with it.
func TestAnIDAfterAFailedRoutedCallCarriesNoRoute(t *testing.T) {
	ea, _, _ := newPair() // no relay, so the call is never answered
	tx := &txLog{Transceiver: ea}
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err == nil {
		t.Fatal("a routed call with no relay on the air succeeded")
	}
	mark := len(tx.sent())

	identifyOutsideASession(t, caller.sess)
	assertIDsCarryNoRoute(t, tx.sent()[mark:])
}

// Clearing the route when a session ends must not strand the answer to a late
// teardown. A peer that missed our DISCACK sends its DISC again, and on a
// routed session it hears us only through the relay, so the repeated DISCACK
// has to go home by the route the closed session ran over.
func TestALateTeardownIsAnsweredAlongTheClosedSessionsRoute(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("SM0ABC"), air.join("SM2DIGI"), air.join("SM1XYZ")
	air.link("SM0ABC", "SM2DIGI")
	air.link("SM2DIGI", "SM1XYZ")
	caller := newDigiStation(t, "SM0ABC", aPort, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, true)
	tx := &txLog{Transceiver: bPort}
	answerer := newDigiStation(t, "SM1XYZ", tx, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("the routed call failed: %v", err)
	}
	closed := caller.sess.SessionID()
	if err := caller.sess.Disconnect(); err != nil {
		t.Fatal(err)
	}
	waitState(t, answerer.sess, StateListening)
	mark := len(tx.sent())

	disc := &wire.Frame{Version: wire.Version, Type: wire.TypeDisc,
		Session: closed, Src: "SM0ABC", Dst: "SM1XYZ"}
	if err := wire.SetPath(disc, wire.Path{Hops: []string{"SM2DIGI"}, Next: 1, Origin: "SM0ABC"}); err != nil {
		t.Fatal(err)
	}
	raw, err := disc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	bPort.inbox <- raw

	deadline := time.Now().Add(2 * time.Second)
	for {
		sent := tx.sent()[mark:]
		for i, f := range sent {
			if f.Type != wire.TypeDiscAck {
				continue
			}
			p, routed, err := wire.PathOf(f)
			if err != nil || !routed || len(p.Hops) != 1 || !wire.SameCall(p.Hops[0], "SM2DIGI") || p.Next != 0 {
				t.Fatalf("the late teardown was answered with route %+v (routed=%v, err=%v); "+
					"want the closed session's route back through SM2DIGI", p, routed, err)
			}
			// The identification that goes ahead of it takes the same route,
			// or the peer that hears this station only through the relay
			// gets the DISCACK and not the callsign.
			if i == 0 || sent[i-1].Type != wire.TypeID {
				t.Fatalf("the repeated DISCACK went out with no identification ahead of it: %v", typesOfFrames(sent))
			}
			p, routed, err = wire.PathOf(sent[i-1])
			if err != nil || !routed || len(p.Hops) != 1 || !wire.SameCall(p.Hops[0], "SM2DIGI") || p.Next != 0 {
				t.Fatalf("the repeat's identification went with route %+v (routed=%v, err=%v); "+
					"want the closed session's route back through SM2DIGI", p, routed, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a repeated DISC for the session just closed drew no DISCACK")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// typesOfFrames lists the types of decoded frames, for a failure message.
func typesOfFrames(frames []*wire.Frame) []wire.Type {
	out := make([]wire.Type, len(frames))
	for i, f := range frames {
		out[i] = f.Type
	}
	return out
}
