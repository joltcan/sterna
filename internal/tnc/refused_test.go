package tnc

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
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

// Data written with no session up is discarded, and said so once, not once
// per read. Measured before: 16 MiB written to an idle station gave 4098 log
// lines, 364840 octets of log, about 2% of whatever the writer pushed.
func TestDataRefusedWithNoSessionIsLoggedOnce(t *testing.T) {
	sess := newFakeSession()
	sess.mu.Lock()
	sess.sendErr = errors.New("arq: not connected")
	sess.mu.Unlock()
	port, logs := startLogged(t, sess)
	d := dialData(t, port)

	const total = 1 << 20
	if _, err := d.Write(bytes.Repeat([]byte{'x'}, total)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { calls, _ := sess.sendState(); return calls >= total/4096 },
		"every chunk to be offered to the link layer")
	d.Close()
	waitFor(t, func() bool { return strings.Contains(logs.String(), "writes=") },
		"the count of refusals when the connection closed")

	out := logs.String()
	if n := strings.Count(out, "refused and discarded"); n != 2 {
		t.Errorf("%d log lines about refused data, want the first and the total:\n%s", n, out)
	}
	if !strings.Contains(out, fmt.Sprintf("bytes=%d", total)) {
		t.Errorf("the total does not count all %d octets:\n%s", total, out)
	}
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

// A client that repeats a refused command, or anything else that is logged,
// does not fill the log, and neither does one that reconnects to do it.
func TestWhatAClientMakesTheStationLogIsBounded(t *testing.T) {
	const n = 300
	repeat := func(line, answer string) func(t *testing.T, port int) {
		return func(t *testing.T, port int) {
			c, r := dialCmd(t, port)
			defer c.Close()
			for range n {
				send(t, c, line)
				want(t, r, answer)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		monitor bool
		msg     string
		drive   func(t *testing.T, port int)
	}{
		{"MYCALL CQ", false, "refused MYCALL", repeat("MYCALL CQ", "WRONG")},
		{"MYCALL", false, "station callsigns set", repeat("MYCALL N0CALL", "OK")},
		{"LISTEN ON to a monitor", true, "refused LISTEN ON", repeat("LISTEN ON", "WRONG")},
		{"CHAT ON to a monitor", true, "refused CHAT ON", repeat("CHAT ON", "WRONG")},
		{"CONNECT to a monitor", true, "refused CONNECT", repeat("CONNECT N0CALL W1AW", "WRONG")},
		{"CONNECT VIA too many", false, "refused CONNECT VIA", repeat("CONNECT N0CALL W1AW VIA A B C", "WRONG")},
		{"CQFRAME to a monitor", true, "refused CQFRAME", repeat("CQFRAME N0CALL", "WRONG")},
		{"PROBE to a monitor", true, "refused PROBE", repeat("PROBE W1AW", "WRONG")},
		{"PROBERESPOND ON to a monitor", true, "refused PROBERESPOND ON", repeat("PROBERESPOND ON", "WRONG")},
		{"PROBEBUDGET out of range", false, "refused PROBEBUDGET", repeat("PROBEBUDGET 1", "WRONG")},
		{"reconnecting with an unknown verb", false, "unsupported command", func(t *testing.T, port int) {
			c, r := dialCmd(t, port)
			quiet(t, c, r)
			for range n / 3 {
				send(t, c, "TUNE")
				want(t, r, "WRONG")
				c.Close()
				c, r = dialCmd(t, port)
				quiet(t, c, r)
			}
			c.Close()
		}},
		{"HTTP", false, "spoke HTTP", func(t *testing.T, port int) {
			for range n / 3 {
				c, _ := dialCmd(t, port)
				send(t, c, "GET / HTTP/1.1")
				closedByTheServer(t, c, "a connection that spoke HTTP")
				c.Close()
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &logBuffer{}
			port := startServer(t, newFakeSession(), func(cfg *Config) { cfg.Monitor = tc.monitor }, func(srv *Server) {
				srv.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
			})
			tc.drive(t, port)
			got := strings.Count(logs.String(), tc.msg)
			if got == 0 || got > refusedVerbsLogged+1 {
				t.Errorf("%q was logged %d times; want at least once and at most %d", tc.msg, got, refusedVerbsLogged+1)
			}
		})
	}
}

// The store fills again, and the line that goes out then says how many did
// not. Each message has its own.
func TestTheLogBoundFillsAgain(t *testing.T) {
	var b logBound
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	logged := 0
	for range 24 * 60 * 60 { // once a second for a day
		if _, ok := b.take("refused", logBurst, now); ok {
			logged++
		}
		now = now.Add(time.Second)
	}
	if want := logBurst + 24*60; logged < want-2 || logged > want {
		t.Errorf("a command refused every second for a day was logged %d times, want about %d", logged, want)
	}
	if _, ok := b.take("something else", logBurst, now); !ok {
		t.Error("one message's lines were held back for another's")
	}
	now = now.Add(2 * time.Minute)
	if held, ok := b.take("refused", logBurst, now); !ok || held < 50 {
		t.Errorf("after two quiet minutes: logged %v, saying %d were held back", ok, held)
	}
}
