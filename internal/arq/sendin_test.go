package arq

import (
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// SendIn carries data in the session it names and in no other, and the wait
// of a send whose session is replaced ends with that session: at the timers
// here the rest of it would be most of 800 ms, at the shipped ones up to
// 16 s in which the new session is not served.
func TestSendInNamesItsSession(t *testing.T) {
	ea, eb, _ := newPair()
	st, old := answeredBy(t, ea, ea.inbox, eb.inbox)
	st.sess.mu.Lock()
	first := st.sess.sessNo
	st.sess.mu.Unlock()
	if first == 0 {
		t.Fatal("a session numbered 0, which stands for none")
	}
	for _, no := range []uint64{0, first - 1, first + 1} {
		if err := st.sess.SendIn(no, []byte("wrong session")); !errors.Is(err, ErrNotConnected) {
			t.Errorf("a send for session %d with %d up returned %v, want ErrNotConnected", no, first, err)
		}
	}

	sent := make(chan error, 1)
	go func() { sent <- st.sess.SendIn(first, []byte("for W1AW")) }()
	f := nextOf(eb.inbox, 2*time.Second, wire.TypeData)
	if f == nil || string(f.Payload) != "for W1AW" {
		t.Fatalf("the session's own data did not go out: %+v", f)
	}
	// Queued behind that send, and taken up only once the next session is
	// up: refused by the run loop, since the number was right when it was
	// asked.
	queued := make(chan error, 1)
	go func() { queued <- st.sess.request(request{kind: "send", data: []byte("queued"), sess: first}) }()
	const fresh = 0x77770003
	start := time.Now()
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeDisc, Session: old, Src: "W1AW", Dst: "N0CALL"})
	ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: fresh, Src: "K1ABC", Dst: "N0CALL"})
	for name, ch := range map[string]chan error{"carried": sent, "queued": queued} {
		select {
		case err := <-ch:
			if !errors.Is(err, ErrNotConnected) {
				t.Errorf("the %s send returned %v, want ErrNotConnected", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("the %s send had not returned", name)
		}
	}
	t.Logf("both returned %s after the DISC", time.Since(start).Round(time.Millisecond))
	waitUntil(t, "the next session", func() bool { return st.sess.Peer() == "K1ABC" })
	go func() { _ = st.sess.SendIn(first+1, []byte("for K1ABC")) }()
	if f = nextOf(eb.inbox, 2*time.Second, wire.TypeData); f == nil || f.Session != fresh || string(f.Payload) != "for K1ABC" {
		t.Fatalf("the next session's first data is %+v", f)
	}
}
