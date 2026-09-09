package arq

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A station must not treat its own transmission as another station's.
//
// It hears itself because the capture path delivers audio recorded while keyed
// after the transmitter has unkeyed, and whatever the interface leaks from
// transmit into receive is in that audio. internal/radio discards frames it
// can recognise as its own by byte equality, but that is one layer down and
// cannot be the whole answer: these three paths are reached by frames that
// DO carry a Src, which is exactly the attribution a session frame lacks.
func TestAStationDoesNotMistakeItselfForAnotherStation(t *testing.T) {
	t.Run("it refuses to call itself", func(t *testing.T) {
		ea, _, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)
		s.mu.Lock()
		s.cfg.Aliases = []string{"SK0RMS"}
		s.mu.Unlock()

		// Reachable, not theoretical: a station that hears its own CONNECT
		// answers it, reaches StateConnected against itself, and Send then
		// reports success having handed the payload to its own application.
		for _, dst := range []string{"N0CALL", "n0call", "SK0RMS"} {
			err := s.Connect(dst)
			if err == nil {
				t.Errorf("Connect(%q) was allowed: a station cannot call itself", dst)
				continue
			}
			if !strings.Contains(err.Error(), dst) {
				t.Errorf("Connect(%q) failed with %q, which does not name the destination", dst, err)
			}
		}
	})

	t.Run("its own traffic does not hold a dead session open", func(t *testing.T) {
		ea, _, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)
		s.mu.Lock()
		s.state, s.peer, s.sessID = StateConnected, "W1AW", 42
		s.lastHeard = time.Now().Add(-time.Hour)
		was := s.lastHeard
		s.mu.Unlock()

		// Our own identification cites our own session, because every frame we
		// send does. Without the rule it satisfies heard()'s session test and
		// the peer-gone backstop never fires again.
		s.heard(&wire.Frame{Type: wire.TypeID, Src: "N0CALL", Session: 42})
		s.mu.Lock()
		unchanged := s.lastHeard.Equal(was)
		s.mu.Unlock()
		if !unchanged {
			t.Error("hearing our own identification refreshed the liveness backstop: " +
				"a station whose peer has gone off the air would hold the session open forever")
		}

		s.heard(&wire.Frame{Type: wire.TypeID, Src: "W1AW", Session: 42})
		s.mu.Lock()
		moved := !s.lastHeard.Equal(was)
		s.mu.Unlock()
		if !moved {
			t.Error("the peer's identification did not refresh the backstop, so the rule is too broad")
		}
	})

	t.Run("its own general call is not a general call to it", func(t *testing.T) {
		ea, _, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)
		s.SetListen(true)

		if s.forMe(&wire.Frame{Type: wire.TypeCQ, Src: "N0CALL", Dst: "CQ"}) {
			t.Error("our own CQ, heard back through our own receiver, was accepted as somebody's general call")
		}
		if !s.forMe(&wire.Frame{Type: wire.TypeCQ, Src: "W1AW", Dst: "CQ"}) {
			t.Error("a stranger's CQ was refused, so the rule is too broad and discovery is dead")
		}
	})

	// The guard. Rule (c) lives in forMe's broadcast branch and must stay
	// there: the same test applied to addressed frames refuses a CONNECT, and
	// a station has to answer or refuse every CONNECT addressed to it rather
	// than go silent. Two stations disagreeing about who owns a callsign is an
	// ordinary alias misconfiguration, not an attack, and the blanket form
	// kills the call without a word in the log.
	t.Run("a CONNECT bearing our own callsign is still answered", func(t *testing.T) {
		ea, eb, _ := newPair()
		s := newSessionPiggyback(t, "N0CALL", ea)
		s.SetListen(true)
		s.mu.Lock()
		s.cfg.Aliases = []string{"SK0RMS"}
		s.mu.Unlock()

		f := &wire.Frame{Type: wire.TypeConnect, Src: "SK0RMS", Dst: "N0CALL", Session: 7}
		if !s.forMe(f) {
			t.Fatal("a CONNECT addressed to us was refused because the caller claimed a " +
				"callsign we also answer to. An alias collision is a misconfiguration " +
				"between two stations, and going silent is the one response the protocol " +
				"does not allow")
		}
		s.dispatch(context.Background(), f)
		if got := len(transmitted(eb)); got == 0 {
			t.Error("the CONNECT drew no reply at all")
		}
	})
}

// A routed session frame naming us as its origin is our own transmission come
// back off the relay, and forMe must refuse it directly — not rely on a
// sequence-number coincidence downstream in accept(). Tested at forMe because
// that is where the guard lives and where an end-to-end test is confounded: an
// origin's own first DATA (seq 0) collides with its rxSeq (0) and accept()
// drops it as a duplicate regardless, which would hide a missing guard.
func TestForMeRefusesOurOwnRelayedSessionFrame(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "SM0ABC", ea)
	s.mu.Lock()
	s.state, s.peer, s.sessID = StateConnected, "SM1XYZ", 0x99
	s.mu.Unlock()

	mk := func(origin string, delivered bool) *wire.Frame {
		f := &wire.Frame{Type: wire.TypeData, Session: 0x99, Seq: 5}
		next := 0
		if delivered {
			next = 1
		}
		if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Next: next, Origin: origin}); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// Our own frame, relayed onward and delivered back within our earshot.
	if s.forMe(mk("SM0ABC", true)) {
		t.Error("forMe accepted a routed DATA frame that names us as its origin: that is our " +
			"own transmission off the relay, and acting on it files our payload into our own " +
			"receive stream")
	}
	// The peer's frame over the same route, delivered, is ours to act on.
	if !s.forMe(mk("SM1XYZ", true)) {
		t.Error("forMe refused a delivered routed DATA frame from the peer")
	}
	// A frame still in transit (not yet relayed the whole way) is not ours to
	// act on yet, mirroring the CONNECT handler's in-transit refusal.
	if s.forMe(mk("SM1XYZ", false)) {
		t.Error("forMe accepted a routed DATA frame still in transit; only the relay should " +
			"act on it until it is delivered")
	}
}

// A routed session must leave room in every frame for its path, or a chunk
// sized to the payload ceiling plus the path overflows the frame and the send
// fails mid-session. chunkLimit reserves exactly the encoded path.
func TestChunkLimitReservesTheRoutedPath(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "SM0ABC", ea)

	direct := s.chunkLimit()
	if direct != s.cfg.MaxPayload {
		t.Fatalf("a direct session's chunk limit is %d, want the full MaxPayload %d", direct, s.cfg.MaxPayload)
	}

	s.mu.Lock()
	s.path = wire.Path{Hops: []string{"SM2DIGI"}, Next: 0}
	s.mu.Unlock()

	over := s.routedPathOverhead()
	if over <= 0 {
		t.Fatal("a routed session reported no path overhead")
	}
	if got := s.chunkLimit(); got != direct-over {
		t.Errorf("a routed session's chunk limit is %d, want %d (%d less the %d-octet path); "+
			"without the reservation a full-ceiling chunk plus the path overflows the frame",
			got, direct-over, direct, over)
	}
}

// A CONNECT with no source callsign names no one to answer. Accepting it would
// open a session whose CONNACK is addressed to nobody and attribute the
// conversation to no station; it is dropped instead. Closes App B Q25.
func TestAConnectWithNoSourceIsIgnored(t *testing.T) {
	ea, eb, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	s.SetListen(true)

	s.dispatch(context.Background(), &wire.Frame{Type: wire.TypeConnect, Dst: "N0CALL", Session: 9})
	if got := len(transmitted(eb)); got != 0 {
		t.Errorf("a source-less CONNECT drew %d frame(s); it must be ignored, since its "+
			"CONNACK would be addressed to nobody", got)
	}
	if s.State() == StateConnected {
		t.Error("a source-less CONNECT opened a session")
	}

	// A well-formed CONNECT is still answered, so the guard is not too broad.
	s.dispatch(context.Background(), &wire.Frame{Type: wire.TypeConnect, Src: "W1AW", Dst: "N0CALL", Session: 9})
	if got := len(transmitted(eb)); got == 0 {
		t.Error("a well-formed CONNECT drew no CONNACK")
	}
}
