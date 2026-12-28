package tnc

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

// browserPost is what a web page's fetch() to the command port puts on the
// wire: a text/plain POST, which a page can send without reading the reply,
// where the browser lets public pages reach local addresses, and whose body
// is CR-separated commands. Nothing about it needs the reply to be readable.
func browserPost(body string) string {
	return "POST / HTTP/1.1\r\n" +
		"Host: 127.0.0.1:8300\r\n" +
		"User-Agent: Mozilla/5.0\r\n" +
		"Content-Type: text/plain;charset=UTF-8\r\n" +
		"Origin: https://example.org\r\n" +
		fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body)) +
		body
}

// A web page must not be able to drive the station. The dialect's tolerance
// - CR or LF ends a command, anything unknown answers WRONG and the
// connection carries on - turned a blind POST body into commands obeyed: a
// call under any callsign, and unattended probe answering switched on, under
// the operator's licence. And it must not be able to push the working client
// off either, which displacement at accept time let it do.
func TestABrowserRequestIsNotObeyed(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)

	client, cr := dialCmd(t, port)
	defer client.Close()
	send(t, client, "VERSION")
	readLine(t, cr)

	page, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if _, err := io.WriteString(page, browserPost("x\rMYCALL N0EVIL\rPROBERESPOND ON\rCONNECT N0EVIL W1AW\r")); err != nil {
		t.Fatal(err)
	}
	// The server closes it, having answered nothing.
	_ = page.SetReadDeadline(time.Now().Add(3 * time.Second))
	if got, err := io.ReadAll(page); err != nil {
		t.Fatalf("the HTTP connection was not closed: %v", err)
	} else if len(got) != 0 {
		t.Errorf("the HTTP connection was answered %q; it must be closed unanswered", got)
	}

	sess.mu.Lock()
	callsigns := append([]string(nil), sess.callsigns...)
	sess.mu.Unlock()
	_, connects, _ := sess.snapshot()
	_, answering, _ := sess.probeSnapshot()
	if len(callsigns) != 0 || len(connects) != 0 || len(answering) != 0 {
		t.Errorf("a browser request reached the link layer: callsigns=%v connects=%v answering=%v",
			callsigns, connects, answering)
	}

	// The working client is still the client: not displaced, still served,
	// and listening was not released on its behalf.
	send(t, client, "VERSION")
	if line := readLine(t, cr); !strings.HasPrefix(line, "VERSION ") {
		t.Fatalf("the attached client was answered %q after the browser request", line)
	}
	if listens, _, _ := sess.snapshot(); len(listens) != 0 {
		t.Errorf("listening changed (%v): the browser request displaced the client", listens)
	}
}

// Both shapes an HTTP request shows the command port, and nothing the dialect
// sends that could be mistaken for one.
func TestHTTPShapedLines(t *testing.T) {
	for _, tc := range []struct {
		line string
		http bool
	}{
		{"POST / HTTP/1.1", true},
		{"GET /status?x=1 HTTP/1.0", true},
		{"PRI * HTTP/2.0", true},
		{"Host: 127.0.0.1:8300", true},
		{"host:localhost", true},
		{"MYCALL N0CALL N0CALL-1", false},
		{"CONNECT N0CALL W1AW VIA N0DIGI", false},
		{"VERSION", false},
		{"HOSTNAME", false},
		{"HTTP/1.1", false},
	} {
		if got := httpShaped(tc.line); got != tc.http {
			t.Errorf("httpShaped(%q) = %v, want %v", tc.line, got, tc.http)
		}
	}
}

// A connection that goes away without saying anything - a port scan, a
// health check, nc -z - is not a client, and must not displace the one that
// is. It used to: displacement happened at accept, and the newcomer's own
// departure then released everything the working client held.
func TestASilentConnectionDisplacesNobody(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	client, cr := dialCmd(t, port)
	defer client.Close()
	send(t, client, "LISTEN ON")
	expect(t, cr, "OK")

	probe, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	time.Sleep(200 * time.Millisecond)

	send(t, client, "VERSION")
	if line := readLine(t, cr); !strings.HasPrefix(line, "VERSION ") {
		t.Fatalf("the client was answered %q after a connection that said nothing", line)
	}
	if listens, _, _ := sess.snapshot(); len(listens) != 1 || !listens[0] {
		t.Errorf("SetListen calls = %v: a silent connection released the client's listening", listens)
	}
}

// One command line is bounded. Unbounded, a single connection could make the
// station allocate until it ran out of memory: measured, 64 MiB with no line
// end was read as one line, with 375 MiB allocated along the way.
func TestAnOverlongCommandLineEndsTheConnection(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	// A long but legitimate line first: a MYCALL with two hundred maximal
	// aliases still fits.
	alias := strings.Repeat("A", 255)
	long := "MYCALL N0CALL" + strings.Repeat(" "+alias, 200)
	if len(long) >= maxCommandLine {
		t.Fatalf("the legitimate line is %d octets, not under the %d limit", len(long), maxCommandLine)
	}
	send(t, c, long)
	expect(t, r, "OK")

	// Then one past the limit, which is never terminated at all.
	go func() { _, _ = io.WriteString(c, strings.Repeat("X", maxCommandLine+1)) }()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, err := r.ReadString('\r'); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the connection stayed open after a line past the limit")
			}
			break // closed, as it should be
		}
	}
	sess.mu.Lock()
	n := len(sess.callsigns)
	sess.mu.Unlock()
	if n != 201 {
		t.Errorf("the legitimate MYCALL registered %d callsigns, want 201", n)
	}
}

// The limit is 64 KiB to the octet: a line of exactly that much is a
// command, and one octet more is refused before it is stored. The test above
// crosses the limit by a wide margin on both sides, so a limit that had
// moved by one was not seen.
func TestTheCommandLineLimitIsExact(t *testing.T) {
	if maxCommandLine != 64<<10 {
		t.Fatalf("the command line limit is %d octets; TNC.md says 64 KiB", maxCommandLine)
	}
	full := strings.Repeat("X", maxCommandLine)
	line, err := readCommandLine(bufio.NewReader(strings.NewReader(full + "\r")))
	if err != nil || line != full {
		t.Errorf("a line of exactly the limit: %d octets read, %v; want all of it", len(line), err)
	}
	_, err = readCommandLine(bufio.NewReader(strings.NewReader(full + "X\r")))
	if !errors.Is(err, errLineTooLong) {
		t.Errorf("a line one octet past the limit: %v, want it refused as too long", err)
	}
}

// clientHello is the first message of a real TLS client, Go's own, asking
// for example.org: what https://127.0.0.1:8300 puts on the wire. Recorded
// here because this module imports no cipher package, tests included
// (internal/ext).
const clientHello = "16030100ca010000c60303b23188c6d1b3483669aa53cad7295d2dd2c72503f7a6a6f324f52fb1cc693eb220cebcdc38" +
	"c4ff68cd2713f3bd6b3c3231442e57ecb5c289e5210942018c0bae7e0002c02f0100007b00000010000e00000b657861" +
	"6d706c652e6f7267000b00020100ff010001000017000000120000000500050100000000000a000400020017000d001a" +
	"00180804040308070805080604010501060105030603020102030032001a001808040403080708050806040105010601" +
	"0503060302010203002b0003020303"

// Nothing that is not a client takes the port, and nothing behind it is
// obeyed: the client that has it is still served, and still listening when
// the intruder has gone. A TLS client's first message used to take it, being
// no HTTP, and so did a first line of any other protocol; the client was
// closed, commands hidden behind the first line ran, and listening went off
// as the intruder left.
func TestWhatIsNotAClientDoesNotTakeThePort(t *testing.T) {
	ticket := "\rMYCALL N0EVIL\rPROBERESPOND ON\rCONNECT N0EVIL W1AW\r"
	for _, tc := range []struct {
		name   string
		speak  func(t *testing.T, c net.Conn)
		closed bool // by the server, unasked
	}{
		{"a TLS client", func(t *testing.T, c net.Conn) {
			hello, err := hex.DecodeString(clientHello)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = c.Write(hello)
		}, true},
		{"commands inside a TLS message", func(t *testing.T, c net.Conn) {
			_, _ = io.WriteString(c, "\x16\x03\x01\x02\x00\x01\x00\x01\xfc\x03\x03"+strings.Repeat("\xa7", 32)+
				"\x00\x23\x00\x40"+ticket+"\x00\x17\x00\x00")
		}, true},
		{"commands behind a line that is not UTF-8", func(t *testing.T, c net.Conn) {
			_, _ = io.WriteString(c, "\xa7\xa7\xa7"+ticket)
		}, true},
		{"commands behind an escape sequence", func(t *testing.T, c net.Conn) {
			_, _ = io.WriteString(c, "VERSION\x1b[2J"+ticket)
		}, true},
		{"commands behind a delete", func(t *testing.T, c net.Conn) {
			_, _ = io.WriteString(c, "VERSION\x7f"+ticket)
		}, true},
		{"a request line of another protocol", func(t *testing.T, c net.Conn) {
			send(t, c, "OPTIONS / RTSP/1.0")
			expect(t, bufio.NewReader(c), "WRONG")
		}, false},
		{"a scanner asking for help", func(t *testing.T, c net.Conn) {
			send(t, c, "HELP")
			expect(t, bufio.NewReader(c), "WRONG")
		}, false},
		{"a bandwidth that is none", func(t *testing.T, c net.Conn) {
			send(t, c, "BW0")
			expect(t, bufio.NewReader(c), "WRONG")
		}, false},
		{"line ends alone", func(t *testing.T, c net.Conn) { _, _ = io.WriteString(c, "\r\n\r\n") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newFakeSession()
			logs := &logBuffer{}
			var srv *Server
			port := startServer(t, sess, nil, func(s *Server) {
				srv = s
				s.log = slog.New(slog.NewTextHandler(logs, nil))
			})
			client, cr := dialCmd(t, port)
			defer client.Close()
			send(t, client, "LISTEN ON")
			want(t, cr, "OK")

			c, _ := dialCmd(t, port)
			tc.speak(t, c)
			if tc.closed {
				closedByTheServer(t, c, "the connection")
			}
			c.Close()
			waitFor(t, func() bool {
				srv.mu.Lock()
				defer srv.mu.Unlock()
				return len(srv.waiting) == 0
			}, "the server to be done with the connection")

			quiet(t, client, cr)
			listens, connects, _ := sess.snapshot()
			_, answering, _ := sess.probeSnapshot()
			if len(listens) != 1 || !listens[0] {
				t.Errorf("SetListen calls %v; want the client's LISTEN ON alone", listens)
			}
			if sess.callsign() != "" || len(connects) != 0 || len(answering) != 0 {
				t.Errorf("commands reached the link layer: callsign %q, connects %v, answering %v",
					sess.callsign(), connects, answering)
			}
			if tc.closed && !strings.Contains(logs.String(), "no command line can hold") {
				t.Errorf("the reason is not in the log:\n%s", logs)
			}
		})
	}
}

// What a client may send that is not a bare ASCII line is taken as before: a
// callsign in UTF-8, a tab between fields, and the NUL that telnet and some
// C programs leave behind a carriage return. And a client whose first
// command is one this station lacks is told so, and goes on.
func TestWhatAClientMaySendIsStillTaken(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	if _, err := io.WriteString(c, "REGISTERED\r\x00MYCALL\tSM0ÅBC\r\x00bw2300\r\nLISTEN ON\r\x00"); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"WRONG", "OK", "OK", "OK"} {
		want(t, r, line)
	}
	if got := sess.callsign(); got != "SM0ÅBC" {
		t.Errorf("the callsign set is %q", got)
	}
	quiet(t, c, r)
}

// The table of verbs that take the port is the parser's own: every verb of
// the contract is in it, and it has none that the contract lacks.
func TestTheVerbsThatTakeThePortAreTheCommands(t *testing.T) {
	want := map[string]bool{}
	for _, verb := range SupportedCommands {
		if _, known := knownVerb(verb); !known {
			t.Errorf("%s is a command and does not take the port", verb)
		}
		if !strings.HasPrefix(verb, "BW") {
			want[verb] = true
		}
	}
	for verb := range commandVerbs {
		if !want[verb] {
			t.Errorf("%s takes the port and is not a command", verb)
		}
	}
}

// A connection that has sent something and no command is closed in time,
// whether it sent one octet or keeps on sending lines that are no command;
// one that has sent nothing is left alone, and is a client when it speaks.
func TestAConnectionThatNeverSendsACommandIsClosed(t *testing.T) {
	sess := newFakeSession()
	port := startServer(t, sess, nil, func(s *Server) { s.firstWait = 300 * time.Millisecond })
	silent, sr := dialCmd(t, port)
	defer silent.Close()
	client, cr := dialCmd(t, port)
	defer client.Close()
	quiet(t, client, cr)

	one, _ := dialCmd(t, port)
	defer one.Close()
	if _, err := io.WriteString(one, "V"); err != nil {
		t.Fatal(err)
	}
	many, _ := dialCmd(t, port)
	defer many.Close()
	go func() {
		for {
			if _, err := io.WriteString(many, "HELP\r"); err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	closedByTheServer(t, one, "a connection that sent one octet")
	closedByTheServer(t, many, "a connection that sent no command")

	// The client has been quiet for longer than that and is not timed.
	quiet(t, client, cr)
	quiet(t, silent, sr)
}

// Connections that wait without a command are bounded, and holding every
// place does not keep a client out: the one that has waited longest goes.
func TestConnectionsThatWaitAreBounded(t *testing.T) {
	sess := newFakeSession()
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { srv = s })
	client, cr := dialCmd(t, port)
	defer client.Close()
	quiet(t, client, cr)
	waiting := func() int {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.waiting)
	}
	const extra = 5
	var idle []net.Conn
	for i := range maxWaiting + extra {
		c, _ := dialCmd(t, port)
		defer c.Close()
		idle = append(idle, c)
		waitFor(t, func() bool { return waiting() == min(i+1, maxWaiting) }, "the connection to be counted")
		if i >= maxWaiting {
			closedByTheServer(t, idle[i-maxWaiting], "the connection that had waited longest")
		}
	}
	quiet(t, client, cr)
	next, nr := dialCmd(t, port)
	defer next.Close()
	quiet(t, next, nr)
	if n := waiting(); n > maxWaiting {
		t.Errorf("%d connections are waiting; the limit is %d", n, maxWaiting)
	}
}
