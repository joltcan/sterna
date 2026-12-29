package tnc

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// Nothing a client wrote before it was displaced acts after it, whatever the
// command, and nothing of it is answered to the client that displaced it.
//
// The displaced reader is held at a known point, inside a command it has
// already begun, so the takeover falls between two of its lines every time
// and not when a race is won. The lines behind that one were in its buffer,
// and used to run: another client's callsign, listening, calls and probes,
// with their OK lines written to the client that had just taken over.
func TestADisplacedClientsBufferedLinesDoNotAct(t *testing.T) {
	sess := newFakeSession()
	sess.listenHold = make(chan struct{})
	logs := &logBuffer{}
	port := startServer(t, sess, nil, func(srv *Server) {
		srv.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	old, or := dialCmd(t, port)
	defer old.Close()
	quiet(t, old, or)
	// One write, so the lines behind the first are in the reader's buffer
	// while the first is held in the link layer.
	lines := []string{"LISTEN ON",
		"MYCALL N0OLD", "DATAGRAM ON", "DATAGRAM 2 aGk= stolen", "PROBERESPOND ON", "PROBEBUDGET 10",
		"CQFRAME N0OLD", "CONNECT N0OLD W1AW", "PROBE W1AW", "ABORT", "DISCONNECT", "NOSUCHVERB",
		"CHAT ON", "LISTEN OFF"}
	if _, err := io.WriteString(old, strings.Join(lines, "\r")+"\r"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return sess.listenWaiting() == 1 }, "the old client's LISTEN ON to reach the link layer")

	next, nr := dialCmd(t, port)
	defer next.Close()
	send(t, next, "VERSION")
	closedByTheServer(t, old, "the displaced client's connection")

	// Let the displaced reader go on.
	close(sess.listenHold)
	waitFor(t, func() bool {
		on, _, _ := sess.snapshot()
		return len(on) > 1 || strings.Contains(logs.String(), "dropped the lines a displaced command client")
	}, "the displaced reader to come to its next line")
	if got := nextLine(t, nr); !strings.HasPrefix(got, "VERSION ") {
		t.Errorf("the client that took over sent VERSION and was written %q", got)
	}
	quiet(t, next, nr)

	on, connects, disconnects := sess.snapshot()
	probes, answering, budgets := sess.probeSnapshot()
	asked, _, sw := sess.datagramCounts()
	sess.mu.Lock()
	calls, aborts := sess.callsigns, sess.aborts
	sess.mu.Unlock()
	if len(on) != 1 || !on[0] {
		t.Errorf("SetListen calls %v; want only the one begun before the takeover", on)
	}
	if len(calls)+len(connects)+disconnects+aborts+len(probes)+len(answering)+len(budgets)+len(sess.cqSnapshot())+asked != 0 {
		t.Errorf("a displaced client's lines reached the link layer: callsigns %v, connects %v, %d disconnects, "+
			"%d aborts, probes %v, answering %v, budgets %v, general calls %v, %d datagrams", calls, connects,
			disconnects, aborts, probes, answering, budgets, sess.cqSnapshot(), asked)
	}
	for _, s := range sw {
		if s {
			t.Errorf("a displaced client's DATAGRAM ON reached the link layer: %v", sw)
		}
	}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	waitFor(t, func() bool { return len(sess.datagrams) == 0 }, "the server to take the datagram off the lane")
	quiet(t, next, nr)
}

// A client that has stopped reading does not hold up the one that displaces
// it. Its command is in the middle of writing an answer nobody takes, with
// cmdWait allowed for each line; the takeover closes its connection, which
// ends that at once.
func TestAStalledClientDoesNotDelayTheNext(t *testing.T) {
	sess := newFakeSession()
	heard := make([]arq.HeardStation, 64)
	for i := range heard {
		heard[i] = arq.HeardStation{Call: strings.Repeat("N", 255)}
	}
	sess.setHeard(heard)
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { srv = s; s.cmdWait = time.Minute })
	old, or := dialCmd(t, port)
	defer old.Close()
	quiet(t, old, or)
	// Never read again: the answers fill the socket and the reader's write
	// blocks. The lines themselves then back up, so they are written from a
	// goroutine that ends when the connection does.
	go func() {
		for {
			if _, err := io.WriteString(old, strings.Repeat("HEARD\r", 100)); err != nil {
				return
			}
		}
	}()
	stuck := func() bool {
		// The reader is in a command and stays there.
		if srv.cmdMu.TryLock() {
			srv.cmdMu.Unlock()
			return false
		}
		return true
	}
	since := time.Now()
	waitLong(t, 30*time.Second, func() bool {
		if !stuck() {
			since = time.Now()
		}
		return time.Since(since) > 300*time.Millisecond
	}, "the old client's command to block on its answer")

	next, err := net.Dial("tcp", old.RemoteAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	send(t, next, "VERSION")
	_ = next.SetReadDeadline(time.Now().Add(5 * time.Second))
	if got := nextLine(t, bufio.NewReader(next)); !strings.HasPrefix(got, "VERSION ") {
		t.Fatalf("the client that took over was written %q", got)
	}
}

// CHAT ON asks for an SN line after every block, for the connection that sent
// it. One still in the link layer when its client is displaced does not turn
// that on for the client that took over.
func TestADisplacedClientsChatDoesNotOutliveIt(t *testing.T) {
	sess := newFakeSession()
	sess.listenHold = make(chan struct{})
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { srv = s })
	old, or := dialCmd(t, port)
	defer old.Close()
	quiet(t, old, or)
	send(t, old, "CHAT ON")
	waitFor(t, func() bool { return sess.listenWaiting() == 1 }, "CHAT ON to reach the link layer")
	next, nr := dialCmd(t, port)
	defer next.Close()
	send(t, next, "VERSION")
	closedByTheServer(t, old, "the displaced client's connection")
	close(sess.listenHold)
	if got := nextLine(t, nr); !strings.HasPrefix(got, "VERSION ") {
		t.Fatalf("got %q", got)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.chat {
		t.Error("the client that took over is sent an SN line for every block; it never sent CHAT ON")
	}
}
