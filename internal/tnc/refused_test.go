package tnc

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// logBuffer collects a server's log lines for a test to read.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startLogged starts a server whose Info-level log the test can read.
func startLogged(t *testing.T, sess Session) (int, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	port := startServer(t, sess, nil, func(srv *Server) {
		srv.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	return port, logs
}

// BW takes a number of hertz the way CQFRAME does: digits only, more than
// zero. strconv.Atoi alone answered OK to BW0, BW-5 and BW+2300, forms
// neither dialect defines, while the CQFRAME parser refused the same tokens
// on purpose.
func TestBandwidthCommandsTakeOnlyAPositiveNumber(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	for _, bad := range []string{"BW0", "BW-5", "BW+2300", "BW 2300", "BW2300HZ", "BW"} {
		send(t, c, bad)
		expect(t, r, "WRONG")
	}
	send(t, c, "BW2300")
	expect(t, r, "OK")
}

// A refused verb is logged where the operator will see it, once. A client
// that fails to initialise on this modem fails on one of these, and the line
// saying which used to be Debug: invisible at the default level, which is
// exactly where the evidence for extending the dialect was needed.
func TestARefusedVerbIsLoggedOncePerClient(t *testing.T) {
	sess := newFakeSession()
	port, logs := startLogged(t, sess)

	c, r := dialCmd(t, port)
	for range 3 {
		send(t, c, "TUNE")
		expect(t, r, "WRONG")
	}
	send(t, c, "BW6000")
	expect(t, r, "WRONG")
	if n := strings.Count(logs.String(), "verb=TUNE"); n != 1 {
		t.Errorf("TUNE was logged %d times at Info, want once:\n%s", n, logs)
	}
	if !strings.Contains(logs.String(), "verb=BW6000") {
		t.Errorf("the refused bandwidth request was not logged at Info:\n%s", logs)
	}
	c.Close()

	// A new client is a new program, perhaps, and gets its own line.
	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	send(t, c2, "TUNE")
	expect(t, r2, "WRONG")
	waitFor(t, func() bool { return strings.Count(logs.String(), "verb=TUNE") == 2 },
		"the second client's refusal to be logged")
}

// The verbs are chosen by whoever is on the socket, so how many get a line of
// their own is bounded.
func TestRefusedVerbLoggingIsBounded(t *testing.T) {
	sess := newFakeSession()
	port, logs := startLogged(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()

	for i := range 3 * refusedVerbsLogged {
		send(t, c, "JUNK"+strings.Repeat("X", i))
		expect(t, r, "WRONG")
	}
	if n := strings.Count(logs.String(), "unsupported command"); n != refusedVerbsLogged {
		t.Errorf("%d refusals logged at Info, want at most %d", n, refusedVerbsLogged)
	}
}
