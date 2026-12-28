package arq

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A far end that answers every poll and confirms nothing is given what a
// silent one is given: the retry budget, with its backoff, and then the
// session is over. Each such reply used to have the group sent again at once
// as a new group, budget and all, so the send never ended and the station
// went on transmitting for as long as it was answered. Anybody can be that far
// end, of a listening station whose host speaks first.
func TestAnswersThatConfirmNothingDoNotKeepAGroupAlive(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply wire.Frame
	}{
		{"an ACK of nothing", wire.Frame{Type: wire.TypeAck}},
		{"a SREJ of everything", wire.Frame{Type: wire.TypeSREJ, Payload: []byte{0xFF}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			caller, peer := callScripted(t, ea, eb, 4, 0)
			polls := 0
			peer.mu.Lock()
			peer.onPoll = func(n int, _, honest *wire.Frame) []*wire.Frame {
				polls = n
				r := c.reply
				r.Version, r.Session = honest.Version, honest.Session
				return []*wire.Frame{&r}
			}
			peer.mu.Unlock()
			if err := sendWithin(t, caller.sess, []byte("one frame of data"), 30*time.Second); err == nil {
				t.Error("Send reported delivery of a frame nothing confirmed")
			}
			// Retries is 4 here, so the budget is four times the first
			// attempt, and one last attempt after it.
			peer.mu.Lock()
			defer peer.mu.Unlock()
			if polls < 2 || polls > caller.sess.cfg.Retries+2 {
				t.Errorf("the frame was sent %d times, want what silence gets: up to %d", polls, caller.sess.cfg.Retries+2)
			}
			if st := caller.sess.State(); st == StateConnected {
				t.Error("the session is still up after its data could not be delivered")
			}
		})
	}
}
