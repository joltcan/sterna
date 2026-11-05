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
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(4096)
	}
	send(t, c, "VERSION")
	readLine(t, r)

	// Far more notification octets than the two socket buffers hold, with
	// nothing reading them: a million edges is about 8 MB. Bounded in time
	// as well, because the server's own write gives up after 5 s of a client
	// not reading, and this test is about the client that reads again.
	stop := time.Now().Add(2 * time.Second)
	n := 0
	for ; n < 1_000_000 && time.Now().Before(stop); n++ {
		t0 := time.Now()
		srv.SetBusy(n%2 == 0)
		if d := time.Since(t0); d > 500*time.Millisecond {
			t.Fatalf("busy edge %d waited %s for a client that was not reading", n, d)
		}
	}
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
	if tcp, ok := d.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(4096)
	}
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.dataConn != nil
	}, "the data connection to be registered")

	// Far more than the two socket buffers hold, so the write parks.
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
