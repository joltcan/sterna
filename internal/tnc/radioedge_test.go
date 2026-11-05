package tnc

import (
	"bufio"
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// startWithServer starts a server and also returns it, for the tests that
// drive the radio's side of it directly.
func startWithServer(t *testing.T, sess Session) (int, *Server) {
	t.Helper()
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { srv = s })
	return port, srv
}

// radioLines drains the BUSY and PTT lines a client receives until it has
// been quiet for the given time.
func radioLines(c net.Conn, r *bufio.Reader, quiet time.Duration) []string {
	var lines []string
	for {
		_ = c.SetReadDeadline(time.Now().Add(quiet))
		line, err := r.ReadString('\r')
		if err != nil {
			return lines
		}
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "BUSY ") || strings.HasPrefix(line, "PTT ") {
			lines = append(lines, line)
		}
	}
}

// A client that reads gets every edge, in order: the queue between the radio
// and the socket must not cost a client that keeps up anything at all.
func TestRadioEdgesArriveInOrder(t *testing.T) {
	port, srv := startWithServer(t, newFakeSession())
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)

	srv.SetPTT(true)
	srv.SetPTT(false)
	srv.SetBusy(true)
	srv.SetBusy(false)
	srv.SetPTT(true)
	srv.SetPTT(false)

	got := radioLines(c, r, 500*time.Millisecond)
	want := []string{"PTT ON", "PTT OFF", "BUSY ON", "BUSY OFF", "PTT ON", "PTT OFF"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("radio edges arrived as %v, want %v", got, want)
	}
}

// A client that stops reading must not stall the radio. SetBusy runs on the
// capture loop and SetPTT between carrier sense and keying; both used to
// write to the socket themselves with a 5 s deadline, so once a hung client's
// socket filled, every busy edge froze audio capture past its buffer and
// every keyup came up to 5 s after carrier sense had said clear.
//
// And when the client reads again it is told every edge that was queued, in
// order, and then the current state of each kind whose later edges had to be
// dropped.
func TestAStalledClientDoesNotStallTheRadio(t *testing.T) {
	port, srv := startWithServer(t, newFakeSession())
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)
	// The one notification due unasked, so nothing else this server writes
	// lands in the middle of what follows.
	awaitLine(t, c, r, "BUFFER 0")

	// Both ends of the socket are bounded, so filling it costs the client
	// little to read back: the server's send buffer, and the client's
	// receive buffer, which Darwin otherwise grows towards 4 MiB as data
	// arrives whether or not anything reads it.
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(256 << 10)
	}
	srv.mu.Lock()
	sc := srv.cmdConn
	srv.mu.Unlock()
	if tcp, ok := sc.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(16 << 10)
	}

	// The hung client this is about is one whose socket is full, and only
	// that makes it a test: with room in the socket the writer keeps up and
	// nothing here could ever wait. It used to be filled with the edges
	// themselves, and on Linux eight-octet writes do not reliably fill it:
	// the kernel goes on taking tiny segments in bursts, the writer crawls
	// without ever parking, and about one run in ten gave up after 20 s
	// still waiting for a full socket. Filled here in large writes, of
	// carriage returns only, so the client reads them back as empty lines
	// wherever a write the full socket cut short ended. Full is a write the
	// kernel would not take for 200 ms.
	fill := bytes.Repeat([]byte{'\r'}, 4<<10)
	filled := 0
	for {
		if filled > 64<<20 {
			t.Fatalf("the socket took %d octets and never filled, so nothing was tested", filled)
		}
		_ = sc.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := sc.Write(fill)
		filled += n
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			break
		}
		if err != nil {
			t.Fatalf("filling the socket: %v", err)
		}
	}

	// Every edge must be handed over at once, whatever the socket is doing.
	edge := func(kind int, on bool) string {
		e := radioEdge{kind: kind, on: on}
		t0 := time.Now()
		if kind == edgeBusy {
			srv.SetBusy(on)
		} else {
			srv.SetPTT(on)
		}
		if d := time.Since(t0); d > 500*time.Millisecond {
			t.Fatalf("%s waited %s for a client that was not reading", e.line(), d)
		}
		return e.line()
	}
	// One edge for the writer to take and park on the full socket with,
	// then exactly enough to fill the queue behind it. A queue that is not
	// still full after that has a writer that was not parked.
	queued := []string{edge(edgeBusy, false)}
	waitFor(t, func() bool { return len(srv.edges) == 0 }, "the writer to take the first edge")
	for i := 1; i <= cap(srv.edges); i++ {
		queued = append(queued, edge(edgeBusy, i%2 == 1))
	}
	if n := len(srv.edges); n != cap(srv.edges) {
		t.Fatalf("the writer took %d more edges from a socket the client was not reading: "+
			"it was not parked, so nothing was tested", cap(srv.edges)-n)
	}
	// Dropped, all of these, since the queue is full: what the client is
	// told about them comes from the state, once it reads again. The last
	// queued busy edge is OFF, so the state has something to tell of both
	// kinds.
	edge(edgeBusy, false)
	edge(edgePTT, true)
	edge(edgePTT, false)
	edge(edgeBusy, true)
	srv.mu.Lock()
	lost := srv.edgesLost
	srv.mu.Unlock()
	if !lost {
		t.Fatal("no edge was dropped behind a full queue, so the catch-up was not tested")
	}
	t.Logf("%d octets filled the socket", filled)

	// What was queued, in order, then the last word on each: busy, and the
	// transmitter released. The PTT ON went with the rest that were dropped,
	// and is not owed: by the time the client reads, the transmitter is not
	// keyed.
	want := append(queued, "BUSY ON", "PTT OFF")
	if got := radioLines(c, r, time.Second); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after catching up, the client read\n%v\nwant\n%v", got, want)
	}
}

// A data client that has stopped reading must not hold up PTT OFF on a
// healthy command client. The edges used to be written by the goroutine that
// also writes received data, which waits up to dataWait on a stalled data
// client, and a host that keys its own rig on PTT ON keeps it keyed until it
// reads the OFF: measured, 2.7 s late with dataWait at 3 s.
func TestPTTOffIsNotHeldBehindADataWrite(t *testing.T) {
	sess := newFakeSession()
	sess.setState(arq.StateConnected)
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) {
		s.dataWait = 3 * time.Second
		srv = s
	})
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)
	d := dialData(t, port)
	defer d.Close()
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.dataConn != nil
	}, "the data connection to be registered")

	// Far more than the two socket buffers hold at their defaults, so the
	// write parks without shrinking either.
	sess.emit(arq.Event{Kind: arq.EventData, Data: bytes.Repeat([]byte{'a'}, 32<<20)})
	time.Sleep(300 * time.Millisecond)

	srv.SetPTT(true)
	srv.SetPTT(false)
	t0 := time.Now()
	_ = c.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("PTT OFF never arrived: %v", err)
		}
		if strings.TrimSuffix(line, "\r") == "PTT OFF" {
			break
		}
	}
	if late := time.Since(t0); late > time.Second {
		t.Errorf("PTT OFF reached a healthy command client %s late, behind a write to a stalled data client",
			late.Round(time.Millisecond))
	}
}
