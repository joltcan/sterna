package tnc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// nextLine is the next line that is not one of the lines the server sends
// on its own clock (BUFFER, SN, IAMALIVE) or around a general call (PENDING,
// CANCELPENDING), which arrive between a test's own replies whenever they
// are due.
func nextLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	for {
		line := readLine(t, r)
		if strings.HasPrefix(line, "BUFFER ") || strings.HasPrefix(line, "SN ") || line == "IAMALIVE" ||
			line == "PENDING" || line == "CANCELPENDING" {
			continue
		}
		return line
	}
}

func want(t *testing.T, r *bufio.Reader, line string) {
	t.Helper()
	if got := nextLine(t, r); got != line {
		t.Fatalf("got %q, want %q", got, line)
	}
}

// quiet proves nothing else was written before now: VERSION is answered
// after everything already on its way.
func quiet(t *testing.T, c net.Conn, r *bufio.Reader) {
	t.Helper()
	send(t, c, "VERSION")
	if got := nextLine(t, r); !strings.HasPrefix(got, "VERSION ") {
		t.Fatalf("an unexpected line: %q", got)
	}
}

func datagramClient(t *testing.T, sess *fakeSession, monitor bool) (net.Conn, *bufio.Reader) {
	t.Helper()
	port := start(t, sess, monitor)
	c, r := dialCmd(t, port)
	t.Cleanup(func() { c.Close() })
	send(t, c, "DATAGRAM ON")
	want(t, r, "OK")
	return c, r
}

func (f *fakeSession) datagramCounts() (asked int, sent [][]byte, switched []bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.datagramAsked, append([][]byte(nil), f.datagramSent...), append([]bool(nil), f.datagramSwitch...)
}

// The whole exchange: the opt-in, a send answered OK and then with exactly
// one outcome naming the client's reference, and the content that reaches
// the link layer.
func TestADatagramIsAnsweredOKAndThenWithOneOutcome(t *testing.T) {
	sess := newFakeSession()
	sess.datagramHold = make(chan struct{})
	c, r := datagramClient(t, sess, false)
	if _, _, sw := sess.datagramCounts(); len(sw) == 0 || !sw[len(sw)-1] {
		t.Fatalf("DATAGRAM ON did not reach the link layer: %v", sw)
	}

	send(t, c, "DATAGRAM 2 aGk= m1")
	// OK at once, before the transmission: the send is still parked.
	want(t, r, "OK")
	quiet(t, c, r)
	// Switched off with the datagram still in flight: its outcome is owed
	// all the same, since the send was answered OK.
	send(t, c, "DATAGRAM OFF")
	want(t, r, "OK")
	close(sess.datagramHold)
	want(t, r, "DATAGRAM SENT m1")
	quiet(t, c, r)
	// Which is what the document's heading over the three lines has to
	// say: it once gave all three as written only with DATAGRAM ON in
	// force, against its own DATAGRAM OFF row and this.
	doc, err := os.ReadFile("../../docs/TNC.md")
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(doc)), " ")
	if strings.Contains(flat, "only to a client with `DATAGRAM ON` in force") ||
		!strings.Contains(flat, "exactly once, also after `DATAGRAM OFF`") {
		t.Error("docs/TNC.md does not say over its modem-to-host lines that an outcome is written also after DATAGRAM OFF")
	}
	if _, sent, _ := sess.datagramCounts(); len(sent) != 1 || !bytes.Equal(sent[0], []byte{2, 'h', 'i'}) {
		t.Fatalf("the link layer was asked to send %v; want kind 2 and the content hi", sent)
	}

	send(t, c, "DATAGRAM 2 aGk= m2")
	want(t, r, "WRONG")
	if _, _, sw := sess.datagramCounts(); sw[len(sw)-1] {
		t.Errorf("DATAGRAM OFF did not reach the link layer: %v", sw)
	}
}

// Each way the link layer refuses or fails a datagram, and the word the
// client is given for it. No text of the error reaches the socket.
func TestEveryDatagramFailureHasItsReason(t *testing.T) {
	ranLate := func(reason error) error { return fmt.Errorf("%w: found in the run loop: %w", reason, arq.ErrNotKeyed) }
	cases := []struct {
		name     string
		refuse   error // at admission
		fail     error // from the send
		wantWord string
	}{
		{"during a session", arq.ErrDatagramBusy, nil, "BUSY"},
		{"inside the interval", fmt.Errorf("%w: 12s to go", arq.ErrDatagramRate), nil, "RATE"},
		{"over the cap", arq.ErrDatagramTooLong, nil, "TOOLONG"},
		{"does not fit the waveform", nil, ranLate(arq.ErrDatagramTooLong), "TOOLONG"},
		{"a call was answered meanwhile", nil, ranLate(arq.ErrDatagramBusy), "BUSY"},
		{"the channel never cleared", nil, fmt.Errorf("radio: channel busy for 30s: %w", arq.ErrNotKeyed), "NOTKEYED"},
		{"failed after keying", nil, errors.New("radio: keying transmitter:\rDATAGRAM SENT x"), "TXERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := newFakeSession()
			sess.datagramRefuse, sess.datagramErr = tc.refuse, tc.fail
			c, r := datagramClient(t, sess, false)
			send(t, c, "DATAGRAM 2 aGk= ref.1_A-z")
			want(t, r, "OK")
			want(t, r, "DATAGRAM FAILED ref.1_A-z "+tc.wantWord)
			quiet(t, c, r)
		})
	}
	// Every reason the documents list is one of the words above or MONITOR,
	// which the next test produces.
	if got := strings.Join(datagramReasons, " "); got != "BUSY MONITOR NOTKEYED RATE TOOLONG TXERROR" {
		t.Errorf("the reasons are %q", got)
	}
}

// Under -monitor the opt-in works, because receiving is what such a station
// is for and WRONG to it is how a host finds a modem without datagrams; a
// send is answered OK and failed with MONITOR, and the link layer is not
// asked.
func TestADatagramUnderMonitorIsFailedNotSent(t *testing.T) {
	sess := newFakeSession()
	c, r := datagramClient(t, sess, true)
	send(t, c, "DATAGRAM 2 aGk= m1")
	want(t, r, "OK")
	want(t, r, "DATAGRAM FAILED m1 MONITOR")
	quiet(t, c, r)
	if asked, _, _ := sess.datagramCounts(); asked != 0 {
		t.Fatalf("the link layer was asked for %d datagrams on a monitor-only station", asked)
	}
	// And it still receives.
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	if got := nextLine(t, r); !strings.HasPrefix(got, "DATAGRAM RX N0PEER 2 ") {
		t.Fatalf("a monitor station reported %q", got)
	}
}

// A line that is not a well-formed send is WRONG: nothing follows it, and
// the link layer is not asked. One spelling per kind and one per content,
// so that two implementations of these lines accept the same ones.
func TestAMalformedDatagramLineIsWrong(t *testing.T) {
	sess := newFakeSession()
	c, r := datagramClient(t, sess, false)
	ref33 := strings.Repeat("a", 33)
	for _, line := range []string{
		"DATAGRAM",
		"DATAGRAM on",
		"DATAGRAM ON OFF",
		"DATAGRAM 2 aGk=", // no reference
		"DATAGRAM 2 aGk= m1 extra",
		"DATAGRAM 2 aGk= " + ref33,
		"DATAGRAM 2 aGk= a/b",
		"DATAGRAM 2 aGk= a:b",
		"DATAGRAM 2 aGk= é",
		"DATAGRAM +2 aGk= m1",
		"DATAGRAM 02 aGk= m1",
		"DATAGRAM 002 aGk= m1",
		"DATAGRAM -0 aGk= m1",
		"DATAGRAM 2.0 aGk= m1",
		"DATAGRAM 0x2 aGk= m1",
		"DATAGRAM 256 aGk= m1",
		"DATAGRAM 2000 aGk= m1",
		// Kinds this station does not send: reserved, unassigned, private.
		"DATAGRAM 0 aGk= m1",
		"DATAGRAM 1 aGk= m1",
		"DATAGRAM 3 aGk= m1",
		"DATAGRAM 240 aGk= m1",
		"DATAGRAM 255 aGk= m1",
		"DATAGRAM 2 aGl= m1",  // non-zero trailing bits: not canonical
		"DATAGRAM 2 aGk m1",   // no padding
		"DATAGRAM 2 aGk== m1", // too much
		"DATAGRAM 2 = m1",
		"DATAGRAM 2 a-_= m1", // the URL alphabet
		"DATAGRAM 2 aG\tk= m1",
	} {
		send(t, c, line)
		if got := nextLine(t, r); got != "WRONG" {
			t.Fatalf("%q answered %q; want WRONG", line, got)
		}
	}
	quiet(t, c, r)
	if asked, _, _ := sess.datagramCounts(); asked != 0 {
		t.Fatalf("the link layer was asked for %d datagrams by malformed lines", asked)
	}
	// The forms that are taken, at the edges.
	for _, line := range []string{
		"DATAGRAM 2 AA== 0",
		"DATAGRAM 2 aGk= " + ref33[:32],
		"DATAGRAM 2 aGk= A-Z.a_z-09",
	} {
		send(t, c, line)
		want(t, r, "OK")
		if got := nextLine(t, r); !strings.HasPrefix(got, "DATAGRAM SENT ") {
			t.Fatalf("%q came to %q", line, got)
		}
	}
}

func TestDatagramKindIsReadOneWay(t *testing.T) {
	for tok, v := range map[string]int{"0": 0, "2": 2, "9": 9, "10": 10, "99": 99, "100": 100, "255": 255} {
		if got, ok := datagramKind(tok); !ok || int(got) != v {
			t.Errorf("datagramKind(%q) = %d, %v", tok, got, ok)
		}
	}
	for _, tok := range []string{"", "00", "01", "256", "999", "1000", "+1", "-1", " 1", "1 ", "1e1", "２"} {
		if got, ok := datagramKind(tok); ok {
			t.Errorf("datagramKind(%q) = %d; want it refused", tok, got)
		}
	}
}

// The content field, on its own: padded, canonical, the standard alphabet,
// and not empty. An empty token cannot arrive as a field of a line, so
// that refusal is shown here.
func TestDatagramContentIsReadOneWay(t *testing.T) {
	for tok, v := range map[string]string{"aGk=": "hi", "AA==": "\x00", "aGVsbG8=": "hello", "////": "\xff\xff\xff"} {
		if got, ok := datagramContent(tok); !ok || string(got) != v {
			t.Errorf("datagramContent(%q) = %q, %v", tok, got, ok)
		}
	}
	for _, tok := range []string{"", "=", "====", "aGk", "aGl=", "aGk==", "a-_=", "aGk=\n", "aG k="} {
		if got, ok := datagramContent(tok); ok {
			t.Errorf("datagramContent(%q) = %q; want it refused", tok, got)
		}
	}
}

// A send without the opt-in is WRONG, so a client that never sends
// DATAGRAM ON is never written a DATAGRAM line of any kind: not an outcome,
// and not what another station sent.
func TestWithoutTheOptInThereIsNoDatagramLine(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "DATAGRAM 2 aGk= m1")
	want(t, r, "WRONG")
	for i := 0; i < 3; i++ {
		sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	}
	waitFor(t, func() bool { return len(sess.datagrams) == 0 }, "the server to take the datagrams off the lane")
	// Handed to the pump one at a time: one more command round trip after
	// the lane is empty and the last of them has been dealt with.
	quiet(t, c, r)
	quiet(t, c, r)
	if asked, _, _ := sess.datagramCounts(); asked != 0 {
		t.Fatalf("the link layer was asked for a datagram without the opt-in")
	}
}

// What another station sent reaches the client as the two words and four
// fields, whatever the content is: line ends, spaces, a NUL, a whole forged line. The content
// comes back out of the token octet for octet.
func TestAReceivedDatagramIsAlwaysTheSameSixTokens(t *testing.T) {
	sess := newFakeSession()
	c, r := datagramClient(t, sess, false)
	_ = c
	contents := [][]byte{
		[]byte("hi"),
		[]byte("\rDATAGRAM SENT m1\rCONNECTED N0EVIL N0CALL NARROW\r"),
		[]byte("a b\tc\nd"),
		{0x00},
		bytes.Repeat([]byte{0xFF}, arq.DatagramMaxReceive),
		// Octets whose token begins HTTP/, the shape a command line is
		// closed for: written out, it is one field among five.
		{0x1D, 0x34, 0xCF, 0xFF},
	}
	for i, content := range contents {
		src := "N0PEER"
		kind := uint8(2)
		if i == 2 {
			src, kind = "ÅÄÖ-7", 255
		}
		sess.datagrams <- arq.Datagram{Source: src, Kind: kind, Content: content}
		line := nextLine(t, r)
		f := strings.Split(line, " ")
		if len(f) != 6 || f[0] != "DATAGRAM" || f[1] != "RX" {
			t.Fatalf("content %q was reported as %q: not DATAGRAM RX and four fields", content, line)
		}
		if f[2] != src || f[3] != fmt.Sprint(kind) {
			t.Errorf("reported from %q kind %q; sent by %q with kind %d", f[2], f[3], src, kind)
		}
		got, err := base64.StdEncoding.Strict().DecodeString(f[5])
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("the token %q decodes to %q (%v); the content was %q", f[5], got, err, content)
		}
		// The stock test server has a fresh measurement: the SN figure.
		if f[4] != snrNow() {
			t.Errorf("the signal-to-noise field is %q; the SN line would say %q", f[4], snrNow())
		}
		if i == 4 {
			// The longest line there can be for a ten-character callsign;
			// with the longest callsign it is 249 octets more.
			if n := len(line) + 1 + 255 - len(src); n >= 900 {
				t.Errorf("the longest DATAGRAM RX line is %d octets; docs/TNC.md says under 900", n)
			}
			if len(f[5]) != 564 {
				t.Errorf("%d octets of content are a token of %d characters; docs/TNC.md says 564", len(content), len(f[5]))
			}
		}
	}
	if tok := base64.StdEncoding.EncodeToString(contents[5]); !strings.HasPrefix(tok, "HTTP/") {
		t.Fatalf("the HTTP case encodes to %q", tok)
	}
	// A source the link layer would never hand over is not reported at all.
	sess.datagrams <- arq.Datagram{Source: "", Kind: 2, Content: []byte("x")}
	sess.datagrams <- arq.Datagram{Source: "N0 PEER", Kind: 2, Content: []byte("x")}
	sess.datagrams <- arq.Datagram{Source: "N0LAST", Kind: 2, Content: []byte("x")}
	if got := nextLine(t, r); !strings.HasPrefix(got, "DATAGRAM RX N0LAST ") {
		t.Fatalf("after two datagrams with no usable source: %q", got)
	}
}

// With no measurement younger than a minute the field is a dash, and it is
// still there: the content is always the last of six tokens.
func TestAReceivedDatagramWithNoMeasurementSaysSo(t *testing.T) {
	sess := newFakeSession()
	port := startWithPath(t, sess, false, "", &fakePath{})
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "DATAGRAM ON")
	want(t, r, "OK")
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	want(t, r, "DATAGRAM RX N0PEER 2 - aGk=")
}

// A send line whose token begins HTTP/ is a datagram, not a browser: the
// reference is the last field, so the screen that closes a connection for a
// last field shaped like an HTTP version does not see the content.
func TestADatagramWhoseTokenLooksLikeHTTPIsCarried(t *testing.T) {
	sess := newFakeSession()
	c, r := datagramClient(t, sess, false)
	send(t, c, "DATAGRAM 2 HTTP/w== m1")
	want(t, r, "OK")
	want(t, r, "DATAGRAM SENT m1")
	if _, sent, _ := sess.datagramCounts(); len(sent) != 1 || !bytes.Equal(sent[0], []byte{2, 0x1D, 0x34, 0xCF, 0xFF}) {
		t.Fatalf("the link layer was asked to send %x", sent)
	}
}

// A datagram is failed BUSY at once, and the link layer not asked, while a
// general call or a call of this station's is with it: the link layer
// serves one request at a time and would give the datagram back five
// seconds later.
func TestADatagramBehindThisStationsOwnCallIsBusy(t *testing.T) {
	t.Run("a general call", func(t *testing.T) {
		sess := newFakeSession()
		sess.holdCQ(true)
		c, r := datagramClient(t, sess, false)
		send(t, c, "CQFRAME N0CALL NARROW")
		want(t, r, "OK")
		send(t, c, "DATAGRAM 2 aGk= m1")
		want(t, r, "OK")
		want(t, r, "DATAGRAM FAILED m1 BUSY")
		sess.holdCQ(false)
		if asked, _, _ := sess.datagramCounts(); asked != 0 {
			t.Fatal("the link layer was asked for a datagram behind a general call")
		}
	})
	t.Run("a call", func(t *testing.T) {
		sess := newFakeSession()
		sess.mu.Lock()
		sess.holdCall = true
		sess.mu.Unlock()
		c, r := datagramClient(t, sess, false)
		send(t, c, "CONNECT N0CALL W1AW")
		want(t, r, "OK")
		send(t, c, "DATAGRAM 2 aGk= m1")
		want(t, r, "OK")
		want(t, r, "DATAGRAM FAILED m1 BUSY")
		if asked, _, _ := sess.datagramCounts(); asked != 0 {
			t.Fatal("the link layer was asked for a datagram behind a call")
		}
	})
}

// A burst of sends is a burst of answers, decided as each line is read:
// here the link layer refuses all but the first, as its gate does, and no
// send is left waiting anywhere.
func TestABurstOfDatagramLinesIsABurstOfAnswers(t *testing.T) {
	sess := newFakeSession()
	c, r := datagramClient(t, sess, false)
	send(t, c, "DATAGRAM 2 aGk= first")
	want(t, r, "OK")
	want(t, r, "DATAGRAM SENT first")
	sess.mu.Lock()
	sess.datagramRefuse = arq.ErrDatagramRate
	sess.mu.Unlock()
	var burst strings.Builder
	const n = 500
	for i := 0; i < n; i++ {
		fmt.Fprintf(&burst, "DATAGRAM 2 aGk= r%d\r", i)
	}
	if _, err := io.WriteString(c, burst.String()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		want(t, r, "OK")
		want(t, r, fmt.Sprintf("DATAGRAM FAILED r%d RATE", i))
	}
	if asked, sent, _ := sess.datagramCounts(); asked != n+1 || len(sent) != 1 {
		t.Fatalf("%d asked and %d sent for %d lines; want every line decided and one sent", asked, len(sent), n+1)
	}
}

// The opt-in is the client's. It ends when the client goes, and when
// another displaces it: the next client is written no datagram until it
// asks, and the outcome of a datagram the old client sent is written to
// nobody, since the new client never chose that reference.
func TestTheDatagramOptInAndOutcomesBelongToTheConnection(t *testing.T) {
	sess := newFakeSession()
	sess.datagramHold = make(chan struct{})
	port := start(t, sess, false)
	old, or := dialCmd(t, port)
	defer old.Close()
	send(t, old, "DATAGRAM ON")
	want(t, or, "OK")
	send(t, old, "DATAGRAM 2 aGk= m1")
	want(t, or, "OK")

	// A second client takes the port over with its first command.
	next, nr := dialCmd(t, port)
	defer next.Close()
	quiet(t, next, nr)
	if _, _, sw := sess.datagramCounts(); sw[len(sw)-1] {
		t.Fatalf("the takeover left the link layer handing datagrams over: %v", sw)
	}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("old")}
	waitFor(t, func() bool { return len(sess.datagrams) == 0 }, "the server to take the datagrams off the lane")
	quiet(t, next, nr)
	quiet(t, next, nr)

	// It opts in itself, and the old client's datagram then comes back.
	send(t, next, "DATAGRAM ON")
	want(t, nr, "OK")
	close(sess.datagramHold)
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	// The only DATAGRAM line the new client is written is the one it asked
	// for: no outcome for m1.
	want(t, nr, "DATAGRAM RX N0PEER 2 "+snrNow()+" aGk=")
	quiet(t, next, nr)
	quiet(t, next, nr)

	// And when it goes, the opt-in goes with it.
	next.Close()
	waitFor(t, func() bool {
		_, _, sw := sess.datagramCounts()
		return len(sw) >= 4 && !sw[len(sw)-1]
	}, "the departure to switch datagrams off")
}

// A client that has been displaced goes on being read: its reader handles
// the lines already in its buffer after the takeover. Those lines must not
// reach the datagram switch or the send, which belong to the connection
// that asked: a late DATAGRAM ON would have the new client, which never
// asked, written a stranger's content, and a late send would be answered to
// it under a reference it did not choose.
//
// The displaced reader is held at a known point, inside a command it has
// already begun, so the takeover falls between two of its lines every time
// and not when a race is won.
func TestADisplacedClientsDatagramLinesAreDropped(t *testing.T) {
	sess := newFakeSession()
	sess.listenHold = make(chan struct{})
	port := start(t, sess, false)
	old, or := dialCmd(t, port)
	defer old.Close()
	send(t, old, "VERSION")
	if got := nextLine(t, or); !strings.HasPrefix(got, "VERSION ") {
		t.Fatalf("got %q", got)
	}
	// One write, so the three lines behind the first are in the reader's
	// buffer while the first is held in the link layer.
	if _, err := old.Write([]byte("LISTEN ON\rDATAGRAM ON\rDATAGRAM 2 aGk= stolen\rLISTEN OFF\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return sess.listenWaiting() == 1 }, "the old client's LISTEN ON to reach the link layer")

	next, nr := dialCmd(t, port)
	defer next.Close()
	quiet(t, next, nr)

	// Let the displaced reader go on; LISTEN OFF is its last line.
	close(sess.listenHold)
	waitFor(t, func() bool { on, _, _ := sess.snapshot(); return len(on) == 2 },
		"the displaced client's buffered lines to be handled; if they never are, this test shows nothing")

	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	waitFor(t, func() bool { return len(sess.datagrams) == 0 }, "the server to take the datagram off the lane")
	// The new client asked for nothing. The OK lines are the answers to the
	// displaced client's two LISTEN commands, which is how every other
	// command of a displaced client has always been answered.
	send(t, next, "VERSION")
	for {
		line := nextLine(t, nr)
		if strings.HasPrefix(line, "VERSION ") {
			break
		}
		if line != "OK" {
			t.Fatalf("the client that took over was written %q", line)
		}
	}
	asked, _, sw := sess.datagramCounts()
	if asked != 0 {
		t.Errorf("a displaced client's datagram reached the link layer %d times", asked)
	}
	if len(sw) == 0 || sw[len(sw)-1] {
		t.Errorf("the link layer was left handing datagrams over for a client that never asked: %v", sw)
	}
	for _, on := range sw {
		if on {
			t.Errorf("a displaced client's DATAGRAM ON reached the link layer: %v", sw)
		}
	}
}

// A DATAGRAM ON and a takeover are each two steps, the opt-in and telling
// the link layer, and the two pairs do not interleave. If they could, a
// client's DATAGRAM ON that had been decided before it was displaced could
// tell the link layer after the takeover had told it to stop, and leave it
// queueing datagrams for a client that never asked: content held, and the
// lane's eight places taken, for nobody.
//
// The old client's DATAGRAM ON is parked on its way into the link layer and
// a second client takes over meanwhile. The takeover is given a moment in
// which to tell the link layer first; done in one step with the opt-in, it
// cannot, however long it is given.
func TestADatagramSwitchAndATakeoverDoNotInterleave(t *testing.T) {
	sess := newFakeSession()
	sess.datagramOnHold = make(chan struct{})
	port := start(t, sess, false)
	old, _ := dialCmd(t, port)
	defer old.Close()
	send(t, old, "DATAGRAM ON")
	waitFor(t, func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.datagramOnBegun == 1
	}, "DATAGRAM ON to be on its way into the link layer")
	_, _, before := sess.datagramCounts()

	next, nr := dialCmd(t, port)
	defer next.Close()
	send(t, next, "VERSION")
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if _, _, sw := sess.datagramCounts(); len(sw) > len(before) {
			break
		}
	}
	close(sess.datagramOnHold)
	if got := nextLine(t, nr); !strings.HasPrefix(got, "VERSION ") {
		t.Fatalf("the client that took over was written %q", got)
	}
	// The takeover is complete once its client has an answer, and the old
	// client's DATAGRAM ON once the link layer has recorded it.
	waitFor(t, func() bool {
		_, _, sw := sess.datagramCounts()
		for _, on := range sw {
			if on {
				return true
			}
		}
		return false
	}, "the parked DATAGRAM ON to reach the link layer")
	_, _, sw := sess.datagramCounts()
	if len(sw) == 0 || sw[len(sw)-1] {
		t.Fatalf("the link layer was last told %v; it is handing datagrams over for a client that never asked", sw)
	}
	sess.datagrams <- arq.Datagram{Source: "N0PEER", Kind: 2, Content: []byte("hi")}
	waitFor(t, func() bool { return len(sess.datagrams) == 0 }, "the server to take the datagram off the lane")
	quiet(t, next, nr)
}

// snrNow is the figure the stock test server's SN line gives.
func snrNow() string {
	rep := freshFakePath().rep
	return fmt.Sprintf("%.1f", rep.SNRdB-rep.WidebandGapDB)
}

// tearingConn is a command client's connection as the server sees it when
// the client has stopped reading: a write goes through whole, or, when told
// to, in part and then times out, or not at all. What got through is kept,
// as the client would read it when it came back.
type tearingConn struct {
	net.Conn
	mu     sync.Mutex
	got    bytes.Buffer
	tear   bool // the next write gets half its octets through
	tearAt int  // or this many, where it is set
	stall  bool // the next write gets none through
	closed bool
	// during runs in the middle of a write that tears: after the half that
	// gets through and before the write returns, with the connection free
	// for another writer, as a socket is.
	during func()
}

func (c *tearingConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return 0, net.ErrClosed
	case c.stall:
		c.stall = false
		return 0, os.ErrDeadlineExceeded
	case c.tear:
		c.tear = false
		n := len(b) / 2
		if c.tearAt != 0 {
			n = c.tearAt
		}
		c.got.Write(b[:n])
		if c.during != nil {
			c.mu.Unlock()
			c.during()
			c.mu.Lock()
		}
		return n, os.ErrDeadlineExceeded
	}
	return c.got.Write(b)
}
func (c *tearingConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}
func (c *tearingConn) SetWriteDeadline(time.Time) error { return nil }

// writeOnWarn is a log that does something each time a warning is logged.
type writeOnWarn struct{ do func() }

func (writeOnWarn) Enabled(context.Context, slog.Level) bool { return true }
func (h writeOnWarn) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.do()
	}
	return nil
}
func (h writeOnWarn) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h writeOnWarn) WithGroup(string) slog.Handler      { return h }

// A client that stopped reading is never handed a line made of two. A
// DATAGRAM line that reaches the socket in part closes the connection, so
// what the client reads when it comes back is whole lines and then the end
// of the stream. Left open, as the connection is for every other line, the
// next line written continued the cut one, and a token cut short followed
// by IAMALIVE is still base64: content nobody sent.
//
// On a stand-in for the socket, because whether a write that does not fit
// goes through in part is the operating system's choice: against a real
// client on macOS, 944 writes to a full socket in a row put nothing through.
func TestADatagramLineWrittenInPartClosesTheConnection(t *testing.T) {
	// Content that is made of the words a line could be continued with.
	content := func(i int) []byte {
		return bytes.Repeat([]byte{byte(i), 'I', 'A', 'M', 'A', 'L', 'I', 'V', 'E'}, arq.DatagramMaxReceive/9)
	}
	newServer := func() (*Server, *tearingConn) {
		srv := New(DefaultConfig(), newFakeSession(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		conn := &tearingConn{}
		srv.cmdConn, srv.datagramConn = conn, conn
		return srv, conn
	}
	rx := func(srv *Server, i int) {
		srv.replyDatagram(arq.Datagram{Source: "N0PEER", Kind: 2, Content: content(i)})
	}
	// check reads what got through as a client would: every terminated line
	// is a DATAGRAM RX line carrying content that was sent, and it returns
	// how many there were and what was left without a terminator.
	check := func(t *testing.T, conn *tearingConn) (whole int, rest string) {
		t.Helper()
		conn.mu.Lock()
		defer conn.mu.Unlock()
		lines := strings.Split(conn.got.String(), "\r")
		for _, line := range lines[:len(lines)-1] {
			f := strings.Split(line, " ")
			if len(f) != 6 || f[0] != "DATAGRAM" || f[1] != "RX" || f[2] != "N0PEER" || f[3] != "2" || f[4] != "-" {
				t.Fatalf("the client read %.60q...: not one DATAGRAM RX line", line)
			}
			got, err := base64.StdEncoding.Strict().DecodeString(f[5])
			if err != nil || len(got) == 0 || !bytes.Equal(got, content(int(got[0]))) {
				t.Fatalf("the client read a token that decodes to content nobody sent (%v, %d octets)", err, len(got))
			}
			whole++
		}
		return whole, lines[len(lines)-1]
	}

	t.Run("in part", func(t *testing.T) {
		srv, conn := newServer()
		rx(srv, 1)
		rx(srv, 2)
		conn.tear = true
		rx(srv, 3)
		if !conn.closed {
			t.Error("the connection was left open behind a line cut short")
		}
		// What the server writes next, to whoever it believes is there.
		srv.reply("IAMALIVE")
		srv.reply("CONNECTED N0CALL N0PEER NARROW")
		rx(srv, 4)
		srv.replyWhole(conn, datagramSent+" m1")
		whole, rest := check(t, conn)
		if whole != 2 {
			t.Errorf("%d whole lines reached the client; two were written before the cut", whole)
		}
		if rest == "" || !strings.HasPrefix(rest, "DATAGRAM RX N0PEER 2 - ") {
			t.Errorf("the stream ends with %.40q; want the cut line and nothing after it", rest)
		}
	})
	t.Run("while another line is being written", func(t *testing.T) {
		// The keepalive, an event and a command's answer are written by
		// other goroutines. One of them that got its line in between the
		// part write and the close would be the continuation the close is
		// there to prevent. The other writer is started while the cut
		// write is still in the connection and given time to land; with
		// the writes in turn it cannot, however long it is given.
		srv, conn := newServer()
		rx(srv, 1)
		done := make(chan struct{})
		conn.tear = true
		conn.during = func() {
			started := make(chan struct{})
			go func() {
				defer close(done)
				close(started)
				srv.reply("IAMALIVE")
			}()
			<-started
			time.Sleep(50 * time.Millisecond)
		}
		rx(srv, 2)
		<-done
		whole, rest := check(t, conn)
		if whole != 1 || !strings.HasPrefix(rest, "DATAGRAM RX N0PEER 2 - ") || strings.Contains(rest, "IAMALIVE\r") {
			t.Errorf("%d whole lines, then %.40q; want line 1 and the cut line with nothing after it", whole, rest)
		}
	})
	t.Run("closed before anything else is done", func(t *testing.T) {
		// Whatever the server does on finding the line cut, the close comes
		// first. Here its own log line is the occasion for another write,
		// which is the most that can be put between the two from outside.
		conn := &tearingConn{}
		srv := New(DefaultConfig(), newFakeSession(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		srv.log = slog.New(writeOnWarn{func() { srv.reply("IAMALIVE") }})
		srv.cmdConn, srv.datagramConn = conn, conn
		rx(srv, 1)
		conn.tear = true
		rx(srv, 2)
		if whole, rest := check(t, conn); whole != 1 || !strings.HasPrefix(rest, "DATAGRAM RX N0PEER 2 - ") {
			t.Errorf("%d whole lines, then %.40q; want line 1 and the cut line with nothing after it", whole, rest)
		}
	})
	t.Run("the cut line is itself well formed", func(t *testing.T) {
		// What closing cannot do: the cut line is still the last thing in
		// the stream, and cut after a multiple of four characters its
		// token is canonical base64 for content shorter than was sent. A
		// client that took the end of the stream for the end of a line
		// would read it. So the document says a line without its
		// terminator is discarded, and this holds it to that.
		srv, conn := newServer()
		conn.tear, conn.tearAt = true, len("DATAGRAM RX N0PEER 2 - ")+8
		rx(srv, 1)
		_, rest := check(t, conn)
		f := strings.Split(rest, " ")
		got, ok := datagramContent(f[len(f)-1])
		if len(f) != 6 || !ok || bytes.Equal(got, content(1)) {
			t.Fatalf("the stream ends with %q; the case is a whole-looking line with a shorter token", rest)
		}
		doc, err := os.ReadFile("../../docs/TNC.md")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(string(doc)), " "),
			"whatever precedes the end of the stream without one MUST be discarded, a `DATAGRAM` line in particular") {
			t.Error("docs/TNC.md does not tell a client to discard a line that has no carriage return; " +
				"the last line of a closed stream can be a well-formed DATAGRAM line nobody sent")
		}
	})
	t.Run("not at all", func(t *testing.T) {
		// Nothing of the line got through, so nothing is torn: the line is
		// lost, as a datagram's may be, and the client keeps its connection
		// and everything it holds.
		srv, conn := newServer()
		rx(srv, 1)
		conn.stall = true
		rx(srv, 2)
		rx(srv, 3)
		if conn.closed {
			t.Error("the connection was closed for a line of which nothing was written")
		}
		if whole, rest := check(t, conn); whole != 2 || rest != "" {
			t.Errorf("%d whole lines and %q left over; want lines 1 and 3 and nothing else", whole, rest)
		}
	})
	t.Run("an outcome", func(t *testing.T) {
		srv, conn := newServer()
		conn.tear = true
		srv.replyWhole(conn, datagramSent+" m12")
		if !conn.closed {
			t.Error("the connection was left open behind an outcome cut short: the next line would be read as the rest of its reference")
		}
	})
	t.Run("to a client that has gone", func(t *testing.T) {
		srv, conn := newServer()
		other := &tearingConn{}
		srv.replyWhole(other, datagramSent+" m1")
		srv.replyWhole(nil, datagramSent+" m1")
		if other.got.Len() != 0 || conn.got.Len() != 0 {
			t.Error("an outcome was written for a connection that is not the command client")
		}
	})
}
