package tnc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// closedByTheServer reads from c until the read fails and requires the
// failure to be the far end closing the connection. A read deadline that
// fires is the opposite finding, a connection left open, and the tests that
// used to accept any error here could not tell the two apart.
func closedByTheServer(t *testing.T, c net.Conn, what string) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, err := io.Copy(io.Discard, c)
	// io.Copy reports the far end's orderly close as nil; a reset is as much
	// a close as that is.
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		t.Fatalf("%s is still open: nothing closed it within 10 s", what)
	}
}

// servedData opens a data connection and returns once the server is serving
// it: the octets it writes have reached the link layer, which happens only
// inside serveData's loop, after the connection has been made the current one.
func servedData(t *testing.T, sess *fakeSession, port int, hello string) net.Conn {
	t.Helper()
	c := dialData(t, port)
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, hello); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		sess.mu.Lock()
		var all []byte
		for _, b := range sess.sent {
			all = append(all, b...)
		}
		sess.mu.Unlock()
		if bytes.Contains(all, []byte(hello)) {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q written to the data port never reached the session", hello)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// eventLines emits the events and returns the lines they produced, in order.
// The end is marked by a general call heard from the air, which travels the
// same queue as the events before it, so what it follows is complete: a
// command's reply could not mark it, because commands are answered from
// another goroutine and overtake notifications.
func eventLines(t *testing.T, sess *fakeSession, r *bufio.Reader, events ...arq.Event) []string {
	t.Helper()
	for _, ev := range events {
		sess.emit(ev)
	}
	sess.emit(arq.Event{Kind: arq.EventCQ, Peer: "END0OF", Bandwidth: bwNarrow})
	var lines []string
	for {
		line := readLine(t, r)
		switch {
		case line == "CQFRAME END0OF "+bwNarrow:
			return lines
		case strings.HasPrefix(line, "BUFFER"):
			// The poll's, not the events'.
		default:
			lines = append(lines, line)
		}
	}
}

// A session that ends is reported as DISCONNECTED. It is the line a client
// ends its own side of the session on, and every DISCONNECTED a test read
// came from the other place that prints one, a CONNECT that failed: with
// this one gone a client stayed on a link that no longer existed, and
// nothing failed.
func TestASessionThatEndsIsReportedAsDisconnected(t *testing.T) {
	sess := newFakeSession()
	port := startWithMyCall(t, sess, "SM0ABC")
	c, r := dialCmd(t, port)
	defer c.Close()
	// Registered before anything is emitted, or the lines have nobody to go to.
	send(t, c, "VERSION")
	readLine(t, r)

	lines := eventLines(t, sess, r,
		arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ", CalledAs: "SM0ABC", Inbound: true},
		arq.Event{Kind: arq.EventDisconnected})
	want := []string{"CONNECTED SM0XYZ SM0ABC " + bwNarrow, "DISCONNECTED"}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("a session that came up and ended was reported as %q, want %q", lines, want)
	}
}

// A call that was announced and never became a session is withdrawn with
// CANCELPENDING alone. TNC.md says so under the client's lifecycle: there was
// no session, so there is no DISCONNECTED to end one, and a client that read
// one would end a session of its own that this call had nothing to do with.
func TestACallThatNeverConnectedIsNotReportedAsDisconnected(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)

	lines := eventLines(t, sess, r,
		arq.Event{Kind: arq.EventPending}, arq.Event{Kind: arq.EventCancelPending})
	if want := []string{"PENDING", "CANCELPENDING"}; fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("a call that never connected was reported as %q, want %q", lines, want)
	}
}

// The data socket goes with the command client. TNC.md: "when the client
// disappears ... the data socket is closed". Left open, the half of a dead
// client that carries payload stayed attached, and whatever still held it
// kept feeding the next session.
func TestTheDataSocketIsClosedWhenTheCommandClientGoes(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "VERSION")
	readLine(t, r)
	data := servedData(t, sess, port, "payload")

	c.Close() // the client vanishes
	closedByTheServer(t, data, "the data socket of a client that has gone")
}

// A new data connection replaces the old one at once: the old is closed and
// received data goes to the new. A client that reconnects its data socket
// without the old one having been seen to die, which is what a crash leaves,
// would otherwise receive nothing while the session's payload went into a
// socket nobody reads.
func TestANewDataConnectionReplacesTheOld(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)

	first := servedData(t, sess, port, "first")
	second := servedData(t, sess, port, "second")

	sess.emit(arq.Event{Kind: arq.EventData, Data: []byte("received")})
	_ = second.SetReadDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, len("received"))
	if _, err := io.ReadFull(second, got); err != nil || string(got) != "received" {
		t.Fatalf("the new data connection read %q, %v; want the session's received data", got, err)
	}
	// And nothing of it went to the old one, which the server has closed.
	_ = first.SetReadDeadline(time.Now().Add(10 * time.Second))
	rest, err := io.ReadAll(first)
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		t.Fatal("the replaced data connection is still open")
	}
	if len(rest) != 0 {
		t.Errorf("the replaced data connection was sent %q", rest)
	}
}
