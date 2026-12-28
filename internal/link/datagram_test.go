package link

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// datagramLines returns the DATAGRAM lines a host has been sent.
func (h *hostStation) datagramLines() []string {
	var out []string
	for _, l := range h.hostLines() {
		if strings.HasPrefix(l, "DATAGRAM ") {
			out = append(out, l)
		}
	}
	return out
}

// awaitHeard waits until the station has decoded frames frames from call,
// by its heard list: they crossed the cable and the link layer has seen
// them.
func (h *hostStation) awaitHeard(call string, frames int, within time.Duration) {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for {
		got := 0
		for _, st := range h.sess.Heard() {
			if st.Call == call {
				got = st.Frames
			}
		}
		if got >= frames {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: decoded %d frames from %s, want %d\n%s", h.call, got, call, frames, h.diagnose())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two complete stations on the simulated cable, each driven only through
// its command socket, as a chat program would drive it: one sends a
// datagram and is told it was sent, the other's host is handed the same
// octets under the sender's callsign with a measured signal-to-noise
// figure, and then the same the other way. The receiver transmits nothing
// for a datagram, and a second one sent at once is refused by the interval
// with nothing keyed.
//
// The pieces are tested apart, in internal/arq over a channel that carries
// frames and in internal/tnc against a link layer that is faked. Here the
// identification and the BEACON are modulated, cross the cable as audio and
// are decoded, and the figure in the line is the radio's own.
func TestADatagramCrossesTheCableBetweenTwoHosts(t *testing.T) {
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newHostStation(t, ctx, "TESTA", sessionMode, c.A())
	b := newHostStation(t, ctx, "TESTB", sessionMode, c.B())
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	a.command("MYCALL TESTA")
	b.command("MYCALL TESTB")
	a.command("DATAGRAM ON")
	b.command("DATAGRAM ON")

	// Octets a line-oriented port could not carry bare, and the full 128.
	content := append([]byte("to all\rDATAGRAM SENT x\r\n\x00 "), bytes.Repeat([]byte{0xFF, 0x00, ' '}, 34)...)
	if len(content) != arq.DatagramMaxContent {
		t.Fatalf("the test content is %d octets, want %d", len(content), arq.DatagramMaxContent)
	}
	cross := func(from, to *hostStation, ref string, content []byte) {
		t.Helper()
		token := base64.StdEncoding.EncodeToString(content)
		keysFrom, _ := from.keyer.counts()
		keysTo, _ := to.keyer.counts()
		atFrom, atTo := len(from.hostLines()), len(to.hostLines())
		from.command("DATAGRAM 2 " + token + " " + ref)
		i := from.awaitLine(atFrom, 30*time.Second, "the datagram's outcome",
			func(l string) bool {
				return strings.HasPrefix(l, "DATAGRAM SENT ") || strings.HasPrefix(l, "DATAGRAM FAILED ")
			})
		if got := from.hostLines()[i]; got != "DATAGRAM SENT "+ref {
			t.Fatalf("%s's host was told %q, want DATAGRAM SENT %s\n%s", from.call, got, ref, from.diagnose())
		}
		j := to.awaitLine(atTo, 30*time.Second, "the datagram to be reported",
			func(l string) bool { return strings.HasPrefix(l, "DATAGRAM RX ") })
		f := strings.Split(to.hostLines()[j], " ")
		if len(f) != 6 || f[2] != from.call || f[3] != "2" {
			t.Fatalf("%s's host was told %q; want DATAGRAM RX %s 2 <snr> <base64>", to.call, to.hostLines()[j], from.call)
		}
		if f[5] != token {
			got, _ := base64.StdEncoding.DecodeString(f[5])
			t.Errorf("%s's host was handed %q; %s sent %q", to.call, got, from.call, content)
		}
		// The receiver's own measurement of what it just decoded: a number,
		// and on a clean cable a high one.
		if snr, err := strconv.ParseFloat(f[4], 64); err != nil || snr < 10 {
			t.Errorf("the signal-to-noise field is %q on a clean cable; want the radio's measurement", f[4])
		}
		// One transmission by the sender, the identification and the
		// datagram together, and none by the receiver.
		if now, _ := from.keyer.counts(); now-keysFrom != 1 {
			t.Errorf("%s keyed %d times for one datagram; the identification and the datagram share a transmission", from.call, now-keysFrom)
		}
		from.waitClear(t, 10*time.Second)
		to.waitClear(t, 10*time.Second)
		if now, _ := to.keyer.counts(); now != keysTo {
			t.Errorf("%s keyed %d times on receiving a datagram; it draws no transmission", to.call, now-keysTo)
		}
		// The sender's own host is not told about its own datagram.
		for _, l := range from.hostLines()[atFrom:] {
			if strings.HasPrefix(l, "DATAGRAM RX ") {
				t.Errorf("%s's host was told %q about its own datagram", from.call, l)
			}
		}
	}
	cross(a, b, "m1", content)
	cross(b, a, "reply.1", []byte("heard you"))

	// The interval, through the whole stack: a second datagram from A
	// straight away is answered OK and failed, and keys nothing.
	keys, _ := a.keyer.counts()
	at := len(a.hostLines())
	a.command("DATAGRAM 2 aGk= m2")
	i := a.awaitLine(at, 10*time.Second, "the second datagram's outcome",
		func(l string) bool { return strings.HasPrefix(l, "DATAGRAM ") })
	if got := a.hostLines()[i]; got != "DATAGRAM FAILED m2 RATE" {
		t.Errorf("a second datagram at once came to %q, want DATAGRAM FAILED m2 RATE", got)
	}
	if now, _ := a.keyer.counts(); now != keys {
		t.Errorf("A keyed %d times for a datagram refused by the interval", now-keys)
	}
	// B's host was written two DATAGRAM lines in all: the datagram it
	// received and the outcome of its own. Nothing about A's second.
	if lines := b.datagramLines(); len(lines) != 2 || !strings.HasPrefix(lines[0], "DATAGRAM RX TESTA 2 ") ||
		lines[1] != "DATAGRAM SENT reply.1" {
		t.Errorf("B's host was written %q", lines)
	}
}

// A station whose host has not asked for datagrams, which is how a station
// from before datagrams treats the frame: it decodes the BEACON, enters the
// sender in its heard list, writes its host nothing about it and transmits
// nothing. And a station in a session refuses to send one, with the session
// left as it was. On the cable, with a new sender.
func TestADatagramToAHostThatHasNotAskedAndDuringASession(t *testing.T) {
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newHostStation(t, ctx, "TESTA", sessionMode, c.A())
	b := newHostStation(t, ctx, "TESTB", sessionMode, c.B())
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	a.command("MYCALL TESTA")
	b.command("MYCALL TESTB")
	b.command("LISTEN ON")
	a.command("DATAGRAM ON")

	at := len(a.hostLines())
	a.command("DATAGRAM 2 aGk= m1")
	i := a.awaitLine(at, 30*time.Second, "the datagram's outcome",
		func(l string) bool { return strings.HasPrefix(l, "DATAGRAM ") })
	if got := a.hostLines()[i]; got != "DATAGRAM SENT m1" {
		t.Fatalf("A's host was told %q\n%s", got, a.diagnose())
	}
	// Two frames from A in its one transmission: the identification and
	// the datagram behind it.
	b.awaitHeard("TESTA", 2, 30*time.Second)
	if keys, _ := a.keyer.counts(); keys != 1 {
		t.Errorf("A keyed %d times for one datagram and its identification", keys)
	}
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)
	if lines := b.datagramLines(); len(lines) != 0 {
		t.Errorf("B's host never sent DATAGRAM ON and was told %q", lines)
	}
	for _, ev := range b.events.snapshot() {
		t.Errorf("B's link layer raised %s for a datagram nobody there asked for", eventName(ev.Kind))
	}
	if keys, _ := b.keyer.counts(); keys != 0 {
		t.Errorf("B keyed %d times on hearing a datagram", keys)
	}
	if b.sess.State() != arq.StateListening {
		t.Errorf("B is %s after hearing a datagram; it was LISTENING", b.sess.State())
	}

	// Now a session between the two, and a datagram asked for inside it.
	fromA, fromB := len(a.hostLines()), len(b.hostLines())
	a.command("CONNECT TESTA TESTB")
	a.awaitLine(fromA, 30*time.Second, "A's host to be told CONNECTED",
		func(l string) bool { return strings.HasPrefix(l, "CONNECTED ") })
	b.awaitLine(fromB, 30*time.Second, "B's host to be told CONNECTED",
		func(l string) bool { return strings.HasPrefix(l, "CONNECTED ") })
	b.command("DATAGRAM ON")
	for _, h := range []*hostStation{a, b} {
		at := len(h.hostLines())
		h.command("DATAGRAM 2 aGk= during")
		i := h.awaitLine(at, 10*time.Second, "the outcome of a datagram asked for during a session",
			func(l string) bool { return strings.HasPrefix(l, "DATAGRAM ") })
		if got := h.hostLines()[i]; got != "DATAGRAM FAILED during BUSY" {
			t.Errorf("%s's host was told %q for a datagram during a session, want DATAGRAM FAILED during BUSY", h.call, got)
		}
		if h.sess.State() != arq.StateConnected {
			t.Errorf("%s is %s after a datagram was refused; the session must be left up", h.call, h.sess.State())
		}
	}
	// The session still carries data afterwards.
	before := b.received()
	if _, err := a.data.Write(payloadOf(40, 'd')); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for b.received() < before+40 {
		if time.Now().After(deadline) {
			t.Fatalf("the session carried no data after the refused datagrams\n%s\n%s", a.diagnose(), b.diagnose())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, l := range append(a.datagramLines(), b.datagramLines()...) {
		if strings.HasPrefix(l, "DATAGRAM RX ") {
			t.Errorf("a host was told %q; no datagram was sent while one could be received", l)
		}
	}
}
