package tnc

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// flakyListener fails its first few Accepts the way a process out of file
// descriptors does, then accepts normally.
type flakyListener struct {
	net.Listener
	mu    sync.Mutex
	fails int
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.fails > 0 {
		l.fails--
		l.mu.Unlock()
		return nil, &net.OpError{Op: "accept", Net: "tcp",
			Err: os.NewSyscallError("accept", syscall.EMFILE)}
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

// A transient Accept error is survived, and said out loud. acceptLoop used to
// return on any error without a word, leaving a station that went on
// identifying on the air with no host interface and nothing in the log.
func TestTheHostInterfaceSurvivesATransientAcceptError(t *testing.T) {
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port
	logs := &logBuffer{}
	srv := New(Config{CommandPort: port}, newFakeSession(),
		slog.New(slog.NewTextHandler(logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.serve(ctx, &flakyListener{Listener: cmdLn, fails: 5}, dataLn) }()

	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	if line := readLine(t, r); !strings.HasPrefix(line, "VERSION ") {
		t.Fatalf("VERSION answered %q", line)
	}
	out := logs.String()
	if strings.Count(out, "could not accept") != 1 || !strings.Contains(out, "failed_accepts=5") {
		t.Errorf("five failed accepts should log once, then once on recovery:\n%s", out)
	}
}

// A listener that has stopped for good ends serve with an error, so the
// station stops instead of running on with nobody able to reach it.
func TestAListenerThatStopsEndsServe(t *testing.T) {
	cmdLn, dataLn := holdPortPair(t)
	cmdLn.Close()
	srv := New(Config{}, newFakeSession(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan error, 1)
	go func() { done <- srv.serve(context.Background(), cmdLn, dataLn) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("serve returned nil for a listener that had stopped")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve went on with its command listener closed")
	}
}

// Stopping the server closes its clients. It used to close only the
// listeners, and the readers stayed parked on their sockets afterwards, so an
// embedding program could not stop it cleanly and hostGone never ran.
func TestStoppingTheServerClosesItsClients(t *testing.T) {
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port
	sess := newFakeSession()
	srv := New(Config{CommandPort: port}, sess, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.serve(ctx, cmdLn, dataLn) }()

	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "LISTEN ON")
	expect(t, r, "OK")
	d := dialData(t, port)
	defer d.Close()
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.dataConn != nil
	}, "the data connection to be registered")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	for name, conn := range map[string]net.Conn{"command": c, "data": d} {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadAll(conn); err != nil {
			t.Errorf("the %s connection was still open after the server stopped: %v", name, err)
		}
	}
	// And the departure was handled as one: listening released.
	waitFor(t, func() bool {
		listens, _, _ := sess.snapshot()
		return len(listens) == 2 && !listens[1]
	}, "hostGone to release listening")
}

// A server that is stopping does not put the operator's callsign back. The
// link layer stops on the same context and ends a session still up with an
// identification and a DISC, under whatever callsign it has at that moment;
// hostGone's restore, run as the client's connection closed, raced it, so
// the session's last transmission could name a station other than the one
// the session had run under. The probe settings stay as they are too, since
// nothing is left to answer under them.
func TestAStoppingServerLeavesTheClientsCallsignInPlace(t *testing.T) {
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port
	sess := newFakeSession()
	srv := New(Config{CommandPort: port, MyCall: "W1AW"}, sess, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.serve(ctx, cmdLn, dataLn) }()

	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")
	send(t, c, "PROBERESPOND ON")
	expect(t, r, "OK")
	send(t, c, "LISTEN ON")
	expect(t, r, "OK")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	waitFor(t, func() bool {
		listens, _, _ := sess.snapshot()
		return len(listens) == 2 && !listens[1]
	}, "hostGone to release listening")
	if got := sess.callsign(); got != "SM0ABC" {
		t.Errorf("the stopping server set the callsign to %q under the link layer's shutdown; "+
			"want the client's SM0ABC left in place", got)
	}
	if _, answering, budgets := sess.probeSnapshot(); len(answering) != 1 || len(budgets) != 0 {
		t.Errorf("the stopping server put probe answering back: %v %v", answering, budgets)
	}
}
