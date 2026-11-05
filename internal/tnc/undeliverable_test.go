package tnc

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// Received data with nowhere to go ends the session. The link layer has
// acknowledged it, so the sender believes it delivered; with no data client
// attached it used to be dropped with a warning and the session carried on,
// acknowledging every later frame into nothing too.
func TestDataWithNoClientEndsTheSession(t *testing.T) {
	sess := newFakeSession()
	hold := make(chan struct{})
	defer close(hold)
	sess.mu.Lock()
	sess.discHold = hold
	sess.mu.Unlock()
	sess.setState(arq.StateConnected)
	start(t, sess, false)

	for range 3 {
		sess.emit(arq.Event{Kind: arq.EventData, Data: []byte("into the void")})
	}
	waitFor(t, func() bool { d, _ := sess.counts(); return d == 1 }, "the session to be disconnected")
	time.Sleep(50 * time.Millisecond)
	if d, _ := sess.counts(); d != 1 {
		t.Fatalf("%d disconnects for one undeliverable stream", d)
	}
}

// A client that stops reading gets a stream that ends, never one with a hole
// in it. A failed write used to be logged at Info and the next event written
// straight after it, so the client read on past the gap with no error at all:
// measured, 739683 of 33554443 octets, then the tail marker, on a connection
// still open.
func TestAStalledDataClientGetsAnEndNotASplice(t *testing.T) {
	sess := newFakeSession()
	sess.setState(arq.StateConnected)
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) {
		s.dataWait = 200 * time.Millisecond
		srv = s
	})
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)
	d := dialData(t, port)
	defer d.Close()
	// The socket buffers are left at their defaults. 32 MiB is far more than
	// both hold on any platform this runs on, so the write still fails
	// partway, and what they do hold drains at loopback speed once the
	// connection is closed. A 4 KiB receive buffer, which this used to set,
	// is smaller than one loopback segment on Linux, and there what the
	// server had queued drained so slowly that the read below timed out on
	// every run.
	//
	// The data connection must be registered before the events arrive, or
	// they meet no client at all, which is the other test.
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.dataConn != nil
	}, "the data connection to be registered")

	big := bytes.Repeat([]byte{'a'}, 32<<20)
	sess.emit(arq.Event{Kind: arq.EventData, Data: big})
	sess.emit(arq.Event{Kind: arq.EventData, Data: []byte("TAIL")})
	waitFor(t, func() bool { d, _ := sess.counts(); return d >= 1 }, "the session to be disconnected")

	_ = d.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("the data connection was not closed after the failed write: %v", err)
	}
	if len(got) >= len(big) {
		t.Fatalf("read %d octets; the write was meant to fail partway", len(got))
	}
	if !bytes.Equal(got, big[:len(got)]) {
		t.Fatal("the stream read is not a prefix of what was sent: something was spliced in")
	}
}
