package tnc

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// startKISS starts a server with the KISS port on, on an ephemeral
// loopback port, and returns the server, the command port and the KISS
// port's address.
//
// The three listeners are bound here and handed to the server still bound,
// as startServer hands over its two (see holdPortPair). The KISS port is
// wherever the kernel put it and not two above the command port: where
// Listen puts it is TestTheKISSPortIsBoundOnlyWhenAskedFor's to hold.
func startKISS(t *testing.T, sess Session, monitor bool) (*Server, int, string) {
	t.Helper()
	return startKISSLogging(t, sess, monitor, io.Discard, 0)
}

// startKISSLogging is startKISS with the log kept, at Info and above as a
// station run without -v writes it, and with the spacing of the port's
// spaced lines set (0 leaves it the minute it is).
func startKISSLogging(t *testing.T, sess Session, monitor bool, logs io.Writer, every time.Duration) (*Server, int, string) {
	t.Helper()
	cmdLn, dataLn := holdPortPair(t)
	kissLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := cmdLn.Addr().(*net.TCPAddr).Port
	cfg := DefaultConfig()
	cfg.CommandPort, cfg.DataPort, cfg.KISS, cfg.Monitor = port, port+1, true, monitor
	srv := New(cfg, sess, slog.New(slog.NewTextHandler(logs, nil)))
	srv.SetPathSource(freshFakePath())
	srv.kiss.every = every
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := srv.servePorts(ctx, cmdLn, dataLn, kissLn); err != nil && ctx.Err() == nil {
			t.Errorf("tnc server stopped: %v", err)
		}
	}()
	return srv, port, kissLn.Addr().String()
}

func dialKISS(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("the KISS port is not listening: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// testFrame is this test's own KISS encoder, written from the framing
// rules and sharing nothing with the one under test.
func testFrame(typ byte, data []byte) []byte {
	out := []byte{0xC0}
	for _, b := range append([]byte{typ}, data...) {
		switch b {
		case 0xC0:
			out = append(out, 0xDB, 0xDC)
		case 0xDB:
			out = append(out, 0xDB, 0xDD)
		default:
			out = append(out, b)
		}
	}
	return append(out, 0xC0)
}

// readTestFrame is this test's own decoder: the next frame's type octet and
// data, FENDs with nothing between them skipped.
func readTestFrame(t *testing.T, r *bufio.Reader) (byte, []byte) {
	t.Helper()
	var f []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			t.Fatalf("reading a KISS frame: %v (had %x)", err, f)
		}
		switch {
		case b == 0xC0 && len(f) == 0:
		case b == 0xC0:
			return f[0], f[1:]
		case b == 0xDB:
			n, _ := r.ReadByte()
			f = append(f, map[byte]byte{0xDC: 0xC0, 0xDD: 0xDB}[n])
		default:
			f = append(f, b)
		}
	}
}

func kissWrite(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	if _, err := c.Write(b); err != nil {
		t.Fatal(err)
	}
}

// A data frame on port 0 is sent as one datagram of kind 3 whose content is
// the frame's data, octet for octet, escapes undone, though the frame
// arrives in two TCP writes.
func TestAKISSDataFrameIsSentAsADatagramOfKindThree(t *testing.T) {
	sess := newFakeSession()
	srv, _, addr := startKISS(t, sess, false)
	c := dialKISS(t, addr)
	data := []byte{0x82, 0xC0, 0xDB, 0xDC, 0xDD, 0x00, 0xFF, '\r', 'x'}
	frame := testFrame(0x00, data)
	kissWrite(t, c, frame[:4])
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 1 }, "the client to be attached")
	kissWrite(t, c, frame[4:])
	waitFor(t, func() bool { return srv.KISSCounts().Sent == 1 }, "the frame to be sent")
	_, sent, _ := sess.datagramCounts()
	if len(sent) != 1 || !bytes.Equal(sent[0], append([]byte{0x03}, data...)) {
		t.Fatalf("the link layer was given %x; want kind 3 and %x", sent, data)
	}
}

// Each parameter frame, on any port, and Return: accepted, the connection
// kept, and nothing of the station asked for or changed. The link layer is
// all the port can reach, and it is not called at all.
func TestEveryKISSParameterFrameIsAcceptedAndChangesNothing(t *testing.T) {
	sess := newFakeSession()
	srv, _, addr := startKISS(t, sess, false)
	c := dialKISS(t, addr)
	n := 0
	for _, port := range []byte{0, 5, 15} {
		for cmd := byte(1); cmd <= 6; cmd++ {
			if port == 15 && cmd > 6 {
				continue
			}
			for _, arg := range [][]byte{{0}, {255}, {1, 2, 3}, nil} {
				kissWrite(t, c, testFrame(port<<4|cmd, arg))
				n++
			}
		}
	}
	kissWrite(t, c, testFrame(0xFF, nil))
	n++
	// And however long: a frame the port will not hold is still answered
	// by what it is, not as data that was too long.
	for _, long := range [][]byte{
		testFrame(0x36, bytes.Repeat([]byte{0xC0}, 5000)), // SetHardware, port 3
		testFrame(0x01, bytes.Repeat([]byte{'x'}, 200)),   // TXDELAY
		testFrame(0xFF, bytes.Repeat([]byte{'x'}, 200)),   // Return
	} {
		kissWrite(t, c, long)
		n++
	}
	kissWrite(t, c, testFrame(0x00, []byte("after")))
	waitFor(t, func() bool { return srv.KISSCounts().Sent == 1 }, "the data frame after the parameters to be sent")
	counts := srv.KISSCounts()
	if counts.Ignored != uint64(n) || len(counts.NotSent) != 0 {
		t.Errorf("%d parameter frames: %d ignored, not sent %v", n, counts.Ignored, counts.NotSent)
	}
	asked, sent, _ := sess.datagramCounts()
	if asked != 1 || len(sent) != 1 || string(sent[0]) != "\x03after" {
		t.Errorf("the link layer was asked for %d datagrams (%q); only the data frame is one", asked, sent)
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.listenCalls)+len(sess.callsigns)+len(sess.answerProbes)+len(sess.probeBudgets)+
		len(sess.connects)+len(sess.cqs)+len(sess.probes)+sess.disconnects+sess.aborts+sess.sendCalls != 0 {
		t.Errorf("a parameter frame reached the link layer: %+v", sess)
	}
}

// A frame that cannot go is dropped and counted under its reason, and
// nothing is kept to send later.
func TestAKISSFrameThatCannotGoIsCountedAndForgotten(t *testing.T) {
	for _, c := range []struct {
		name    string
		frame   []byte
		refuse  error
		monitor bool
		state   arq.State
		reason  string
		asked   int
	}{
		{"129 octets", testFrame(0x00, bytes.Repeat([]byte{'x'}, 129)), nil, false, arq.StateListening, "TOOLONG", 0},
		{"5000 octets", testFrame(0x00, bytes.Repeat([]byte{0xC0}, 5000)), nil, false, arq.StateListening, "TOOLONG", 0},
		{"port 1", testFrame(0x10, []byte("x")), nil, false, arq.StateListening, "PORT", 0},
		{"port 1, too long as well", testFrame(0x10, bytes.Repeat([]byte{'x'}, 300)), nil, false, arq.StateListening, "PORT", 0},
		{"an unknown command, too long as well", testFrame(0x0C, bytes.Repeat([]byte{'x'}, 300)), nil, false, arq.StateListening, "COMMAND", 0},
		{"a command outside the 1987 set", testFrame(0x0C, []byte("x")), nil, false, arq.StateListening, "COMMAND", 0},
		{"no data", testFrame(0x00, nil), nil, false, arq.StateListening, "EMPTY", 0},
		{"a bad escape", []byte{0xC0, 0x00, 'a', 0xDB, 'b', 0xC0}, nil, false, arq.StateListening, "MALFORMED", 0},
		{"inside the interval", testFrame(0x00, []byte("x")), arq.ErrDatagramRate, false, arq.StateListening, "RATE", 1},
		{"during a session", testFrame(0x00, []byte("x")), arq.ErrDatagramBusy, false, arq.StateConnected, "BUSY", 1},
		{"under -monitor", testFrame(0x00, []byte("x")), nil, true, arq.StateListening, "MONITOR", 0},
	} {
		sess := newFakeSession()
		sess.datagramRefuse = c.refuse
		sess.setState(c.state)
		srv, _, addr := startKISS(t, sess, c.monitor)
		conn := dialKISS(t, addr)
		kissWrite(t, conn, c.frame)
		waitFor(t, func() bool { return srv.KISSCounts().NotSent[c.reason] == 1 }, c.name+" to be counted as "+c.reason)
		asked, sent, _ := sess.datagramCounts()
		if asked != c.asked || len(sent) != 0 {
			t.Errorf("%s: the link layer was asked %d times and sent %d", c.name, asked, len(sent))
		}
		// Not kept: once the refusal is lifted, nothing goes by itself.
		sess.mu.Lock()
		sess.datagramRefuse = nil
		sess.mu.Unlock()
		if !c.monitor {
			kissWrite(t, conn, testFrame(0x00, []byte("next")))
			waitFor(t, func() bool { return srv.KISSCounts().Sent == 1 }, c.name+": the next frame to be sent")
			if _, sent, _ := sess.datagramCounts(); len(sent) != 1 || string(sent[0]) != "\x03next" {
				t.Errorf("%s: after the refusal the link layer sent %q; want the next frame alone", c.name, sent)
			}
		}
	}
}

// Kind 3 reaches every KISS client as a data frame on port 0 with the
// content escaped; no other kind reaches one; the command client that
// asked is told of every kind.
func TestOnlyKindThreeReachesAKISSClient(t *testing.T) {
	sess := newFakeSession()
	srv, port, addr := startKISS(t, sess, false)
	k1, k2 := dialKISS(t, addr), dialKISS(t, addr)
	r1, r2 := bufio.NewReader(k1), bufio.NewReader(k2)
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 2 }, "both clients to be attached")
	cmd, cr := dialCmd(t, port)
	defer cmd.Close()
	send(t, cmd, "DATAGRAM ON")
	want(t, cr, "OK")

	forged := []byte{'a', 0xC0, 0x00, 'f', 'o', 'r', 'g', 'e', 'd', 0xC0, 0xDB, 0xDC, 0xDB}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("chat")}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 1, Content: []byte("held")}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 0xF0, Content: []byte("private")}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 0, Content: []byte("held too")}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 3, Content: forged}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 3, Content: []byte("last")}
	for i, r := range []*bufio.Reader{r1, r2} {
		typ, data := readTestFrame(t, r)
		if typ != 0x00 || !bytes.Equal(data, forged) {
			t.Fatalf("client %d read type %#x data %x; want the kind 3 content %x as one frame", i+1, typ, data, forged)
		}
		if typ, data = readTestFrame(t, r); typ != 0 || string(data) != "last" {
			t.Fatalf("client %d then read type %#x %q", i+1, typ, data)
		}
	}
	for _, kind := range []string{"2", "1", "240", "0", "3", "3"} {
		if f := strings.Split(nextLine(t, cr), " "); len(f) != 6 || f[3] != kind {
			t.Fatalf("the command client was told %q; want kind %s", f, kind)
		}
	}
}

// The command client's DATAGRAM OFF, its going and its displacement each
// used to switch received datagrams off at the link layer. With the KISS
// port on they stay on, and a frame still reaches the KISS client.
func TestTheCommandClientGoingDoesNotDeafenTheKISSPort(t *testing.T) {
	sess := newFakeSession()
	srv, port, addr := startKISS(t, sess, false)
	k := dialKISS(t, addr)
	kr := bufio.NewReader(k)
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 1 }, "the client to be attached")
	lastSwitch := func() bool {
		_, _, sw := sess.datagramCounts()
		return len(sw) > 0 && sw[len(sw)-1]
	}
	if !lastSwitch() {
		t.Fatal("with the KISS port on, the link layer was not asked for datagrams")
	}
	cmd, cr := dialCmd(t, port)
	send(t, cmd, "DATAGRAM ON")
	want(t, cr, "OK")
	send(t, cmd, "DATAGRAM OFF")
	want(t, cr, "OK")
	if !lastSwitch() {
		t.Error("DATAGRAM OFF switched the link layer's datagrams off under the KISS port")
	}
	cmd2, cr2 := dialCmd(t, port)
	send(t, cmd2, "VERSION") // displaces cmd
	nextLine(t, cr2)
	if !lastSwitch() {
		t.Error("a takeover of the command port switched the link layer's datagrams off under the KISS port")
	}
	n := func() int { _, _, sw := sess.datagramCounts(); return len(sw) }
	before := n()
	cmd2.Close()
	waitFor(t, func() bool { return n() > before }, "the command client's going to reach the link layer")
	if !lastSwitch() {
		t.Error("the command client's going switched the link layer's datagrams off under the KISS port")
	}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 3, Content: []byte("still here")}
	if _, data := readTestFrame(t, kr); string(data) != "still here" {
		t.Fatalf("read %q", data)
	}
}

// What a web page can make a browser send begins with a request line. The
// connection is closed on its first octet and nothing after it is read, a
// KISS frame in the body included.
func TestABrowserRequestToTheKISSPortKeysNothing(t *testing.T) {
	sess := newFakeSession()
	srv, _, addr := startKISS(t, sess, false)
	for _, first := range []string{"POST / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", "GET / HTTP/1.1\r\n\r\n", "\x00", "x"} {
		c := dialKISS(t, addr)
		kissWrite(t, c, append([]byte(first), testFrame(0x00, []byte("keyed by a page"))...))
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF && !strings.Contains(fmt.Sprint(err), "reset") {
			t.Errorf("after %q the connection was not closed: %v", first, err)
		}
	}
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 0 }, "the connections to be gone")
	if asked, _, _ := sess.datagramCounts(); asked != 0 {
		t.Fatalf("the link layer was asked for %d datagrams by connections that did not begin with FEND", asked)
	}
	if c := srv.KISSCounts(); c.Sent != 0 || len(c.NotSent) != 0 {
		t.Errorf("counted %+v", c)
	}
	// One warning for the four, not four: the first is said, and the three
	// after it inside the minute are counted towards the next.
	srv.kiss.mu.Lock()
	defer srv.kiss.mu.Unlock()
	if srv.kiss.notKISS != 3 {
		t.Errorf("%d connections are waiting to be reported; want 3, the first having been warned of", srv.kiss.notKISS)
	}
}

// A client that stops reading costs nobody else anything: while its own
// queue is full and the write to it is still waiting (a minute here, so the
// wait cannot end during the test), every frame still reaches another KISS
// client at once and the command client is answered.
func TestAKISSClientThatStopsReadingHoldsNobodyUp(t *testing.T) {
	stalledKISSClient(t, time.Minute, func(srv *Server, stalled *kissClient) bool {
		srv.kiss.mu.Lock()
		defer srv.kiss.mu.Unlock()
		return stalled.toClientLost >= 50
	})
}

// And it is closed when a write to it does not finish in the time a write
// is given.
func TestAKISSClientThatStopsReadingIsClosed(t *testing.T) {
	stalledKISSClient(t, 200*time.Millisecond, func(srv *Server, _ *kissClient) bool {
		srv.kiss.mu.Lock()
		defer srv.kiss.mu.Unlock()
		return len(srv.kiss.clients) == 1
	})
}

func stalledKISSClient(t *testing.T, wait time.Duration, done func(*Server, *kissClient) bool) {
	sess := newFakeSession()
	srv, port, addr := startKISS(t, sess, false)
	srv.cmdWait = wait
	stalled := dialKISS(t, addr)
	_ = stalled.(*net.TCPConn).SetReadBuffer(1024)
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 1 }, "the stalled client to be attached")
	var stalledClient *kissClient
	srv.kiss.mu.Lock()
	for c := range srv.kiss.clients {
		stalledClient = c
	}
	srv.kiss.mu.Unlock()
	reader := dialKISS(t, addr)
	rr := bufio.NewReader(reader)
	waitFor(t, func() bool { srv.kiss.mu.Lock(); defer srv.kiss.mu.Unlock(); return len(srv.kiss.clients) == 2 }, "both clients to be attached")
	cmd, cr := dialCmd(t, port)
	defer cmd.Close()
	send(t, cmd, "VERSION")
	nextLine(t, cr)

	content := bytes.Repeat([]byte{0xC0}, arq.DatagramMaxReceive)
	// The reading client's count of whole frames, kept by its own reader.
	var mu sync.Mutex
	reads := 0
	go func() {
		for {
			if _, err := rr.ReadBytes(0xC0); err != nil {
				return
			}
			body, err := rr.ReadBytes(0xC0)
			if err != nil {
				return
			}
			if len(body) != 1+2*len(content)+1 {
				t.Errorf("the reading client read a frame of %d octets, want %d", len(body), 2+2*len(content))
			}
			mu.Lock()
			reads++
			mu.Unlock()
		}
	}()
	readSoFar := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	pushed, slowest := 0, time.Duration(0)
	deadline := time.Now().Add(60 * time.Second)
	for !done(srv, stalledClient) {
		if time.Now().After(deadline) {
			t.Fatalf("after %d frames the stalled client was still as it was", pushed)
		}
		at := time.Now()
		sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 3, Content: content}
		pushed++
		// One at a time, as they come off the air: the next when the
		// reading client has this one. That it gets each while the other
		// client takes none is the point.
		waitFor(t, func() bool { return readSoFar() == pushed }, fmt.Sprintf("the reading client to get frame %d", pushed))
		if d := time.Since(at); d > slowest {
			slowest = d
		}
		if pushed%100 == 0 {
			at := time.Now()
			send(t, cmd, "VERSION")
			nextLine(t, cr)
			if d := time.Since(at); d > time.Second {
				t.Errorf("the command client waited %v for an answer while a KISS client was stalled", d)
			}
		}
	}
	t.Logf("%d frames pushed; the reading client got every one; the slowest took %v from the lane to the reading client", pushed, slowest)
	if slowest > time.Second {
		t.Errorf("a frame took %v to reach the reading client with another stalled", slowest)
	}
	if wait > time.Second {
		return
	}
	// What the server had sent before it closed is still on its way, and
	// through the small buffer that made this client stall it can take longer
	// on Linux than any wait worth having. So the buffer is opened first.
	_ = stalled.(*net.TCPConn).SetReadBuffer(1 << 20)
	stalled.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.Copy(io.Discard, stalled); err != nil && !strings.Contains(err.Error(), "reset") {
		t.Errorf("the stalled client's connection was not closed: %v", err)
	}
}

// The port serves kissMaxClients connections, and the next is closed.
func TestTheKISSPortServesFourClients(t *testing.T) {
	sess := newFakeSession()
	srv, _, addr := startKISS(t, sess, false)
	for i := 0; i < kissMaxClients; i++ {
		dialKISS(t, addr)
	}
	waitFor(t, func() bool {
		srv.kiss.mu.Lock()
		defer srv.kiss.mu.Unlock()
		return len(srv.kiss.clients) == kissMaxClients
	}, "four clients to be attached")
	c := dialKISS(t, addr)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF && !strings.Contains(fmt.Sprint(err), "reset") {
		t.Fatalf("a fifth connection was not closed: %v", err)
	}
	if kissMaxClients != 4 {
		t.Errorf("kissMaxClients is %d; docs/TNC.md says 4", kissMaxClients)
	}
}

// threeFreePorts finds three consecutive loopback ports that were free a
// moment ago, and releases them: Listen is what binds them, and that is
// what is under test. Another process can take one in between, so a caller
// that then fails to bind skips.
func threeFreePorts(t *testing.T) int {
	t.Helper()
	for attempt := 0; attempt < 50; attempt++ {
		cmdLn, dataLn := holdPortPair(t)
		port := cmdLn.Addr().(*net.TCPAddr).Port
		third, err := net.Listen("tcp", hostPort("127.0.0.1", port+2))
		cmdLn.Close()
		dataLn.Close()
		if err == nil {
			third.Close()
			return port
		}
	}
	t.Skip("no three consecutive free loopback ports")
	return 0
}

// The port is off unless asked for: without Config.KISS nothing is bound
// two above the command port, and with it something is, and a frame written
// there reaches the link layer through Listen and Serve as cmd/sterna uses
// them. Held too: where the port is, and that a port somebody else has is
// reported as the KISS port's.
func TestTheKISSPortIsBoundOnlyWhenAskedFor(t *testing.T) {
	if DefaultConfig().KISS || (Config{}).withDefaults().KISS {
		t.Fatal("the KISS port is on by default")
	}
	port := threeFreePorts(t)
	off, err := Listen(Config{Bind: "127.0.0.1", CommandPort: port})
	if err != nil {
		t.Skipf("lost the ports to another process: %v", err)
	}
	if off.kiss != nil {
		t.Error("Listen bound a KISS port nobody asked for")
	}
	held, err := net.Listen("tcp", hostPort("127.0.0.1", port+kissPortOffset))
	if err != nil {
		t.Fatalf("without Config.KISS something is bound two above the command port: %v", err)
	}
	off.Close()

	// With the port somebody else's, the start stops and says which port.
	if l, err := Listen(Config{Bind: "127.0.0.1", CommandPort: port, KISS: true}); err == nil {
		l.Close()
		t.Fatal("Listen bound a KISS port that was held")
	} else if !strings.Contains(err.Error(), "KISS port "+strconv.Itoa(port+2)) || !strings.Contains(err.Error(), "already in use") {
		t.Errorf("the error %q does not name the KISS port and the cause", err)
	}
	// And it gave back the two it had bound: a start that failed must not
	// leave the station's own ports held against the next one. Another
	// process could take the port in this instant and fail the check; none
	// has reason to ask for this number.
	for i, which := range []string{"command", "data"} {
		ln, err := net.Listen("tcp", hostPort("127.0.0.1", port+i))
		if err != nil {
			t.Fatalf("Listen failed on the KISS port and kept the %s port: %v", which, err)
		}
		ln.Close()
	}
	held.Close()
	l, err := Listen(Config{Bind: "127.0.0.1", CommandPort: port, KISS: true})
	if err != nil {
		t.Skipf("lost the ports to another process: %v", err)
	}
	sess := newFakeSession()
	srv := New(Config{CommandPort: port, KISS: true}, sess, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, l) }()
	c := dialKISS(t, hostPort("127.0.0.1", port+2))
	kissWrite(t, c, testFrame(0x00, []byte("hi")))
	waitFor(t, func() bool { return srv.KISSCounts().Sent == 1 }, "a frame written two above the command port to be sent")
	if kissPortOffset != 2 {
		t.Errorf("the KISS port is %d above the command port; the documents and the -kiss help say two", kissPortOffset)
	}
}

// The flag is the whole of the port's configuration. A port number, a
// client count or a bound that became a Config field would be a setting
// nobody needs, and a bound a host program could then ask to have moved.
func TestTheKISSPortHasNoSettingButItsSwitch(t *testing.T) {
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !strings.Contains(strings.ToLower(f.Name), "kiss") {
			continue
		}
		if f.Name != "KISS" || f.Type.Kind() != reflect.Bool {
			t.Errorf("Config.%s %s: the KISS port has one setting, the bool that turns it on", f.Name, f.Type)
		}
	}
	if _, ok := typ.FieldByName("KISS"); !ok {
		t.Error("Config.KISS is gone")
	}
}

// The figures and words docs/TNC.md gives for the port are the code's.
func TestTheKISSSectionOfTheDocumentIsTheCodes(t *testing.T) {
	doc := readTNCDoc(t)
	m := regexp.MustCompile(`(?s)\n## The KISS port \(sterna extension\)\n(.*?)\n## `).FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("docs/TNC.md has no section headed \"The KISS port (sterna extension)\"")
	}
	section := strings.Join(strings.Fields(m[1]), " ")
	kissPort := DefaultConfig().CommandPort + kissPortOffset
	for _, want := range []string{
		"**It is off by default.**",
		"**On the air these frames are not AX.25.**",
		"**Parameter frames change nothing.**",
		fmt.Sprintf("**%d** unless `-port` moved it", kissPort),
		fmt.Sprintf("-L %d:127.0.0.1:%d", kissPort, kissPort),
		fmt.Sprintf("datagram of kind %d", arq.DatagramKindKISS),
		fmt.Sprintf("`DATAGRAM RX <source> %d <snr> <base64>`", arq.DatagramKindKISS),
		fmt.Sprintf("Data for KISS port 0, 1 to %d octets", arq.DatagramMaxContent),
		fmt.Sprintf("Data of more than %d octets", arq.DatagramMaxContent),
		fmt.Sprintf("**%d octets a frame**", arq.DatagramMaxContent),
		fmt.Sprintf("**One frame every %d seconds**", int(arq.DatagramMinInterval.Seconds())),
		fmt.Sprintf("of up to %d octets", arq.DatagramMaxReceive),
		fmt.Sprintf("Up to %d programs may be connected at once", kissMaxClients),
		fmt.Sprintf("has %d frames held for it", kissQueue),
		fmt.Sprintf("does not finish in %d seconds", int(New(DefaultConfig(), newFakeSession(), nil).cmdWait.Seconds())),
		fmt.Sprintf("at most once a %s with the counts", map[time.Duration]string{time.Minute: "minute"}[kissLogEvery]),
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the KISS section of docs/TNC.md does not say %q", want)
		}
	}
	// The table says it is in the order a frame is judged in, so it is held
	// to that order: the decoder's bad escape, then kissFrameKind's cases as
	// they stand, then kissFrame's length checks, then the send.
	at := -1
	for _, row := range []string{
		"| A frame with a bad escape |", "| Return (0xFF) |", "| TXDELAY, P, SlotTime, TXtail, FullDuplex, SetHardware,",
		"| Any other command but data |", "| Data for KISS port 1 to 15 |", "| Data of more than", "| Data for KISS port 0,",
	} {
		i := strings.Index(section, row)
		if i < 0 {
			t.Errorf("the KISS section's table has no row beginning %q", row)
		} else if i < at {
			t.Errorf("the KISS section's table has the row %q out of the order frames are judged in", row)
		}
		at = max(at, i)
	}
	if !strings.Contains(section, "A frame is judged in the order of this table") {
		t.Error("the KISS section does not say its table is in the order of judgement")
	}
	// Every reason a frame is dropped for, and no word that is not one.
	reasons := append(append([]string(nil), datagramReasons...), kissEmpty, kissMalformed, kissNotPortZero, kissUnknown)
	said := regexp.MustCompile("The reasons are the `DATAGRAM FAILED` words \\(([^)]*)\\) and four of the port's own: ([^.]*)\\.").FindStringSubmatch(section)
	if said == nil {
		t.Fatal("the KISS section does not list the reasons a frame is dropped for")
	}
	listed := regexp.MustCompile("`([A-Z]+)`").FindAllStringSubmatch(said[1]+" "+said[2], -1)
	if len(listed) != len(reasons) {
		t.Errorf("the KISS section lists %d reasons; the code has %d", len(listed), len(reasons))
	}
	for _, r := range reasons {
		if !strings.Contains(said[1]+" "+said[2], "`"+r+"`") {
			t.Errorf("the KISS section does not list the reason %q", r)
		}
	}
	// The Robustness bullet repeats three of the figures.
	flat := strings.Join(strings.Fields(doc), " ")
	for _, want := range []string{
		fmt.Sprintf("up to %d are served and a fifth is closed", kissMaxClients),
		fmt.Sprintf("dropped for it once %d are waiting", kissQueue),
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("docs/TNC.md, Robustness, does not say %q", want)
		}
	}
}

// A frame written while a call or a general call of this station's own is
// with the link layer is dropped as BUSY, and the link layer is not asked:
// asked, it would hold the frame behind the call and send it when the call
// ended. The DATAGRAM command has the same rule and a test of its own; this
// one is the KISS port's, which reads the same two flags itself.
func TestAKISSFrameBehindACallIsDroppedAsBusy(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"a general call", "CQFRAME N0CALL NARROW"},
		{"a call", "CONNECT N0CALL W1AW"},
	} {
		sess := newFakeSession()
		sess.holdCQ(true)
		sess.holdCalls()
		srv, port, addr := startKISS(t, sess, false)
		cmd, r := dialCmd(t, port)
		t.Cleanup(func() { cmd.Close() })
		send(t, cmd, c.line)
		want(t, r, "OK")
		k := dialKISS(t, addr)
		kissWrite(t, k, testFrame(0x00, []byte("behind "+c.name)))
		waitFor(t, func() bool { return srv.KISSCounts().NotSent["BUSY"] == 1 }, "a frame behind "+c.name+" to be counted BUSY")
		if asked, sent, _ := sess.datagramCounts(); asked != 0 || len(sent) != 0 {
			t.Errorf("behind %s the link layer was asked for %d datagrams", c.name, asked)
		}
		sess.holdCQ(false)
	}
}

// Sent means it left the transmitter, not that the link layer took it. A
// frame that was admitted and then keyed nothing, or failed while keyed, is
// counted under that reason and not as sent.
func TestAKISSFrameThatFailsAfterItIsAdmittedIsNotCountedSent(t *testing.T) {
	for _, c := range []struct {
		fail   error
		reason string
	}{
		{arq.ErrNotKeyed, "NOTKEYED"},
		{fmt.Errorf("the keyer failed"), "TXERROR"},
	} {
		sess := newFakeSession()
		sess.datagramErr = c.fail
		srv, _, addr := startKISS(t, sess, false)
		k := dialKISS(t, addr)
		kissWrite(t, k, testFrame(0x00, []byte("x")))
		waitFor(t, func() bool { return srv.KISSCounts().NotSent[c.reason] == 1 }, "the failed send to be counted "+c.reason)
		if got := srv.KISSCounts(); got.Sent != 0 || len(got.NotSent) != 1 {
			t.Errorf("a send that ended %v was counted %+v; want nothing sent and one %s", c.fail, got, c.reason)
		}
		if asked, _, _ := sess.datagramCounts(); asked != 1 {
			t.Errorf("the link layer was asked %d times; want 1", asked)
		}
	}
}

// 0x0F and 0x1F are not Return: only the whole octet 0xFF is. They are
// commands outside the 1987 set, and are dropped and counted as that.
func TestOnlyTheWholeOctetIsReturnAtTheKISSPort(t *testing.T) {
	sess := newFakeSession()
	srv, _, addr := startKISS(t, sess, false)
	k := dialKISS(t, addr)
	kissWrite(t, k, append(testFrame(0x0F, nil), testFrame(0x1F, []byte("x"))...))
	waitFor(t, func() bool { return srv.KISSCounts().NotSent["COMMAND"] == 2 }, "0x0F and 0x1F to be counted COMMAND")
	kissWrite(t, k, testFrame(0xFF, nil))
	waitFor(t, func() bool { return srv.KISSCounts().Ignored == 1 }, "Return to be ignored")
	if got := srv.KISSCounts(); got.Ignored != 1 || got.NotSent["COMMAND"] != 2 {
		t.Errorf("counted %+v; want one frame ignored and two dropped", got)
	}
}

// The KISS port binds the address the other two bind. Asked on the IPv6
// loopback, which is not where a listener with the address left out or
// written in would be, and which opens nothing off this machine whatever
// the code does with it.
func TestTheKISSPortBindsWhereTheOthersDo(t *testing.T) {
	if ln, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Skipf("this machine has no IPv6 loopback: %v", err)
	} else {
		ln.Close()
	}
	port := threeFreePorts(t)
	l, err := Listen(Config{Bind: "::1", CommandPort: port, KISS: true})
	if err != nil {
		t.Skipf("lost the ports to another process, or they are held on ::1: %v", err)
	}
	defer l.Close()
	for which, ln := range map[string]net.Listener{"command": l.cmd, "data": l.data, "KISS": l.kiss} {
		a := ln.Addr().(*net.TCPAddr)
		if !a.IP.Equal(net.IPv6loopback) {
			t.Errorf("with -bind ::1 the %s port is bound at %s", which, a)
		}
		if exposed(a) {
			t.Errorf("the %s port at %s would be warned of as reachable beyond this machine", which, a)
		}
	}
	if got := l.kiss.Addr().(*net.TCPAddr).Port; got != port+kissPortOffset {
		t.Errorf("the KISS port is %d; want %d", got, port+kissPortOffset)
	}
}

// elsewhere is a listener that says it is bound on every address while it
// is bound on loopback: what the exposure warning reads, with nothing
// opened off this machine.
type elsewhere struct{ net.Listener }

func (e elsewhere) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4zero, Port: e.Listener.Addr().(*net.TCPAddr).Port}
}

// A KISS port bound beyond this machine is warned of as the command port
// is, by name: it can key the transmitter too. And one on loopback is not.
func TestAKISSPortBeyondThisMachineIsWarnedOf(t *testing.T) {
	const warning = "KISS port is reachable beyond this machine"
	for _, beyond := range []bool{false, true} {
		cmdLn, dataLn := holdPortPair(t)
		kissLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if beyond {
			kissLn = elsewhere{kissLn}
		}
		logs := &logBuffer{}
		srv := New(DefaultConfig(), newFakeSession(), slog.New(slog.NewTextHandler(logs, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = srv.servePorts(ctx, cmdLn, dataLn, kissLn) }()
		waitFor(t, func() bool { return strings.Contains(logs.String(), "KISS port ready") }, "the port to be served")
		cancel()
		<-done
		if got := len(infoLines(logs, warning)); beyond && got != 1 || !beyond && got != 0 {
			t.Errorf("a KISS port bound beyond this machine=%v was warned of %d times:\n%s", beyond, got, logs.String())
		}
	}
}

// infoLines is the log's lines that hold msg.
func infoLines(logs *logBuffer, msg string) []string {
	var out []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, msg) {
			out = append(out, l)
		}
	}
	return out
}

// A connection that does not begin a KISS frame writes nothing to the log
// but the one spaced warning, however many there are: a page that retries
// can open connections as fast as the machine lets it. Two hundred
// requests are one line. A connection that comes and goes in silence
// writes none.
func TestConnectionsThatAreNotKISSCannotFillTheLog(t *testing.T) {
	logs := &logBuffer{}
	srv, _, addr := startKISSLogging(t, newFakeSession(), false, logs, 0)
	waitFor(t, func() bool { return strings.Contains(logs.String(), "KISS port ready") }, "the port to be served")
	before := strings.Count(logs.String(), "\n")
	const n = 200
	for i := 0; i < n; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			kissWrite(t, c, []byte("GET / HTTP/1.1\r\n\r\n"))
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Read(make([]byte, 1)); err == nil {
				t.Fatal("a request was answered")
			}
		}
		c.Close()
	}
	// Every one of them has been through the port and gone: the 100
	// requests are counted, and nobody is attached.
	waitFor(t, func() bool {
		srv.kiss.mu.Lock()
		defer srv.kiss.mu.Unlock()
		return srv.kiss.notKISS == n/2-1 && len(srv.kiss.clients) == 0
	}, "the connections to be closed and counted")
	if got := strings.Count(logs.String(), "\n") - before; got != 1 {
		t.Errorf("%d connections that were not KISS wrote %d log lines; want the one warning:\n%s", n, got, logs.String())
	}
	if w := infoLines(logs, "is not the start of a KISS frame"); len(w) != 1 {
		t.Errorf("%d warnings; want 1", len(w))
	}
}

// A program that writes one frame and closes is gone before its frame is:
// the frame may wait thirty seconds for a clear channel. Its totals say
// the frame is still going, not that nothing was sent, and the frame's end
// has a line of its own.
func TestAKISSClientThatGoesBeforeItsFrameIsNotLoggedAsHavingSentNothing(t *testing.T) {
	logs := &logBuffer{}
	sess := newFakeSession()
	sess.datagramHold = make(chan struct{})
	srv, _, addr := startKISSLogging(t, sess, false, logs, 0)
	k := dialKISS(t, addr)
	kissWrite(t, k, testFrame(0x00, []byte("one shot")))
	waitFor(t, func() bool { _, sent, _ := sess.datagramCounts(); return len(sent) == 1 }, "the frame to be admitted")
	k.Close()
	waitFor(t, func() bool { return len(infoLines(logs, "KISS client disconnected")) == 1 }, "the client's totals")
	if l := infoLines(logs, "KISS client disconnected")[0]; !strings.Contains(l, "frames_from_client=1 sent=0 still_going=1 ") {
		t.Errorf("the totals of a client whose frame is still going: %s", l)
	}
	if len(infoLines(logs, "client connected to KISS port")) != 1 {
		t.Errorf("a client that began a frame was not announced:\n%s", logs.String())
	}
	close(sess.datagramHold)
	waitFor(t, func() bool { return srv.KISSCounts().Sent == 1 }, "the frame to be sent")
	waitFor(t, func() bool { return len(infoLines(logs, "client had already disconnected")) == 1 }, "the line for the frame's end")
	if l := infoLines(logs, "client had already disconnected")[0]; !strings.Contains(l, "sent=true") {
		t.Errorf("the frame was sent, and its line says: %s", l)
	}
}

// Drops are said once each reason, and after that in a line of counts no
// oftener than the spacing: fifty more inside the minute write no line.
func TestKISSDropsAreSaidOnceAndThenSpaced(t *testing.T) {
	logs := &logBuffer{}
	sess := newFakeSession()
	sess.datagramRefuse = arq.ErrDatagramRate
	srv, _, addr := startKISSLogging(t, sess, false, logs, 0)
	k := dialKISS(t, addr)
	for i := 0; i < 51; i++ {
		kissWrite(t, k, testFrame(0x00, []byte("x")))
	}
	waitFor(t, func() bool { return srv.KISSCounts().NotSent["RATE"] == 51 }, "51 frames to be counted RATE")
	if first, counts := infoLines(logs, "a KISS frame was not sent"), infoLines(logs, "not sent since the last report"); len(first) != 1 || len(counts) != 0 {
		t.Errorf("51 drops for one reason inside a minute wrote %d first lines and %d lines of counts; want 1 and 0", len(first), len(counts))
	}
	srv.kiss.mu.Lock()
	armed := srv.kiss.summary != nil
	srv.kiss.mu.Unlock()
	if !armed {
		t.Error("50 drops that no line has said, and nothing is set to say them")
	}
}

// The drops after the last line are said too, when the spacing is up, with
// no later drop to prompt it: a program that is refused fifty times and
// then stops would otherwise leave fifty frames in no log line at all.
func TestTheLastKISSDropsAreSaidWithoutALaterOne(t *testing.T) {
	logs := &logBuffer{}
	sess := newFakeSession()
	sess.datagramRefuse = arq.ErrDatagramRate
	srv, _, addr := startKISSLogging(t, sess, false, logs, 50*time.Millisecond)
	k := dialKISS(t, addr)
	for i := 0; i < 51; i++ {
		kissWrite(t, k, testFrame(0x00, []byte("x")))
	}
	waitFor(t, func() bool { return srv.KISSCounts().NotSent["RATE"] == 51 }, "51 frames to be counted RATE")
	waitFor(t, func() bool {
		said := 0
		for _, l := range infoLines(logs, "not sent since the last report") {
			m := regexp.MustCompile(`RATE=(\d+)`).FindStringSubmatch(l)
			if m != nil {
				n, _ := strconv.Atoi(m[1])
				said += n
			}
		}
		return said == 50
	}, "the 50 drops after the first to be said in lines of counts")
}
