package tnc

import (
	"bufio"
	"bytes"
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
// And when the client reads again it is told the current state, even though
// edges it could not take in time were dropped.
func TestAStalledClientDoesNotStallTheRadio(t *testing.T) {
	port, srv := startWithServer(t, newFakeSession())
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	readLine(t, r)

	// Both ends of the socket are bounded, so it fills soon: the server's
	// send buffer, and the client's receive buffer, which Darwin otherwise
	// grows towards 4 MiB as data arrives whether or not anything reads it.
	// Not below a loopback segment, though. At 4 KiB, which this used to
	// set, the edges queued on Linux trickled in with gaps longer than the
	// quiet that ends the read below, and under the race detector the client
	// never heard PTT OFF.
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(256 << 10)
	}
	srv.mu.Lock()
	sc := srv.cmdConn
	srv.mu.Unlock()
	if tcp, ok := sc.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(16 << 10)
	}

	// Edges until the writer is parked on a full socket, which is the hung
	// client this is about. Only that makes it a test: with room in the
	// socket the writer keeps up and nothing here could ever wait. A count
	// of edges says nothing about it, because the queue drops what the
	// writer cannot take: a million edges once ended in a tenth of a second
	// with room to spare, and a loop that never paused starved the writer
	// of the lock it shares with SetBusy for 20 s. So the queue is kept
	// full and the writer given the time to empty it, and a queue that has
	// stayed full for 50 ms has a writer that cannot. Stopped then, because
	// the server's own write gives up after 5 s of a client not reading, and
	// this test is about the client that reads again.
	giveUp := time.Now().Add(20 * time.Second)
	n := 0
	var fullSince time.Time
	for {
		if time.Now().After(giveUp) {
			t.Fatalf("after %d busy edges the server's writer was still keeping up: "+
				"the socket never filled, so nothing was tested", n)
		}
		if len(srv.edges) < cap(srv.edges) {
			fullSince = time.Time{}
			t0 := time.Now()
			srv.SetBusy(n%2 == 0)
			if d := time.Since(t0); d > 500*time.Millisecond {
				t.Fatalf("busy edge %d waited %s for a client that was not reading", n, d)
			}
			n++
			continue
		}
		if fullSince.IsZero() {
			fullSince = time.Now()
		} else if time.Since(fullSince) >= 50*time.Millisecond {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// Dropped, all three, since the queue is full: what the client is told
	// about them comes from the state, once it reads again.
	srv.SetPTT(true)
	srv.SetPTT(false)
	// The last word on each: busy, and the transmitter released.
	srv.SetBusy(true)
	t.Logf("%d busy edges reported to a client that was not reading", n)

	got := radioLines(c, r, time.Second)
	lastBusy, lastPTT := "", ""
	for _, l := range got {
		if strings.HasPrefix(l, "BUSY ") {
			lastBusy = l
		} else {
			lastPTT = l
		}
	}
	if lastBusy != "BUSY ON" || lastPTT != "PTT OFF" {
		t.Fatalf("after catching up, the client last heard %q and %q; want BUSY ON and PTT OFF "+
			"(%d radio lines read)", lastBusy, lastPTT, len(got))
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
