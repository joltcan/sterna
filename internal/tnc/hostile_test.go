package tnc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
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
