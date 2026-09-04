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
// retrying in lockstep. It has to be random and it has to be bounded.
func TestRetryBackoffIsRandomAndBounded(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 4 * time.Second
	ea, _, _ := newPair()
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}

	seen := map[time.Duration]int{}
	var widest time.Duration
	for i := 0; i < 200; i++ {
		d := s.retryBackoff()
		if d < 0 || d >= cfg.AckTimeout/2 {
			t.Fatalf("backoff %v is outside [0, %v)", d, cfg.AckTimeout/2)
		}
		seen[d]++
		if d > widest {
			widest = d
		}
	}
	if len(seen) < 190 {
		t.Errorf("200 draws produced only %d distinct values: two stations "+
			"backing off together would still collide", len(seen))
	}
	if widest < cfg.AckTimeout/4 {
		t.Errorf("200 draws never exceeded %v of a %v span: the range is not being used",
			widest, cfg.AckTimeout/2)
	}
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
