package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// waitUntil polls for a condition, or fails the test.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited five seconds for %s", what)
		}
	}
}

// peerHadItsTime makes the question the station has out one its peer has had
// the whole wait to answer.
func peerHadItsTime(s *Session) {
	s.mu.Lock()
	s.peerCall.asked = s.peerCall.asked.Add(-s.cfg.AckTimeout)
	s.mu.Unlock()
}

// peerSilent puts a station where it has asked its peer about a call and the
// peer has not answered: the next CONNECT in the peer's name is taken for a
// peer that has restarted (peerIsBack).
func peerSilent(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ago := time.Now().Add(-s.cfg.AckTimeout)
	s.peerCall = peerCall{id: 0x7E57, since: ago, asked: ago}
}

// restarted brings two stations into a session, takes the calling one away
// without a word, and has a fresh one call again under the same callsign. It
// returns how long that call took.
func restarted(t *testing.T, how func(caller, answerer *endpoint, ch *channel)) (took time.Duration, answerer *station, old uint32) {
	t.Helper()
	ea, eb, ch := newPair()
	caller := newStation(t, "N0CALL", ea, false)
	answerer = newStation(t, "W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	old = answerer.sess.SessionID()
	caller.cancel()
	<-caller.sess.stopped
	// A station stopped this way says goodbye, and the case is one that did
	// not get to: let the goodbye through, and put the answerer back in the
	// session it closed.
	waitState(t, answerer.sess, StateListening)
	drain(ea.inbox)
	putIn(answerer.sess, StateConnected, "N0CALL", old)
	answerer.sess.sessionOpened("N0CALL")
	eventsSoFar(answerer)
	how(ea, eb, ch)
	revived := newStation(t, "n0call", ea, false) // as its operator typed it this time
	began := time.Now()
	if err := revived.sess.Connect("W1AW"); err != nil {
		t.Fatalf("a peer that restarted could not get back in: %v", err)
	}
	took = time.Since(began)
	answerer.await(t, EventDisconnected, time.Second)
	answerer.await(t, EventConnected, time.Second)
	if now := answerer.sess.SessionID(); now == old || now != revived.sess.SessionID() {
		t.Errorf("the answerer is in session %#x and its peer in %#x; the old one was %#x", now, revived.sess.SessionID(), old)
	}
	return took, answerer, old
}

// A peer that restarted gets back in, whatever case its callsign is typed in
// the second time.
func TestARestartedPeerGetsBackIn(t *testing.T) {
	var all time.Duration
	const runs = 10
	for i := 0; i < runs; i++ {
		took, _, _ := restarted(t, func(*endpoint, *endpoint, *channel) {})
		if took < 300*time.Millisecond*3/4 {
			t.Errorf("back in after %s: the session was given up before its peer had time to answer", took)
		}
		all += took
	}
	t.Logf("back in after a mean %s over %d runs; the acknowledgement timeout is 300 ms", (all / runs).Round(time.Millisecond), runs)
}

// A call under the peer's callsign, from a station that has not heard the
// session, does not end it: the peer is asked first, and is still there.
func TestACallInThePeersNameDoesNotEndTheSession(t *testing.T) {
	ea, eb, _ := newPair()
	peer := newStation(t, "N0CALL", ea, false)
	st := newStation(t, "W1AW", eb, true)
	if err := peer.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	st.await(t, EventConnected, 2*time.Second)
	sess := st.sess.SessionID()
	eventsSoFar(st)
	for i := 0; i < 3; i++ {
		call := &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: uint32(0x5000 + i)}
		hear(t, eb, call)
		waitUntil(t, "the peer to deny the call", func() bool {
			st.sess.mu.Lock()
			defer st.sess.mu.Unlock()
			return st.sess.peerCall.id == call.Session && st.sess.peerCall.denied
		})
		// And again, as a caller does after an unanswered wait.
		peerHadItsTime(st.sess)
		hear(t, eb, call)
	}
	// The station acts on frames in order, so data behind the last call says
	// that call has been dealt with; and says the session works.
	if err := peer.sess.Send([]byte("still here")); err != nil {
		t.Fatalf("the session was not usable afterwards: %v", err)
	}
	if got := st.await(t, EventData, 2*time.Second); string(got.Data) != "still here" {
		t.Errorf("received %q", got.Data)
	}
	if s, id := st.sess.State(), st.sess.SessionID(); s != StateConnected || id != sess {
		t.Fatalf("after three calls in its peer's name the station is %s in session %#x; it was in %#x and its peer still is", s, id, sess)
	}
}

// Neither the question nor its answer carries the identifier of the session
// it is about. A poll in the session would have done as a question, and would
// have handed the identifier to whoever sent one CONNECT and listened: the
// leak a refusal had.
func TestAskingThePeerDoesNotTellTheSession(t *testing.T) {
	const sess, call = 0x1234, 0x5000
	asker, peer := newDGRadio(), newDGRadio()
	mk := func(me, other string, tx Transceiver) *Session {
		cfg := DefaultConfig()
		cfg.MyCall = me
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, other, sess, "SM2DIGI")
		s.markIdentified()
		return s
	}
	w, n := mk("W1AW", "N0CALL", asker), mk("N0CALL", "W1AW", peer)
	ctx := context.Background()

	// Came direct, though the session has a route: the question goes to the
	// peer this station knows, by the way it knows.
	w.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeConnect, Src: "n0call", Dst: "W1AW", Session: call}))
	if got := shape(asker.sent()); got != "CONNACK" {
		t.Fatalf("transmitted %q for a call in the peer's name, want the question alone", got)
	}
	q := asker.sent()[0][0].f
	deliver := func(f *wire.Frame) *wire.Frame {
		p, ok, err := wire.PathOf(f)
		if err != nil || !ok || len(p.Hops) != 1 || p.Hops[0] != "SM2DIGI" || p.Delivered() {
			t.Fatalf("%s went by route %+v (%v), want the session's", f.Type, p, err)
		}
		if err := wire.SetPath(f, p.Advance()); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if q.Dst != "N0CALL" || q.Reason != wire.ReasonRetryLater || q.Session != call {
		t.Errorf("the question is %s reason %v session %#x to %s", q.Type, q.Reason, q.Session, q.Dst)
	}
	n.handleIncoming(ctx, encoded(t, deliver(q)))
	if got := shape(peer.sent()); got != "DISC" {
		t.Fatalf("the peer answered %q, want a DISC citing the call", got)
	}
	d := peer.sent()[0][0].f
	if d.Dst != "W1AW" || d.Session != call {
		t.Errorf("the denial is %s session %#x to %s", d.Type, d.Session, d.Dst)
	}
	if n.State() != StateConnected {
		t.Error("the peer left the session over the question")
	}
	w.handleIncoming(ctx, encoded(t, deliver(d)))
	if w.State() != StateConnected || w.SessionID() != sess {
		t.Fatal("the denial, a DISC citing the call, closed the session it was meant to keep")
	}
	// The call repeated is somebody else's, and is told so.
	w.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: call}))
	last := asker.sent()[len(asker.sent())-1]
	if f := last[len(last)-1].f; f.Type != wire.TypeConnAck || f.Reason != wire.ReasonBusy {
		t.Errorf("a denied call repeated drew %s %v, want CONNACK busy", f.Type, f.Reason)
	}
	for _, r := range []*dgRadio{asker, peer} {
		for _, k := range r.sent() {
			for _, x := range k {
				if x.f.Session == sess {
					t.Errorf("a %s sent for a stranger's call cites the session", x.f.Type)
				}
			}
		}
	}
}

// What the station does with the calls that follow the question, by what it
// has heard and how long it has waited.
func TestThePeerIsBackOnlyWhenNothingSaysItIsThere(t *testing.T) {
	const sess, call = 0x1234, 0x5000
	reply := DefaultConfig().AckTimeout
	again := func(id uint32) *wire.Frame {
		return &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: id}
	}
	for _, c := range []struct {
		name     string
		ago      time.Duration // since the question
		between  *wire.Frame
		next     *wire.Frame
		want     string // what the next CONNECT draws
		released bool
	}{
		{"silence for the whole wait", reply, nil, again(call), "ID,CONNACK", true},
		{"silence, and a call under yet another identifier", reply, nil, again(call + 1), "ID,CONNACK", true},
		{"called again before the peer has had time", reply / 2, nil, again(call), "", false},
		{"a frame of the session heard since", reply, &wire.Frame{Type: wire.TypeAck, Session: sess}, again(call), "ID,CONNACK", false},
		{"the peer's callsign heard since, citing no session", reply, &wire.Frame{Type: wire.TypeID, Src: "N0CALL", Payload: []byte("N0CALL")}, again(call), "ID,CONNACK", true},
		{"there, and a new call after that", reply, &wire.Frame{Type: wire.TypeAck, Session: sess}, again(call + 1), "CONNACK", false},
		{"unanswered longer ago than a call lasts", 7 * reply, nil, again(call), "CONNACK", false},
		{"a call that could not be accepted: session 0", reply, nil, again(0), "ID,CONNACK", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := newDGRadio()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			s.SetListen(true)
			putIn(s, StateConnected, "N0CALL", sess)
			s.sessionOpened("N0CALL")
			s.markIdentified()
			ctx := context.Background()
			s.handleIncoming(ctx, encoded(t, again(call)))
			if got := shape(tx.sent()); got != "CONNACK" || s.SessionID() != sess {
				t.Fatalf("the first call drew %q and left session %#x; want the question and the session kept", got, s.SessionID())
			}
			s.mu.Lock()
			s.peerCall.since = s.peerCall.since.Add(-c.ago)
			s.peerCall.asked = s.peerCall.asked.Add(-c.ago)
			s.lastHeard = s.peerCall.since.Add(-time.Second)
			s.mu.Unlock()
			if c.between != nil {
				s.handleIncoming(ctx, encoded(t, c.between))
			}
			s.handleIncoming(ctx, encoded(t, c.next))
			if got := shape(tx.sent()[1:]); got != c.want {
				t.Errorf("the next call drew %q, want %q", got, c.want)
			}
			if released := s.SessionID() != sess; released != c.released {
				t.Errorf("released: %v, want %v", released, c.released)
			}
			if s.State() != StateConnected {
				t.Errorf("the station is %s", s.State())
			}
		})
	}
}

// A question that never went out proves nothing by going unanswered.
func TestAPeerThatCouldNotBeAskedIsNotGivenUp(t *testing.T) {
	for _, c := range []struct {
		name string
		stop func(*Session, *dgRadio)
	}{
		{"the channel never cleared", func(_ *Session, r *dgRadio) { r.refuse = true }},
		{"no airtime for it", func(s *Session, _ *dgRadio) { s.callerAir.left = -time.Hour }},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := newDGRadio()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			s.SetListen(true)
			putIn(s, StateConnected, "N0CALL", 0x1234)
			c.stop(s, tx)
			for i := 0; i < 5; i++ {
				s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x5000}))
				peerHadItsTime(s) // had it been asked
			}
			if s.SessionID() != 0x1234 {
				t.Fatal("the session was released on an unanswered question that was never put")
			}
			if got := shape(tx.sent()); got != "" {
				t.Errorf("transmitted %q", got)
			}
		})
	}
}

// `Retry later` holds a call open: it is not a refusal, the wait starts again
// from it, once, and the call goes on to its next CONNECT.
//
// With a wait of one second: said half a second into it and again half a
// second after that, the next CONNECT comes half a second after the first
// when neither counts, a second after when one does, and a second and a half
// when both do. The bounds are half-way between.
func TestRetryLaterIsNotARefusal(t *testing.T) {
	ea, eb, _ := newPair()
	st := newPatientStation(t, "N0CALL", ea, false)
	done := make(chan error, 1)
	go func() { done <- st.sess.Connect("W1AW") }()
	first := readFrame(t, eb.inbox, wire.TypeConnect)
	later := &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL", Session: first.Session, Reason: wire.ReasonRetryLater}
	time.Sleep(500 * time.Millisecond)
	at := time.Now()
	hear(t, ea, later)
	time.Sleep(500 * time.Millisecond)
	hear(t, ea, later)
	second := readFrame(t, eb.inbox, wire.TypeConnect)
	if gap := time.Since(at); gap < 750*time.Millisecond || gap > 1250*time.Millisecond {
		t.Errorf("the next CONNECT came %s after the first `retry later`; want one wait, 1 s", gap)
	}
	if second.Session != first.Session {
		t.Errorf("the next CONNECT cites %#x, the first %#x: they are one call", second.Session, first.Session)
	}
	hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL", Session: first.Session})
	if err := callReturns(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
}

// A station that has stopped listening since asks its peer all the same. A
// peer that is there keeps its session, and one that is not frees the station
// and is refused, as any caller is.
func TestAStationThatStoppedListeningAsksItsPeerToo(t *testing.T) {
	for _, there := range []bool{true, false} {
		tx := newDGRadio()
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, "N0CALL", 0x1234)
		call := encoded(t, &wire.Frame{Type: wire.TypeConnect, Src: "N0CALL", Dst: "W1AW", Session: 0x5000})
		ctx := context.Background()
		s.handleIncoming(ctx, call)
		if there {
			s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x5000}))
		}
		peerHadItsTime(s)
		s.handleIncoming(ctx, call)
		sent := tx.sent()
		last := sent[len(sent)-1]
		reason := last[len(last)-1].f.Reason
		if there && (s.SessionID() != 0x1234 || reason != wire.ReasonBusy) {
			t.Errorf("the peer was there: session %#x, answered %v", s.SessionID(), reason)
		}
		if !there && (s.State() != StateIdle || reason != wire.ReasonNotAccepting) {
			t.Errorf("the peer was gone: %s, answered %v", s.State(), reason)
		}
	}
}

// The one frame that draws a denial is the peer's question about a call that
// is not the session. A CONNACK with any other reason draws nothing. Nor does
// a question citing the live session, which a stranger that has heard it could
// send: the denial would be a DISC citing that session, and end it from here.
func TestOnlyAQuestionAboutAnotherCallIsDenied(t *testing.T) {
	const sess = 0x1234
	for _, c := range []struct {
		name   string
		id     uint32
		reason wire.Reason
		want   string
	}{
		{"the question", 0x5000, wire.ReasonRetryLater, "DISC"},
		{"citing the session itself", sess, wire.ReasonRetryLater, ""},
		{"citing none", 0, wire.ReasonRetryLater, ""},
		{"an acceptance", 0x5000, wire.ReasonNormal, ""},
		{"a refusal", 0x5000, wire.ReasonBusy, ""},
	} {
		tx := newDGRadio()
		cfg := DefaultConfig()
		cfg.MyCall = "N0CALL"
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, "W1AW", sess)
		s.markIdentified()
		s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL", Session: c.id, Reason: c.reason}))
		if got := shape(tx.sent()); got != c.want {
			t.Errorf("%s: drew %q, want %q", c.name, got, c.want)
		}
	}
}

// A CONNECT answered `retry later` was heard, so the next one goes at the
// same rung; one that drew nothing steps the ladder down as ever.
func TestRetryLaterDoesNotStepTheCallDown(t *testing.T) {
	for _, later := range []bool{true, false} {
		tx := newDGRadio()
		tx.rungs, tx.rung = []string{"BPSK-1/2", "QPSK-1/2"}, 1
		cfg := DefaultConfig()
		cfg.MyCall, cfg.Adapt = "N0CALL", true
		cfg.AckTimeout, cfg.Retries = 200*time.Millisecond, 1
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.connect(context.Background(), "W1AW", nil, context.Background()) }()
		waitUntil(t, "the first CONNECT", func() bool { return len(tx.sent()) == 1 })
		if later {
			k := tx.sent()[0]
			tx.inbox <- encoded(t, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL",
				Session: k[len(k)-1].f.Session, Reason: wire.ReasonRetryLater})
		}
		waitUntil(t, "the second CONNECT", func() bool { return len(tx.sent()) >= 2 })
		want := "BPSK-1/2"
		if later {
			want = "QPSK-1/2"
		}
		if got := tx.sent()[1][0].rung; got != want {
			t.Errorf("retry later %v: the second CONNECT went at %s, want %s", later, got, want)
		}
		if err := callReturns(t, done, 5*time.Second); err == nil {
			t.Error("a call nobody accepted succeeded")
		}
	}
}

// A station denies calls made in its name for as long as it has airtime for
// that, and a stranger that has spent its airtime for refusals, or for the
// calls it takes, has not touched it. How long that is:
// TestEachStoreOfAirtimeIsTheSizeTheDocumentsSay.
func TestDenialsHaveAirtimeOfTheirOwn(t *testing.T) {
	tx := strangersRadio()
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "W1AW", 0x1234)
	s.answerAir.left, s.callerAir.left = -time.Hour, -time.Hour
	s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "N0CALL",
		Session: 0x5000, Reason: wire.ReasonRetryLater}))
	if got := shape(tx.sent()); got != "DISC" {
		t.Errorf("drew %q, want the denial", got)
	}
}
