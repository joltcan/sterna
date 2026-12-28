package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The two things a connected station does with nobody asking — identify when
// the interval is up, and give up on a peer it has not heard for three of
// them — are each tested by calling the function. That the run loop calls
// them was held only by two tests on real audio that run when LINK_SOAK is
// set, which no gate sets: with the timer case of Run's select emptied,
// this package's tests passed. A station built that way never identifies on
// its timer and stays connected for ever to a peer that has gone, refusing
// the calls of the one station trying to reach it: the two-hour zombie those
// soak tests were written after.
//
// The run loop looks every thirty seconds, so the look is made frequent
// (timerCheck) and the clocks it reads are set back by hand. The limits
// themselves are not shortened: peerGoneAfter keeps its floor.

// timedStation is a station in a session with N0CALL whose run loop looks at
// its timers every few milliseconds, started after prepare has set its
// clocks.
func timedStation(t *testing.T, prepare func(s *Session)) (*station, *txLog) {
	t.Helper()
	ea, _, _ := newPair()
	tx := &txLog{Transceiver: ea}
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.timerCheck = 5 * time.Millisecond
	putIn(s, StateConnected, "N0CALL", 0x11)
	s.mu.Lock()
	s.lastHeard = time.Now()
	s.mu.Unlock()
	s.markIdentified()
	prepare(s)
	return runStation(t, s), tx
}

// identifications is how many times the station has identified, and as whom.
func identifications(t *testing.T, tx *txLog) int {
	t.Helper()
	n := 0
	for _, f := range tx.sent() {
		if f.Type != wire.TypeID {
			t.Fatalf("a station nobody asked anything of transmitted a %s", f.Type)
		}
		if f.Src != "W1AW" || string(f.Payload) != "W1AW" {
			t.Fatalf("identified from %q as %q", f.Src, f.Payload)
		}
		n++
	}
	return n
}

func TestTheRunLoopIdentifiesWhenTheIntervalIsUp(t *testing.T) {
	st, tx := timedStation(t, func(s *Session) {
		s.mu.Lock()
		s.lastIDAt = time.Now().Add(-s.cfg.IDInterval)
		s.mu.Unlock()
	})
	// No request, no frame: only the timer can produce this.
	deadline := time.Now().Add(20 * time.Second)
	for identifications(t, tx) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a connected station whose identification interval was up had not " +
				"identified after 4000 looks' worth of time: the run loop does not reach maybeIdentify")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := st.sess.State(); got != StateConnected {
		t.Fatalf("state is %v; identifying on the timer is not a reason to leave the session", got)
	}
	// And once is what the interval asks for. The identification just sent
	// restarted it, so the looks that follow find nothing owed. Absence, so
	// the time allowed is many looks and no more can be said of it.
	time.Sleep(100 * time.Millisecond)
	if n := identifications(t, tx); n != 1 {
		t.Fatalf("identified %d times within a fraction of a second of a %v interval running out",
			n, st.sess.cfg.IDInterval)
	}
}

func TestTheRunLoopDropsAPeerItHasNotHeardForThreeIntervals(t *testing.T) {
	st, tx := timedStation(t, func(s *Session) {
		s.mu.Lock()
		s.lastHeard = time.Now().Add(-s.peerGoneAfter())
		s.mu.Unlock()
	})
	ev := st.await(t, EventDisconnected, 20*time.Second)
	if !wire.SameCall(ev.Peer, "N0CALL") {
		t.Fatalf("the host was told the session with %q ended; the peer was N0CALL", ev.Peer)
	}
	if got := st.sess.State(); got == StateConnected {
		t.Fatal("the host was told the session ended and the station is still in it")
	}
	// Nothing had gone out since the station last identified, so nothing is
	// owed as the session is dropped, and a station with no session
	// identifies on no timer: it stays silent however often the loop looks.
	time.Sleep(100 * time.Millisecond)
	if n := identifications(t, tx); n != 0 {
		t.Fatalf("a station that dropped a silent peer, having sent nothing since it "+
			"identified, identified %d more time(s)", n)
	}
}

// The peer heard a moment short of the limit is still there: the look must
// not drop a session for being looked at.
func TestTheRunLoopKeepsAPeerHeardInsideTheLimit(t *testing.T) {
	st, tx := timedStation(t, func(s *Session) {
		s.mu.Lock()
		s.lastHeard = time.Now().Add(-s.peerGoneAfter() + time.Minute)
		s.mu.Unlock()
	})
	time.Sleep(100 * time.Millisecond)
	if got := st.sess.State(); got != StateConnected {
		t.Fatalf("state is %v with the peer heard a minute inside the limit", got)
	}
	if n := identifications(t, tx); n != 0 {
		t.Fatalf("identified %d time(s) with the interval not up", n)
	}
}

// The timer identifies a station in a session and no other. An idle station
// has nothing to identify for, and one that did so at every look would key
// every thirty seconds for as long as it ran: a beacon nobody configured.
// Only a soak test saw this, after a session had been torn down; here the
// function the timer calls is asked directly, with an identification as
// overdue as it can be.
func TestTheTimerIdentifiesOnlyAStationInASession(t *testing.T) {
	for _, c := range []struct {
		state  State
		listen bool
		want   int
	}{
		{StateIdle, false, 0},
		{StateListening, true, 0},
		{StateConnected, true, 1},
	} {
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		tx := &recordingTx{}
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(c.listen)
		if c.state == StateConnected {
			putIn(s, c.state, "N0CALL", 0x11)
		} else {
			putIn(s, c.state, "", 0)
		}
		// Never identified: lastIDAt is the zero time.
		s.maybeIdentify(context.Background())
		if got := tx.countType(wire.TypeID); got != c.want {
			t.Errorf("%v: the timer's look identified %d time(s); want %d", c.state, got, c.want)
		}
		tx.mu.Lock()
		all := len(tx.sent)
		tx.mu.Unlock()
		if all != c.want {
			t.Errorf("%v: the timer's look transmitted %d frame(s); want %d", c.state, all, c.want)
		}
	}
}
