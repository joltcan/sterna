package arq

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A station whose peer restarts must let it back in.
//
// The failure this pins was measured on the session harness and it was
// permanent. One station tore its side down after a send failed, but could not
// transmit the teardown — its own carrier sense was jammed, which is what had
// caused the failure. The far end therefore stayed connected to a station that
// had gone, and dropped every CONNECT it sent afterwards, because those
// carried a new session identifier and only a repeat of the old one was
// answered. The caller burned its retry budget on each attempt and the two
// were locked out of each other for good.
func TestPeerReconnectingUnderANewSessionIsLetBackIn(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newStationWindow(t, "N0CALL", ea, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	waitState(t, answerer.sess, StateConnected)
	first := sessionIDOf(answerer.sess)

	// The caller vanishes and comes back: a fresh session, no teardown the
	// answerer ever heard. This is a restarted station, not a retry.
	caller.cancel()
	revived := newStationWindow(t, "N0CALL", ea, false, 4)
	if err := revived.sess.Connect("W1AW"); err != nil {
		t.Fatalf("a peer that restarted could not get back in: %v", err)
	}
	waitState(t, answerer.sess, StateConnected)

	if second := sessionIDOf(answerer.sess); second == first {
		t.Errorf("the answerer kept session %d instead of adopting the new one", first)
	}
	if peer := answerer.sess.Peer(); peer != "N0CALL" {
		t.Errorf("the answerer is connected to %q, not the station that called", peer)
	}
}

// A third station calling a busy one must be told, not ignored. Silence and
// refusal are indistinguishable to a caller, so it would spend its whole retry
// budget discovering something one frame could have said.
//
// Driven by hand rather than with a third station, because the fake channel
// here is point to point: the answerer is connected by injecting a CONNECT,
// so every reply it makes accumulates where the test can read it.
func TestAThirdStationIsToldTheChannelIsBusy(t *testing.T) {
	ea, eb, _ := newPair()
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	inject := func(src string, session uint32) {
		f := &wire.Frame{
			Type: wire.TypeConnect, Version: wire.Version,
			Src: src, Dst: "W1AW", Session: session,
		}
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		eb.inbox <- raw
	}

	inject("N0CALL", 0x11111111)
	waitState(t, answerer.sess, StateConnected)
	drain(ea.inbox)

	inject("K2XYZ", 0x22222222)
	reply := readFrame(t, ea.inbox, wire.TypeConnAck)
	if reply.Dst != "K2XYZ" {
		t.Errorf("the refusal went to %q, not the station that called", reply.Dst)
	}
	if reply.Reason != wire.ReasonBusy {
		t.Errorf("a busy station answered %v; a caller cannot tell that from silence", reply.Reason)
	}
	if peer := answerer.sess.Peer(); peer != "N0CALL" {
		t.Errorf("the refusal cost the existing session: now connected to %q", peer)
	}
}

func drain(ch chan []byte) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func readFrame(t *testing.T, ch chan []byte, want wire.Type) *wire.Frame {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-ch:
			f, err := wire.Decode(raw)
			if err != nil {
				continue
			}
			if f.Type == want {
				return f
			}
		case <-deadline:
			t.Fatalf("no %v arrived", want)
		}
	}
}

// The backoff before a retransmission is what stops two colliding stations
// retrying in lockstep. It has to be random and it has to be bounded: within
// the quarter of the span this end of the session draws from before that
// attempt (see TestTheTwoEndsOfASessionBackOffApart for which).
func TestRetryBackoffIsRandomAndBounded(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 4 * time.Second
	span := cfg.AckTimeout / 2
	// Bit 1 of the identifier is clear and bit 2 is set, so the station that
	// made the call draws early before its first retransmission and late
	// before its second.
	const session = 0x5EBA0004
	for _, end := range []struct {
		name     string
		attempt  int
		from, to time.Duration
	}{
		{"an attempt it draws early before", 1, 0, span / 4},
		{"an attempt it draws late before", 2, span - span/4, span},
	} {
		t.Run(end.name, func(t *testing.T) {
			ea, _, _ := newPair()
			s, err := New(cfg, ea)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.sessID = session
			s.mu.Unlock()

			seen := map[time.Duration]int{}
			var widest time.Duration
			for i := 0; i < 200; i++ {
				d := s.retryBackoff(end.attempt)
				if d < end.from || d >= end.to {
					t.Fatalf("backoff %v is outside [%v, %v)", d, end.from, end.to)
				}
				seen[d]++
				widest = max(widest, d-end.from)
			}
			if len(seen) < 190 {
				t.Errorf("200 draws produced only %d distinct values: two stations "+
					"backing off together would still collide", len(seen))
			}
			if widest < span/8 {
				t.Errorf("200 draws never went %v into a quarter of %v: the range is not being used",
					span/8, span/4)
			}
		})
	}
}

// The two ends of one session never draw their backoff from the same end of
// the span before the same attempt, and which of them draws late moves from
// one attempt to the next.
//
// One uniform draw for both left them within the 0.7 s a station is deaf to
// the other's key-up (the 500 ms carrier before modulation, then the capture
// latency) more often than not: internal/link TestCollisionAtShippedDefaults,
// 2026-12-27, and docs/RELEASE-NOTES.md for the figures. What keeps them apart
// is the one thing the two ends are certain to differ in, which of them
// answered the call. The late end moves for the sake of two stations that
// have nothing to tell them apart, those of different sessions: see
// retryBackoff.
func TestTheTwoEndsOfASessionBackOffApart(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AckTimeout = 4 * time.Second
	span := cfg.AckTimeout / 2
	end := func(call string, answered bool, id uint32) *Session {
		c := cfg
		c.MyCall = call
		ea, _, _ := newPair()
		s, err := New(c, ea)
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.sessID, s.answered = id, answered
		s.mu.Unlock()
		return s
	}
	for _, id := range []uint32{0, 0xFFFFFFFF, 0xA5A5A5A5, 0x5EBA0001, 0x5EBA0002, 1} {
		caller, answerer := end("N0CALL", false, id), end("W1AW", true, id)
		var callerLate, answererLate int
		for attempt := 1; attempt <= 64; attempt++ {
			c, a := caller.retryBackoff(attempt), answerer.retryBackoff(attempt)
			early, late := min(c, a), max(c, a)
			if early >= span/4 || late < span-span/4 || late >= span {
				t.Fatalf("session %#x, attempt %d: the caller waits %v and the answerer %v; "+
					"want one in the first quarter of %v and the other in the last",
					id, attempt, c, a, span)
			}
			if c > a {
				callerLate++
			} else {
				answererLate++
			}
		}
		// Only an identifier of one kind of bit pins a role to one end.
		if id == 0xA5A5A5A5 && callerLate != answererLate {
			t.Errorf("session %#x: over 64 attempts the caller drew late %d times and the "+
				"answerer %d; the identifier's bits are half ones", id, callerLate, answererLate)
		}
	}
}

// The late quarter starts no sooner than half the span plus the station's own
// lead, so the two ends stay further apart than a station is deaf to the
// other's key-up when the lead is long.
//
// At the shipped 500 ms that is where the last quarter starts anyway. A
// session lengthens its lead by itself for a peer that misses replies, up to
// 2 s, and with the quarters left where they were the first retransmissions
// collided again in 10 of 12 runs at a 1500 ms lead and one session was lost
// (internal/link TestCollisionAtShippedDefaults with LINK_COLLISION_TXDELAY,
// 2026-12-28; docs/RELEASE-NOTES.md).
func TestTheLateQuarterFollowsTheLead(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 4 * time.Second
	span := cfg.AckTimeout / 2
	for _, tc := range []struct {
		lead     time.Duration
		from, to time.Duration
	}{
		{500 * time.Millisecond, span - span/4, span},
		{900 * time.Millisecond, span/2 + 900*time.Millisecond, span/2 + 900*time.Millisecond + span/4},
		{1500 * time.Millisecond, span/2 + 1500*time.Millisecond, span/2 + 1500*time.Millisecond + span/4},
	} {
		ea, _, _ := newPair()
		s, err := New(cfg, newLeadEndpoint(ea, tc.lead))
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.sessID, s.answered = 0, true // the end that draws late, at every attempt
		s.mu.Unlock()
		for i := 0; i < 100; i++ {
			if d := s.retryBackoff(1 + i%8); d < tc.from || d >= tc.to {
				t.Fatalf("with a %v lead the late end waits %v, outside [%v, %v)", tc.lead, d, tc.from, tc.to)
			}
		}
		// The early end does not move: it is the one the other waits for.
		s.mu.Lock()
		s.answered = false
		s.mu.Unlock()
		for i := 0; i < 100; i++ {
			if d := s.retryBackoff(1 + i%8); d >= span/4 {
				t.Fatalf("with a %v lead the early end waits %v, past the first quarter of %v", tc.lead, d, span)
			}
		}
	}
}

// Which end of a session a station is follows from how the session began,
// also when both stations called at once and one of the two calls gave way.
func TestTheStationThatAnswersIsTheOtherEnd(t *testing.T) {
	apart := func(t *testing.T, x, y *Session) {
		t.Helper()
		if x.SessionID() == 0 || x.SessionID() != y.SessionID() {
			t.Fatalf("the two ends are in sessions %#x and %#x", x.SessionID(), y.SessionID())
		}
		for attempt := 1; attempt <= 32; attempt++ {
			if x.backsOffLate(attempt) == y.backsOffLate(attempt) {
				t.Fatalf("attempt %d: both ends of a connected session draw from the same "+
					"end of the backoff span", attempt)
			}
		}
	}
	t.Run("one calls, the other answers", func(t *testing.T) {
		ea, eb, _ := newPair()
		caller := newStation(t, "N0CALL", ea, false)
		answerer := newStation(t, "W1AW", eb, true)
		if err := caller.sess.Connect("W1AW"); err != nil {
			t.Fatal(err)
		}
		answerer.await(t, EventConnected, 2*time.Second)
		apart(t, caller.sess, answerer.sess)
	})
	t.Run("both call at once", func(t *testing.T) {
		ea, eb, _ := newPair()
		a := newStation(t, "N0CALL", ea, true)
		b := newStation(t, "W1AW", eb, true)
		done := make(chan error, 2)
		go func() { done <- a.sess.Connect("W1AW") }()
		go func() { done <- b.sess.Connect("N0CALL") }()
		for i := 0; i < 2; i++ {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the crossed calls never settled")
			}
		}
		waitState(t, a.sess, StateConnected)
		waitState(t, b.sess, StateConnected)
		apart(t, a.sess, b.sess)
	})
	// Which end a station is belongs to the session, not to the station. One
	// that answered a call and then makes one of its own, still marked as the
	// end that answered, draws from the same quarter as the station that
	// answers it at every attempt: the pair that lost 8 of 12 sessions to a
	// single collision when it was measured (docs/RELEASE-NOTES.md).
	t.Run("the one that answered calls next", func(t *testing.T) {
		ea, eb, _ := newPair()
		first := newStation(t, "N0CALL", ea, true)
		second := newStation(t, "W1AW", eb, true)
		if err := first.sess.Connect("W1AW"); err != nil {
			t.Fatal(err)
		}
		second.await(t, EventConnected, 2*time.Second)
		apart(t, first.sess, second.sess)
		if err := first.sess.Disconnect(); err != nil {
			t.Fatal(err)
		}
		waitState(t, first.sess, StateListening)
		waitState(t, second.sess, StateListening)

		if err := second.sess.Connect("N0CALL"); err != nil {
			t.Fatal(err)
		}
		waitState(t, first.sess, StateConnected)
		apart(t, second.sess, first.sess)
	})
}

// waitState blocks until a session reaches a state, or fails the test.
func waitState(t *testing.T, s *Session, want State) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.State() != want {
		if time.Now().After(deadline) {
			t.Fatalf("session stayed in %s, wanted %s", s.State(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sessionIDOf(s *Session) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessID
}

// The inactivity backstop must never fire on a peer that is behaving.
//
// It nearly did. The first version took three IDIntervals literally, but
// beacons cannot come faster than the loop's own check tick however short
// IDInterval is set — so a station configured with a three-second interval
// declared its perfectly healthy peer dead nine seconds in, before the peer
// had been given a chance to speak. The session harness caught it: a test
// waiting to see two beacons watched the session torn down underneath it.
func TestPeerGoneTimeoutNeverUndercutsTheBeaconRate(t *testing.T) {
	for _, idInterval := range []time.Duration{
		time.Second, 3 * time.Second, 30 * time.Second,
		9 * time.Minute, 10 * time.Minute,
	} {
		cfg := DefaultConfig()
		cfg.MyCall = "N0CALL"
		cfg.IDInterval = idInterval
		ea, _, _ := newPair()
		s, err := New(cfg, ea)
		if err != nil {
			t.Fatal(err)
		}
		// New clamps an out-of-range interval, so ask the session what it
		// settled on rather than assuming.
		beaconEvery := s.cfg.IDInterval
		if beaconEvery < idCheckInterval {
			beaconEvery = idCheckInterval
		}
		if got := s.peerGoneAfter(); got < 2*beaconEvery {
			t.Errorf("IDInterval %v beacons every %v but a peer is written off after %v: "+
				"that is fewer than two chances to be heard", idInterval, beaconEvery, got)
		}
	}
}
