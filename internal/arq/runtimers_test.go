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
//
// The clocks are set back by figures written here, not by asking
// peerGoneAfter: a test that back-dates by the function it is testing moves
// with it, and "three intervals" could become two or four unseen.

// goneAfter is three of the default nine-minute identification interval
// (SPEC §30.8: 3 × max(interval, tick)), which is what every station here
// runs with.
const goneAfter = 27 * time.Minute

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
	if s.cfg.IDInterval != 9*time.Minute {
		t.Fatalf("the default identification interval is %v; goneAfter is three of nine minutes", s.cfg.IDInterval)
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
		s.lastHeard = time.Now().Add(-goneAfter)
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
	// identifies only what it has sent: it stays silent however often the
	// loop looks.
	time.Sleep(100 * time.Millisecond)
	if n := identifications(t, tx); n != 0 {
		t.Fatalf("a station that dropped a silent peer, having sent nothing since it "+
			"identified, identified %d more time(s)", n)
	}
}

// The peer heard a moment short of the limit is still there: the look must
// not drop a session for being looked at.
//
// That nothing happened proves nothing unless the loop is known to have
// looked, and on a starved machine no look need land inside any wait chosen
// here. So the identification is made due as well: a look checks the peer
// first and identifies after (Run), and the identification is the mark that
// the look which left the session alone took place.
func TestTheRunLoopKeepsAPeerHeardInsideTheLimit(t *testing.T) {
	st, tx := timedStation(t, func(s *Session) {
		s.mu.Lock()
		s.lastHeard = time.Now().Add(-goneAfter + time.Minute)
		s.lastIDAt = time.Now().Add(-s.cfg.IDInterval)
		s.mu.Unlock()
	})
	deadline := time.Now().Add(20 * time.Second)
	for identifications(t, tx) == 0 {
		if got := st.sess.State(); got != StateConnected {
			t.Fatalf("state is %v with the peer heard a minute inside the limit of %v", got, goneAfter)
		}
		if time.Now().After(deadline) {
			t.Fatal("the run loop never looked: no identification, with one due")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := st.sess.State(); got != StateConnected {
		t.Fatalf("state is %v after a look with the peer heard a minute inside the limit of %v", got, goneAfter)
	}
}

// The limit itself, where the loop's own timing is not in the way: the look
// is called on a station that is not running, with its peer last heard at a
// time written here. Three intervals and not two (a peer that missed one
// beacon to a collision would be written off at the next) and not four; and a
// station that has not yet heard its peer at all is not judged by a clock
// that was never started.
func TestALookDropsAPeerSilentForThreeIntervalsAndNoOther(t *testing.T) {
	for _, c := range []struct {
		name   string
		silent time.Duration // 0: never heard
		want   State
	}{
		{"a minute inside three intervals", goneAfter - time.Minute, StateConnected},
		{"two intervals", 18 * time.Minute, StateConnected},
		{"three intervals", goneAfter, StateIdle},
		{"four intervals", 36 * time.Minute, StateIdle},
		{"never heard", 0, StateConnected},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			tx := &recordingTx{}
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", 0x11)
			s.markIdentified()
			if c.silent != 0 {
				s.mu.Lock()
				s.lastHeard = time.Now().Add(-c.silent)
				s.mu.Unlock()
			} else if !lastHeardOf(s).IsZero() {
				t.Fatal("a station placed in a session has already heard its peer; the row is about one that has not")
			}
			s.dropIfPeerHasGone(context.Background())
			if got := s.State(); got != c.want {
				t.Fatalf("state is %v after a look; want %v", got, c.want)
			}
			var told int
			for _, ev := range drainEvents(s) {
				if ev.Kind == EventDisconnected {
					told++
				}
			}
			if want := map[State]int{StateConnected: 0, StateIdle: 1}[c.want]; told != want {
				t.Fatalf("the host was told %d time(s) that the session ended; want %d", told, want)
			}
		})
	}
}

// And the figure the look compares with, for the two intervals that decide
// it: the default, and one shorter than the loop's own tick, where the tick
// is what beacons actually come at (the floor halfopen_test.go holds as "at
// least two chances").
func TestAPeerIsWrittenOffAfterThreeBeacons(t *testing.T) {
	for _, c := range []struct{ interval, want time.Duration }{
		{9 * time.Minute, 27 * time.Minute},
		{10 * time.Minute, 30 * time.Minute},
		{time.Second, 90 * time.Second},
	} {
		cfg := DefaultConfig()
		cfg.MyCall, cfg.IDInterval = "W1AW", c.interval
		s, err := New(cfg, &recordingTx{})
		if err != nil {
			t.Fatal(err)
		}
		if s.cfg.IDInterval != c.interval {
			t.Fatalf("asked to identify every %v, the station settled on %v", c.interval, s.cfg.IDInterval)
		}
		if got := s.peerGoneAfter(); got != c.want {
			t.Errorf("identifying every %v, a silent peer is written off after %v; want %v",
				c.interval, got, c.want)
		}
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
		// Never identified: lastIDAt is the zero time. Looked at twice: the
		// first look's identification restarts the interval, so the second
		// finds nothing owed. (The run-loop test asserts the same by waiting,
		// which cannot tell "not again" from "not looked again".)
		s.maybeIdentify(context.Background())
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
