package tnc

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// A client reads BUFFER 0 as "the far station has acknowledged everything I
// wrote", and a session that ends takes the count to 0 whatever was still
// unacknowledged. So the DISCONNECTED has to be written first, or a chat
// program marks a line delivered that never arrived (docs/TNC.md, "Knowing
// that data arrived").
//
// The case is the one the pump used to decide by chance: a sample of the
// count and the session's last event both due at once. The pump is held on
// a line it cannot write; behind it a sample falls due, and the session
// ends as the link layer ends one, with the count at 0 and the event
// queued; then the pump is let go. Each round is a coin toss for a pump
// that does not look for the event: with that look taken out, the one run
// made failed in round 2.
func TestDisconnectedIsWrittenBeforeTheBufferZeroItCauses(t *testing.T) {
	sess := newFakeSession()
	// The test says when a sample is due. Room for one, as a ticker has.
	sample := make(chan time.Time, 1)
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { s.bufSample = sample; srv = s })
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION") // takes the port over, so lines are written to us

	read := func() string {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("reading from the modem: %v", err)
		}
		return strings.TrimSuffix(line, "\r")
	}
	until := func(want string) {
		t.Helper()
		for read() != want {
		}
	}
	// Nothing is written to a connection until its first command has been
	// handled, so the answer is waited for before any sample is made.
	for !strings.HasPrefix(read(), "VERSION ") {
	}
	for round := 0; round < 40; round++ {
		sess.mu.Lock()
		sess.outbound = 10
		sess.mu.Unlock()
		sample <- time.Now()
		until("BUFFER 10")

		// Hold the pump: it takes the event and then waits for the lock
		// every line is written under.
		srv.wmu.Lock()
		sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "N0PEER", CalledAs: "N0CALL", Inbound: true}
		waitFor(t, func() bool { return len(sess.events) == 0 }, "the pump to take the event")
		// Behind the held pump: a sample due, and the session over.
		sample <- time.Now()
		sess.mu.Lock()
		sess.outbound = 0
		sess.events <- arq.Event{Kind: arq.EventDisconnected, Peer: "N0PEER"}
		sess.mu.Unlock()
		srv.wmu.Unlock()

		for {
			line := read()
			if line == "DISCONNECTED" {
				break
			}
			if line == "BUFFER 0" {
				t.Fatalf("round %d: BUFFER 0 was written before the DISCONNECTED of the session whose end it reports", round)
			}
		}
		// And the 0 is still reported at the next sample, once the event
		// is out. If the sample above was looked at after the event, it
		// has been already, and this one changes nothing.
		sample <- time.Now()
		until("BUFFER 0")
	}
}
