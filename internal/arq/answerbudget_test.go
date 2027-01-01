package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// strangersRadio is a station's radio with anyradio's keyed times at the
// calling rung: 1.21 s for an identification and a CONNACK between
// six-letter callsigns, 0.84 s for the CONNACK alone.
func strangersRadio() dgTimed {
	return dgTimed{newDGRadio(), 530 * time.Millisecond, 13 * time.Millisecond}
}

func (r dgTimed) keyed() time.Duration {
	var d time.Duration
	for _, k := range r.sent() {
		sizes := make([]int, len(k))
		for i, s := range k {
			sizes[i] = len(s.raw)
		}
		d += r.KeyedTime(sizes)
	}
	return d
}

// callThenHangUp is the i-th frame of a stranger that calls and disconnects
// over and over.
func callThenHangUp(i int) *wire.Frame {
	f := &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i/2), Src: "FAKE", Dst: "W1AW"} //nolint:gosec // a test's small count
	if i%2 == 1 {
		f.Type = wire.TypeDisc
	}
	return f
}

// Every answer a stranger can draw is bounded, whatever draws it and however
// long it is asked for: from a station that has agreed to nothing, and, at a
// higher figure, from one that listens. Each frame here drew a transmission
// of its own, without limit.
func TestAnswersToStrangersAreBounded(t *testing.T) {
	const span = 6 * time.Hour
	routed := func(f *wire.Frame) *wire.Frame {
		if err := wire.SetPath(f, wire.Path{Hops: []string{"RLY1", "RLY2"}, Next: 2, Origin: f.Src}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, c := range []struct {
		name  string
		setUp func(s *Session)
		frame func(i int) *wire.Frame
		// airs is how many stations key for one answer: this one, and the
		// relays the frame names.
		airs time.Duration
		// listens is whether the bound is the one for calls this station
		// takes.
		listens bool
	}{
		{"a call to a station that is not listening", func(*Session) {}, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: fmt.Sprintf("FA%dKE", i), Dst: "W1AW"}
		}, 1, false},
		{"a call to a station in a session", func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x1234) }, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW"}
		}, 1, false},
		{"a call by a route the caller names", func(*Session) {}, func(i int) *wire.Frame {
			return routed(&wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW"})
		}, 3, false},
		{"a call whose route cannot be read", func(*Session) {}, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW",
				Extensions: []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}}
		}, 1, false},
		{"the same call over and over", func(s *Session) { putIn(s, StateConnected, "FAKE", 0x1234) }, func(int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: 0x1234, Src: "FAKE", Dst: "W1AW"}
		}, 1, true},
		{"a disconnect for the session before this one", func(s *Session) { s.lastID = 0x1234 }, func(int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeDisc, Session: 0x1234, Src: "FAKE", Dst: "W1AW"}
		}, 1, false},
		{"a call and its disconnect, one after the other", func(s *Session) { s.SetListen(true) }, func(i int) *wire.Frame {
			return callThenHangUp(i)
		}, 1, true},
		{"the same by a route the caller names", func(s *Session) { s.SetListen(true) }, func(i int) *wire.Frame {
			return routed(callThenHangUp(i))
		}, 3, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := strangersRadio()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			clock := &fakeClock{t: time.Now()}
			s.answerAir.now, s.callerAir.now = clock.now, clock.now
			capacity, refill := answerAirCapacity, time.Duration(answerAirRefill)
			if c.listens {
				capacity, refill = callerAirCapacity, callerAirRefill
			}
			c.setUp(s)
			asked := 0
			for elapsed := time.Duration(0); elapsed < span; elapsed += 2 * time.Second {
				s.handleIncoming(context.Background(), encoded(t, c.frame(asked)))
				asked++
				clock.advance(2 * time.Second)
			}
			keyed, answers := tx.keyed(), len(tx.sent())
			// The store, what it fills by, and the overdraw of one answer.
			most := (capacity+span/refill)/c.airs + 2*time.Second
			t.Logf("asked every 2 s for %s: %d asked, %d answered, keyed %s (bound %s)", span, asked, answers, keyed.Round(time.Second), most)
			if keyed > most {
				t.Errorf("keyed for %s in %s; want at most %s", keyed, span, most)
			}
			if keyed < span/refill/c.airs-2*time.Second {
				t.Errorf("keyed for only %s: a station that has been held back must go on answering at its rate", keyed)
			}
		})
	}
}

// What the bound costs an honest caller: nothing until the store is spent.
// Each of a call's six attempts is answered, should the caller miss the first
// five; and with the store empty the answer comes within the half minute a
// call goes on trying.
func TestACallersEveryAttemptIsAnswered(t *testing.T) {
	tx := strangersRadio()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Now()}
	s.answerAir.now = clock.now
	call := func(sess uint32) bool {
		before := tx.Keyups()
		s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: sess, Src: "N0CALL", Dst: "W1AW"}))
		return tx.Keyups() > before
	}
	for attempt := 1; attempt <= cfg.Retries+1; attempt++ {
		if !call(7) {
			t.Fatalf("attempt %d of a call went unanswered", attempt)
		}
		clock.advance(5 * time.Second)
	}
	for call(8) { // somebody spends the rest
	}
	waited := time.Duration(0)
	for ; !call(9); waited += time.Second {
		clock.advance(time.Second)
	}
	t.Logf("with the store just spent, the next answer came after %s", waited)
	if waited > 30*time.Second {
		t.Errorf("with the store spent a caller waits %s for an answer, longer than a call lasts", waited)
	}
}

// The bound is on answers the station did not agree to give. Listening is
// agreeing: a call is accepted, and a session's disconnect answered, with the
// store empty.
func TestAListeningStationAcceptsWithNoAirtimeLeftForRefusals(t *testing.T) {
	tx := strangersRadio()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	s.answerAir.left = -time.Hour
	s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
	if s.State() != StateConnected {
		t.Fatalf("the call was not accepted: %s", s.State())
	}
	s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
	if got := shape(tx.sent()); got != "ID,CONNACK | ID,DISCACK" {
		t.Fatalf("transmitted %q, want the acceptance and the DISCACK", got)
	}
}

// The figures the documents give (SPEC §30.4.3, §30.4.4, §10.10.4), as
// numbers and not as the constants they are held in: what each store lets out
// at once, asked until it is empty.
func TestEachStoreOfAirtimeIsTheSizeTheDocumentsSay(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		want  time.Duration
		each  time.Duration // the longest one answer can overdraw by
		setUp func(s *Session)
		frame func(i int) *wire.Frame
	}{
		{"refusals", 10 * time.Second, 1500 * time.Millisecond, func(*Session) {}, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(1 + i), Src: "K9EVIL", Dst: "W1AW"}
		}},
		{"calls taken", 10 * time.Minute, 3 * time.Second, func(s *Session) { s.SetListen(true) }, callThenHangUp},
		{"denials", 10 * time.Minute, 1500 * time.Millisecond, func(s *Session) { putIn(s, StateConnected, "N0CALL", 0xABCD1234) }, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnAck, Session: uint32(1 + i), Src: "K9EVIL", Dst: "W1AW", Reason: wire.ReasonRetryLater}
		}},
		{"repeats", 10 * time.Minute, 1500 * time.Millisecond, func(s *Session) { s.cfg.Digipeat = true }, func(int) *wire.Frame {
			f := &wire.Frame{Type: wire.TypeID, Src: "VICTIM", Payload: []byte("VICTIM")}
			if err := wire.SetPath(f, wire.Path{Hops: []string{"W1AW"}, Origin: "VICTIM"}); err != nil {
				t.Fatal(err)
			}
			return f
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := strangersRadio()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			stopped := (&fakeClock{t: time.Now()}).now
			s.answerAir.now, s.callerAir.now, s.denialAir.now, s.relayAir.now = stopped, stopped, stopped, stopped
			s.markIdentified()
			c.setUp(s)
			n := 0
			for idle := 0; idle < 2; n++ {
				if n > 5000 {
					t.Fatalf("%d answers and still answering", n)
				}
				before := tx.Keyups()
				s.handleIncoming(ctx, encoded(t, c.frame(n)))
				if idle++; tx.Keyups() > before {
					idle = 0
				}
			}
			keyed := tx.keyed()
			t.Logf("%d transmissions, keyed %s", tx.Keyups(), keyed.Round(10*time.Millisecond))
			if keyed < c.want || keyed > c.want+c.each {
				t.Errorf("keyed %s at once; the documents say %s", keyed, c.want)
			}
		})
	}
}

// Refusing strangers does not use up what a station has for its own callers.
// With the store for refusals empty, a caller whose CONNACK was lost is
// answered again, and a peer that seems to have called again is asked about.
// Both were on that store, and a stranger could keep it empty with one call
// in ten seconds.
func TestAStrangersCallsDoNotSilenceAStationTowardsItsOwnCallers(t *testing.T) {
	tx := strangersRadio()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	clock := &fakeClock{t: time.Now()}
	s.answerAir.now = clock.now
	draws := func(f *wire.Frame) bool {
		before := tx.Keyups()
		s.handleIncoming(context.Background(), encoded(t, f))
		return tx.Keyups() > before
	}
	call := func(src string, id uint32) *wire.Frame {
		return &wire.Frame{Type: wire.TypeConnect, Session: id, Src: src, Dst: "W1AW"}
	}
	draws(call("N0CALL", 7))
	for i := 0; draws(call("K9EVIL", 8)); i++ {
		if i > 100 {
			t.Fatal("refusals are not bounded")
		}
	}
	for i := 1; i <= 5; i++ {
		if !draws(call("N0CALL", 7)) {
			t.Errorf("repeat %d of a call whose answer was lost was not answered", i)
		}
	}
	if !draws(call("N0CALL", 9)) {
		t.Error("the peer called again under a new session and was not asked about")
	}
}

// A repeat that is not answered is not evidence that the answer went unheard:
// it leaves the lead alone.
func TestARepeatedCallNotAnsweredTeachesNothing(t *testing.T) {
	_, eb, _ := newPair()
	radio := newLeadEndpoint(eb, 500*time.Millisecond)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, radio)
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	call := encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 7, Src: "N0CALL", Dst: "W1AW"})
	s.handleIncoming(context.Background(), call)
	left := s.callerAir.left
	s.callerAir.left = -time.Hour
	s.handleIncoming(context.Background(), call)
	if got := radio.LeadTime(); got != 500*time.Millisecond {
		t.Errorf("the lead is %s after a repeat that drew no answer, want it unchanged", got)
	}
	s.callerAir.left = left
	s.handleIncoming(context.Background(), call)
	if got := radio.LeadTime(); got <= 500*time.Millisecond {
		t.Errorf("the lead is %s after a repeat that was answered: this test shows nothing", got)
	}
}

// With the store for its callers empty a station takes no call and stays
// free; a session already open is ended with a DISCACK all the same, and the
// call it made itself is not held back when the two cross.
func TestAStationOutOfAirtimeForCallersStaysFree(t *testing.T) {
	for _, crossed := range []bool{false, true} {
		tx := strangersRadio()
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(true)
		if crossed {
			putIn(s, StateConnecting, "N0CALL", 5)
		}
		s.callerAir.left = -time.Hour
		ctx := context.Background()
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
		if !crossed {
			if s.State() != StateListening || len(tx.sent()) != 0 {
				t.Errorf("%s after a call there was no airtime for, transmitted %q", s.State(), shape(tx.sent()))
			}
			continue
		}
		s.handleIncoming(ctx, encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: 7, Src: "N0CALL", Dst: "W1AW"}))
		if got := shape(tx.sent()); got != "ID,CONNACK | ID,DISCACK" {
			t.Errorf("transmitted %q for a call that crossed ours and its disconnect", got)
		}
	}
}
