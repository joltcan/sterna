package tnc

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// snLinesForBlocks delivers n received data blocks to a server and returns
// the SN lines the command client was sent for them. A general call heard
// afterwards marks the end: events are turned into lines in order, so every
// line a block produced is ahead of that one.
func snLinesForBlocks(t *testing.T, sess *fakeSession, c net.Conn, r *bufio.Reader, d net.Conn, n int) []string {
	t.Helper()
	for range n {
		sess.emit(arq.Event{Kind: arq.EventData, Data: []byte("block")})
	}
	sess.emit(arq.Event{Kind: arq.EventCQ, Peer: "W1AW", Bandwidth: "NARROW"})
	// The data client reads what it is sent, as a real one does: a write the
	// client never takes would end the session instead.
	go io.Copy(io.Discard, d)

	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	var sn []string
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("reading the command socket: %v (SN lines so far: %v)", err, sn)
		}
		line = strings.TrimSuffix(line, "\r")
		if line == "CQFRAME W1AW NARROW" {
			return sn
		}
		if strings.HasPrefix(line, "SN ") {
			sn = append(sn, line)
		}
	}
}

// The published command document: with CHAT ON the modem sends the S/N of
// each data block it receives. This server sent SN only on a change of 1 dB
// and at most every 10 s, so a client written to the document saw one figure
// where it expected one per block.
func TestChatOnReportsSNForEveryReceivedBlock(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	d := dialData(t, port)
	defer d.Close()

	send(t, c, "CHAT ON")
	expect(t, r, "OK")

	got := snLinesForBlocks(t, sess, c, r, d, 3)
	// 21.4 dB in band on the 50-carrier profile is 11.3 dB over the whole
	// sample band, the figure the SN query reports.
	if len(got) != 3 {
		t.Fatalf("3 blocks received with CHAT ON gave %d SN lines %v, want 3", len(got), got)
	}
	for _, line := range got {
		if line != "SN 11.3" {
			t.Errorf("SN line = %q, want the query's own figure, SN 11.3", line)
		}
	}

	// CHAT OFF ends it: the damped notification is all that is left, and an
	// unchanged figure does not produce one.
	send(t, c, "CHAT OFF")
	expect(t, r, "OK")
	if got := snLinesForBlocks(t, sess, c, r, d, 3); len(got) != 0 {
		t.Errorf("3 blocks received after CHAT OFF gave SN lines %v, want none", got)
	}
}

// Without CHAT ON nothing changes: a block is not a reason to send SN, and
// LISTEN ON is not CHAT ON.
func TestWithoutChatOnABlockSendsNoSN(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	d := dialData(t, port)
	defer d.Close()

	send(t, c, "LISTEN ON")
	expect(t, r, "OK")
	if got := snLinesForBlocks(t, sess, c, r, d, 3); len(got) != 0 {
		t.Errorf("3 blocks received with CHAT never turned on gave SN lines %v, want none", got)
	}
}

// A block with no measurement behind it is reported with no line, not with a
// stale or invented figure: the SN query answers WRONG in the same state.
func TestChatOnSendsNoSNWithoutAFreshMeasurement(t *testing.T) {
	for name, src := range map[string]*fakePath{
		"never measured": {},
		"stale":          {has: true, age: 5 * time.Minute, rep: freshFakePath().rep},
	} {
		sess := newFakeSession()
		port := startWithPath(t, sess, false, "", src)
		c, r := dialCmd(t, port)
		d := dialData(t, port)

		send(t, c, "CHAT ON")
		expect(t, r, "OK")
		if got := snLinesForBlocks(t, sess, c, r, d, 2); len(got) != 0 {
			t.Errorf("%s: SN lines %v, want none", name, got)
		}
		c.Close()
		d.Close()
	}
}

// CHAT ON belongs to the client that sent it, as LISTEN ON does. The next
// client has not asked for a line per block and is not sent one.
func TestChatOnDoesNotOutliveItsClient(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "CHAT ON")
	expect(t, r, "OK")
	c.Close()
	waitFor(t, func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		n := len(sess.listenCalls)
		return n >= 2 && !sess.listenCalls[n-1]
	}, "the first client's listening to be released")

	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	d := dialData(t, port)
	defer d.Close()
	send(t, c2, "MYCALL SM0ABC")
	expect(t, r2, "OK")
	if got := snLinesForBlocks(t, sess, c2, r2, d, 3); len(got) != 0 {
		t.Errorf("a client that never sent CHAT ON was sent SN lines %v", got)
	}
}

// A client is also gone when another takes the port from it, and that client
// stays connected until it is pushed off: the one that displaced it has not
// asked for a line per block either. Found in review: the first client's
// CHAT ON was cleared only when it closed, so a second client that sent
// nothing but MYCALL was sent an SN line for every block. The answering is
// another matter and stays, as LISTEN ON's does: a client reconnecting over
// its own dead connection must not leave the station deaf.
func TestChatOnDoesNotPassToTheClientThatDisplacesIt(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "CHAT ON")
	expect(t, r, "OK")

	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	d := dialData(t, port)
	defer d.Close()
	send(t, c2, "MYCALL SM0ABC")
	expect(t, r2, "OK")
	if got := snLinesForBlocks(t, sess, c2, r2, d, 3); len(got) != 0 {
		t.Errorf("a client that never sent CHAT ON was sent SN lines %v", got)
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	for _, on := range sess.listenCalls {
		if !on {
			t.Errorf("displacing the client stopped the station answering: SetListen calls %v", sess.listenCalls)
			break
		}
	}
}
