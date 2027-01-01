package arq

import (
	"testing"
	"time"
)

// leadWatcher is a transceiver that looks at the session each time its lead
// is set, which a session ending does on its way out.
type leadWatcher struct {
	*endpoint
	look func()
}

func (w *leadWatcher) LeadTime() time.Duration { return 0 }
func (w *leadWatcher) SetLeadTime(time.Duration) time.Duration {
	w.look()
	return 0
}

// The host interface reports Outbound to its client as BUFFER, and a client
// reads BUFFER 0 as "everything I wrote was acknowledged". A session that
// ends sets the count to 0 with data still unacknowledged, so from the
// moment it reads 0 for that reason the event that says the session ended
// has to be there to be found: the host interface holds the 0 back while an
// event is waiting. The event used to be emitted after the lock was let go
// and after the lead was restored, and the look below is made from exactly
// there.
func TestASessionsEndIsQueuedBeforeItsCountReadsZero(t *testing.T) {
	ea, _, _ := newPair()
	w := &leadWatcher{endpoint: ea}
	s := newSessionPiggyback(t, "N0CALL", w)
	looked, bare := 0, 0
	w.look = func() {
		looked++
		if s.Outbound() == 0 && len(s.Events()) == 0 {
			bare++
		}
	}
	s.mu.Lock()
	s.state, s.peer, s.sessID, s.outbound = StateConnected, "W1AW", 1, 18
	s.mu.Unlock()

	s.finishSession("W1AW")

	if looked == 0 {
		t.Fatal("ending the session never set the lead, so nothing was looked at")
	}
	if bare > 0 {
		t.Errorf("the count read 0 with no event queued to say the session had ended")
	}
	select {
	case ev := <-s.Events():
		if ev.Kind != EventDisconnected || ev.Peer != "W1AW" {
			t.Errorf("the event was %+v, want the end of the session with W1AW", ev)
		}
	default:
		t.Error("no event at all for a session that ended")
	}
}
