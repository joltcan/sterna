package tnc

import (
	"testing"

	"github.com/joltcan/sterna/internal/arq"
)

// startForTeardown starts a server configured as W1AW over a link layer with
// a session up whose teardown is held until the returned channel is closed,
// as the link layer is busy for the DISC, the wait for its DISCACK and the
// closing identification.
func startForTeardown(t *testing.T) (*fakeSession, *Server, int, chan struct{}) {
	t.Helper()
	sess := newFakeSession()
	sess.setState(arq.StateConnected)
	hold := make(chan struct{})
	sess.mu.Lock()
	sess.discHold = hold
	sess.mu.Unlock()
	var srv *Server
	port := startServer(t, sess, func(cfg *Config) { cfg.MyCall = "W1AW" }, func(s *Server) { srv = s })
	return sess, srv, port, hold
}

// A client that leaves with a session up leaves its callsign in place until
// the session's teardown has returned. That teardown is the session's DISC
// and closing identification, and the configured callsign used to be put
// back ahead of it, so a session run under the client's callsign ended in the
// name of another station. The same for a client that sent DISCONNECT and
// left before the teardown it asked for was over. Put back afterwards, as it
// is for any client that has gone.
func TestADepartedClientsCallsignLastsThroughItsSessionsTeardown(t *testing.T) {
	for _, disconnected := range []bool{false, true} {
		name := "left mid-session"
		if disconnected {
			name = "left after DISCONNECT"
		}
		t.Run(name, func(t *testing.T) {
			sess, srv, port, hold := startForTeardown(t)
			c, r := dialCmd(t, port)
			send(t, c, "MYCALL SM0ABC")
			expectReply(t, r, "OK")
			if disconnected {
				send(t, c, "DISCONNECT")
				expectReply(t, r, "OK")
				waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "the DISCONNECT to reach the link layer")
				sess.setState(arq.StateDisconnecting)
			}
			c.Close()
			if disconnected {
				// Nothing new reaches the link layer: hostGone found a
				// teardown under way and left the restore to it.
				waitFor(t, func() bool {
					srv.mu.Lock()
					defer srv.mu.Unlock()
					return srv.restoreOwed
				}, "hostGone to leave the restore to the teardown under way")
			} else {
				waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "hostGone to tear the session down")
			}
			if got := sess.callsign(); got != "SM0ABC" {
				t.Fatalf("with the teardown still going out the station is %s; want the session's own SM0ABC", got)
			}

			close(hold)
			waitFor(t, func() bool { return teardownReturned(srv) }, "the teardown to return")
			if got := sess.callsign(); got != "W1AW" {
				t.Fatalf("after the teardown the station is %s; want the configured W1AW back", got)
			}
			if d, _ := sess.counts(); d != 1 {
				t.Errorf("%d Disconnects reached the link layer; want the one teardown", d)
			}
		})
	}
}

// A new client that sets its own callsign while the teardown of the last
// one's session is still going out keeps it: the restore that teardown owed
// was for a station nobody had claimed.
func TestANewClientsCallsignOutlastsTheLastOnesTeardown(t *testing.T) {
	sess, srv, port, hold := startForTeardown(t)
	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SM0ABC")
	expectReply(t, r, "OK")
	c.Close()
	waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "hostGone to tear the session down")

	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	send(t, c2, "MYCALL K1ABC")
	expectReply(t, r2, "OK")
	close(hold)
	waitFor(t, func() bool { return teardownReturned(srv) }, "the teardown to return")
	if got := sess.callsign(); got != "K1ABC" {
		t.Fatalf("the last client's teardown left the station %s; want the new client's K1ABC", got)
	}
}
