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

// Every answer a stranger can draw from a station that has agreed to nothing
// is bounded, whatever draws it and however long it is asked for. Each frame
// here drew a transmission of its own, without limit.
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
	}{
		{"a call to a station that is not listening", func(*Session) {}, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: fmt.Sprintf("FA%dKE", i), Dst: "W1AW"}
		}, 1},
		{"a call to a station in a session", func(s *Session) { putIn(s, StateConnected, "N0CALL", 0x1234) }, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW"}
		}, 1},
		{"a call by a route the caller names", func(*Session) {}, func(i int) *wire.Frame {
			return routed(&wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW"})
		}, 3},
		{"a call whose route cannot be read", func(*Session) {}, func(i int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: uint32(100 + i), Src: "FAKE", Dst: "W1AW",
				Extensions: []wire.TLV{{Type: wire.ExtPath, Value: []byte{0}}}}
		}, 1},
		{"the same call over and over", func(s *Session) { putIn(s, StateConnected, "FAKE", 0x1234) }, func(int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeConnect, Session: 0x1234, Src: "FAKE", Dst: "W1AW"}
		}, 1},
		{"a disconnect for the session before this one", func(s *Session) { s.lastID = 0x1234 }, func(int) *wire.Frame {
			return &wire.Frame{Type: wire.TypeDisc, Session: 0x1234, Src: "FAKE", Dst: "W1AW"}
		}, 1},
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
			s.answerAir.now = clock.now
			c.setUp(s)
			asked := 0
			for elapsed := time.Duration(0); elapsed < span; elapsed += 2 * time.Second {
				s.handleIncoming(context.Background(), encoded(t, c.frame(asked)))
				asked++
				clock.advance(2 * time.Second)
			}
			keyed, answers := tx.keyed(), len(tx.sent())
			// The store, what it fills by, and the overdraw of one answer.
			most := (answerAirCapacity+span/answerAirRefill)/c.airs + 2*time.Second
			t.Logf("asked every 2 s for %s: %d asked, %d answered, keyed %s (bound %s)", span, asked, answers, keyed.Round(time.Second), most)
			if keyed > most {
				t.Errorf("keyed for %s in %s; want at most %s", keyed, span, most)
			}
			if keyed < span/answerAirRefill/c.airs-2*time.Second {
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
