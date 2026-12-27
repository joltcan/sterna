package tnc

import (
	"bytes"
	"fmt"
	"net"
	"testing"
	"time"
)

func dialData(t *testing.T, port int) net.Conn {
	t.Helper()
	d, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port+1))
	if err != nil {
		t.Fatalf("data port is not listening: %v", err)
	}
	return d
}

func (f *fakeSession) sendState() (calls, bytes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sendCalls, f.sentBytes
}

// BUFFER counts what the modem holds that the link layer has not been handed
// yet. The fake link layer's Outbound is always 0, like the real one's in the
// moment before a request is served, so everything BUFFER reports here is
// what the host interface itself is holding.
func TestBufferCountsDataTheLinkLayerHasNotBeenHanded(t *testing.T) {
	sess := newFakeSession()
	hold := make(chan struct{})
	sess.mu.Lock()
	sess.sendHold = hold
	sess.mu.Unlock()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	d := dialData(t, port)
	defer d.Close()

	if _, err := d.Write([]byte("hello over the air")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { calls, _ := sess.sendState(); return calls == 1 }, "the chunk to reach Send")
	// The query and the unsolicited report are the same line, and either
	// may come first; both must say the same thing.
	send(t, c, "BUFFER")
	awaitLine(t, c, r, "BUFFER 18")

	close(hold)
	waitFor(t, func() bool { _, n := sess.sendState(); return n == 18 }, "the chunk to be carried")
	// Reported unsolicited once it changes, as clients that block on it
	// need.
	awaitLine(t, c, r, "BUFFER 0")
}

// awaitLine reads until a line equal to want arrives, failing after three
// seconds without one.
func awaitLine(t *testing.T, c net.Conn, r interface{ ReadString(byte) (string, error) }, want string) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	var seen []string
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("no %q (read %q): %v", want, seen, err)
		}
		if line = line[:len(line)-1]; line == want {
			return
		}
		seen = append(seen, line)
	}
}

// The case that lost data. The host interface hands the link layer one
// 4096-octet read at a time, and the link layer's own count covered only the
// chunk it was carrying, so between two chunks BUFFER read 0 with the rest of
// a write still waiting. sterna connect -send took that 0 as drained, hung up,
// and the tail of the file was discarded. Here every chunk takes a while to
// carry, and BUFFER is watched throughout: it may read 0 only once everything
// has gone.
func TestBufferNeverReadsZeroBetweenChunks(t *testing.T) {
	sess := newFakeSession()
	sess.mu.Lock()
	sess.sendDelay = 2 * time.Millisecond
	sess.mu.Unlock()
	port, srv := startWithServer(t, sess)
	d := dialData(t, port)
	defer d.Close()

	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB, sixteen chunks
	if _, err := d.Write(payload); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { calls, _ := sess.sendState(); return calls > 0 }, "the first chunk to reach Send")
	deadline := time.Now().Add(10 * time.Second)
	for {
		v := srv.buffered()
		_, carried := sess.sendState()
		if v == 0 {
			if carried < len(payload) {
				t.Fatalf("BUFFER read 0 with %d of %d octets still to carry", len(payload)-carried, len(payload))
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("BUFFER still reads %d with everything carried", v)
		}
	}
}

// A client that has taken the command port over is told BUFFER without
// asking, 0 when nothing is queued: clients block on this line, and one that
// waited for a change before its first write would wait for ever. It holds
// for the next client too, because the suppression of repeated values is
// reset when a client takes over. docs/TNC.md promises both; nothing pinned
// either.
//
// Taking over is the point at which lines start: a connection is sent
// nothing until it has sent its first command (or has stayed silent for
// firstCommandWait), so that something which is not a client cannot push the
// working client off. The first version of this test read before writing and
// timed out, which is how that came to be written down in docs/TNC.md.
func TestANewClientIsToldBufferWithoutAsking(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)

	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SM0ABC")
	awaitLine(t, c, r, "BUFFER 0")
	c.Close()

	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	send(t, c2, "MYCALL SM0ABC")
	awaitLine(t, c2, r2, "BUFFER 0")
}
