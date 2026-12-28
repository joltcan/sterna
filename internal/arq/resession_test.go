package arq

import (
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Data handed over in one session is never transmitted in another.
//
// A send that is waiting to retransmit dispatches what it hears, and what it
// hears can end the session and begin a new one before the wait is over. The
// station is then connected, and the retransmission, which is encoded again
// at each attempt for its acknowledgement, went out under the new session's
// identifier with the old session's sequence number and payload. A fresh
// session expects frame 1, so the far host was handed the old data as the
// first data of the new session. Both ways a session can be replaced inside
// one wait are here: the same station calling again under a new identifier,
// and the peer disconnecting with another station's call right behind it.
func TestDataOfOneSessionIsNeverSentInAnother(t *testing.T) {
	const fresh = 0x77770002
	for _, c := range []struct {
		name string
		// replaced puts the frames that replace the session in the station's
		// receiver, and names the station it is connected to afterwards.
		replaced func(t *testing.T, near, far chan []byte, old uint32) string
	}{
		{"the peer calls again under a new identifier", func(t *testing.T, near, far chan []byte, _ uint32) string {
			// As a restarted station calls: once, and again when it has been
			// told to and has waited (peerIsBack). What went out up to the
			// answer went out in a session that was still up.
			call := encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: fresh, Src: "W1AW", Dst: "N0CALL"})
			near <- call
			if q := nextOf(far, time.Second, wire.TypeConnAck); q == nil || q.Reason != wire.ReasonRetryLater {
				t.Fatalf("the first call drew %+v, want `retry later`", q)
			}
			time.Sleep(800 * time.Millisecond) // the acknowledgement timeout
			near <- call
			if a := nextOf(far, time.Second, wire.TypeConnAck); a == nil || a.Reason != wire.ReasonNormal {
				t.Fatalf("the second call drew %+v, want it accepted", a)
			}
			return "W1AW"
		}},
		{"the peer disconnects and another station calls", func(t *testing.T, near, _ chan []byte, old uint32) string {
			near <- encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: old, Src: "W1AW", Dst: "N0CALL"})
			near <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: fresh, Src: "K1ABC", Dst: "N0CALL"})
			return "K1ABC"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			st, old := answeredBy(t, ea, ea.inbox, eb.inbox)

			sent := make(chan error, 1)
			go func() { sent <- st.sess.Send([]byte("data of the OLD session")) }()
			first := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
			if first == nil {
				t.Fatal("no data")
			}
			if first.Session != old {
				t.Fatalf("the first attempt went out in session %#x, want %#x", first.Session, old)
			}
			// Inside the wait for the acknowledgement, which is 800 ms.
			time.Sleep(200 * time.Millisecond)
			peer := c.replaced(t, ea.inbox, eb.inbox, old)

			// The send ends refused, as data with no session is, and well
			// before its retry budget would have.
			select {
			case err := <-sent:
				if !errors.Is(err, ErrNotConnected) {
					t.Errorf("the send returned %v, want ErrNotConnected", err)
				}
			case <-time.After(3 * time.Second):
				t.Error("the send was still going three seconds after its session was replaced")
			}
			// Nothing of it goes out again, under either identifier.
			for {
				f := nextOf(eb.inbox, 1500*time.Millisecond, wire.TypeData)
				if f == nil {
					break
				}
				t.Errorf("data went out after the session was replaced: session %#x seq %d payload %q",
					f.Session, f.Seq, f.Payload)
				if f.Session == fresh {
					t.Errorf("and it claims the new session: the far host is handed, as that session's "+
						"frame %d, data sent in session %#x", f.Seq, old)
					break
				}
			}
			// And the session that replaced it is not closed for the old
			// one's failure.
			if got := st.sess.State(); got != StateConnected {
				t.Fatalf("the new session did not survive the old session's send: state %v", got)
			}
			if got := st.sess.Peer(); got != peer {
				t.Errorf("connected to %q, want %q", got, peer)
			}
			if got := st.sess.SessionID(); got != fresh {
				t.Errorf("in session %#x, want %#x", got, fresh)
			}
			go func() { _ = st.sess.Send([]byte("data of the NEW session")) }()
			f := nextOf(eb.inbox, 3*time.Second, wire.TypeData)
			if f == nil {
				t.Fatal("a send in the new session produced no data")
			}
			if f.Session != fresh || f.Seq != 1 || string(f.Payload) != "data of the NEW session" {
				t.Errorf("the new session's first data is session %#x seq %d payload %q; "+
					"want session %#x seq 1 and the new payload", f.Session, f.Seq, f.Payload, uint32(fresh))
			}
		})
	}
}
