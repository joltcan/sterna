package main

import (
	"encoding/base64"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// bench is the state machine with nothing around it: what it printed, what
// it sent the modem on each socket, and a clock the test moves.
type bench struct {
	t      *testing.T
	c      *chat
	clock  time.Time
	screen []string
	cmds   []string
	wrote  []string
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, c: newChat(), clock: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	b.c.now = func() time.Time { return b.clock }
	b.c.print = func(s string) { b.screen = append(b.screen, s) }
	b.c.cmd = func(s string) { b.cmds = append(b.cmds, s) }
	b.c.data = func(p []byte) { b.wrote = append(b.wrote, string(p)) }
	return b
}

// started is a program that has been answered OK to both of its opening
// commands and told the count once, as a modem tells a new client.
func started(t *testing.T) *bench {
	b := newBench(t)
	b.c.start()
	b.modem("OK", "OK", "BUFFER 0")
	return b
}

// talking is started and connected to BIRCH, who called.
func talking(t *testing.T) *bench {
	b := started(t)
	b.modem("CONNECTED BIRCH ALDER NARROW")
	return b
}

func (b *bench) modem(lines ...string) {
	for _, l := range lines {
		b.c.modemLine(l)
	}
}

func (b *bench) types(lines ...string) {
	for _, l := range lines {
		b.c.userLine(l)
	}
}

func (b *bench) later(d time.Duration) {
	b.clock = b.clock.Add(d)
	b.c.tick()
}

// shows counts the screen lines containing want.
func (b *bench) shows(want string) int {
	n := 0
	for _, l := range b.screen {
		if strings.Contains(l, want) {
			n++
		}
	}
	return n
}

func (b *bench) mustShow(want string) {
	b.t.Helper()
	if b.shows(want) == 0 {
		b.t.Errorf("the screen never showed %q; it shows:\n%s", want, strings.Join(b.screen, "\n"))
	}
}

func (b *bench) mustNotShow(want string) {
	b.t.Helper()
	if b.shows(want) != 0 {
		b.t.Errorf("the screen shows %q and must not:\n%s", want, strings.Join(b.screen, "\n"))
	}
}

func (b *bench) sent(command string) int {
	n := 0
	for _, c := range b.cmds {
		if c == command {
			n++
		}
	}
	return n
}

// ---- delivery ----

// A line is shown as delivered only when the modem's count has been above 0
// since the line was written and is 0 again. A 0 alone may be older than the
// write: the modem samples the count and a query can be answered before it
// has read the data socket (docs/TNC.md, "Knowing that data arrived").
func TestALineIsDeliveredOnlyAfterTheCountRoseAndFell(t *testing.T) {
	b := talking(t)
	b.types("hello")
	if len(b.wrote) != 1 || b.wrote[0] != "hello\n" {
		t.Fatalf("wrote %q to the data socket, want the line and a line feed", b.wrote)
	}
	b.modem("BUFFER 0")
	b.mustNotShow("delivered")
	b.modem("BUFFER 6")
	b.mustNotShow("delivered")
	b.clock = b.clock.Add(2300 * time.Millisecond)
	b.modem("BUFFER 0")
	b.mustShow("> hello  (delivered to BIRCH's modem, 2.3 s)")
}

// A session that ends leaves what was written, and what was still waiting
// to be, unconfirmed, whatever the count says afterwards: a session's end
// takes the count to 0 with it.
func TestASessionThatEndsLeavesItsLinesUnconfirmed(t *testing.T) {
	b := talking(t)
	b.types("first", "second")
	b.modem("BUFFER 6", "DISCONNECTED", "BUFFER 0")
	b.mustNotShow("delivered")
	b.mustShow("> first  (NOT confirmed: the connection ended first. It may not have arrived.)")
	b.mustShow("> second  (NOT confirmed: the connection ended first. It may not have arrived.)")
	b.mustShow("The connection to BIRCH has ended")
	if len(b.wrote) != 1 {
		t.Errorf("wrote %q; the second line must not be written after the session ended", b.wrote)
	}
}

// One write in flight at a time, so that the count is about that write. What
// is typed meanwhile waits and then goes together.
func TestOneWriteIsInFlightAtATime(t *testing.T) {
	b := talking(t)
	b.types("one", "two")
	if len(b.wrote) != 1 {
		t.Fatalf("wrote %q while the first line was unresolved", b.wrote)
	}
	b.modem("BUFFER 4")
	b.types("three")
	if len(b.wrote) != 1 {
		t.Fatalf("wrote %q while the first line was unresolved", b.wrote)
	}
	b.modem("BUFFER 0")
	if len(b.wrote) != 2 || b.wrote[1] != "two\nthree\n" {
		t.Fatalf("wrote %q, want the two waiting lines in one write once the first resolved", b.wrote)
	}
	b.modem("BUFFER 10", "BUFFER 0")
	for _, want := range []string{"> one  (delivered", "> two  (delivered", "> three  (delivered"} {
		b.mustShow(want)
	}
}

// A modem that says nothing about a write must not hold every later line
// back for ever, and must not be believed either.
func TestAWriteTheModemSaysNothingAboutIsReportedUnconfirmed(t *testing.T) {
	b := talking(t)
	b.types("into the void")
	b.types("next")
	b.later(unseenAfter - time.Second)
	b.mustNotShow("NOT confirmed")
	b.later(time.Second)
	b.mustShow("> into the void  (sent, NOT confirmed: the modem reported nothing about it.)")
	if len(b.wrote) != 2 || b.wrote[1] != "next\n" {
		t.Errorf("wrote %q; the line that waited must go once the first is given up on", b.wrote)
	}
	b.mustNotShow("delivered")
}

// After a write was given up on as unseen, the modem may still report it.
// A line written while that count stands could not be told from it, so it
// waits for the 0.
func TestNothingIsWrittenWhileAnEarlierWriteIsStillCounted(t *testing.T) {
	b := talking(t)
	b.types("slow")
	b.later(unseenAfter)
	b.modem("BUFFER 5")
	b.types("after")
	if len(b.wrote) != 1 {
		t.Fatalf("wrote %q with the modem still counting the earlier write", b.wrote)
	}
	b.modem("BUFFER 0")
	if len(b.wrote) != 2 {
		t.Fatalf("wrote %q; the waiting line must go at BUFFER 0", b.wrote)
	}
	b.mustNotShow("delivered")
	b.modem("BUFFER 6", "BUFFER 0")
	b.mustShow("> after  (delivered")
}

func TestALineStillOnItsWayIsSaidSoOnce(t *testing.T) {
	b := talking(t)
	b.types("uphill")
	b.modem("BUFFER 7")
	b.later(slowAfter - time.Second)
	b.mustNotShow("Still trying")
	b.later(time.Second)
	b.later(time.Second)
	if n := b.shows("Still trying to get your last line through to BIRCH"); n != 1 {
		t.Errorf("said it %d times, want once", n)
	}
}

// What is typed goes on the air as it will be shown at the far end.
func TestWhatIsTypedIsFilteredBeforeItIsSent(t *testing.T) {
	b := talking(t)
	b.types("a\x1b[2J\u2028b")
	if len(b.wrote) != 1 || b.wrote[0] != "a.[2J.b\n" {
		t.Errorf("wrote %q", b.wrote)
	}
}

// A paste behind a line in flight goes out in pieces the modem's socket
// takes whole, each of them confirmed before the next, and none of it is lost.
func TestABatchIsBounded(t *testing.T) {
	b := talking(t)
	b.types("first")
	const n = 100
	for i := 0; i < n; i++ {
		b.types(strings.Repeat("x", 200))
	}
	for i := 0; i < len(b.wrote) && i < 2*n; i++ {
		if len(b.wrote[i]) > maxBatch {
			t.Fatalf("a write of %d octets", len(b.wrote[i]))
		}
		b.modem("BUFFER 9", "BUFFER 0")
	}
	if got := strings.Count(strings.Join(b.wrote, ""), "\n"); got != n+1 {
		t.Errorf("%d lines went out, want %d", got, n+1)
	}
	if len(b.wrote) > 8 {
		t.Errorf("%d writes; lines are to go together where they fit", len(b.wrote))
	}
}

// Every line typed ends with a mark, however the program ends.
func TestNothingTypedIsWithoutAMarkAtTheEnd(t *testing.T) {
	b := talking(t)
	b.types("one", "two")
	b.c.leave()
	b.mustShow("> one  (NOT confirmed: this program ended first. It may still arrive.)")
	b.mustShow("> two  (NOT sent: this program ended first.)")

	b = started(t)
	b.types("/all first", "/all second", "/quit")
	if !b.c.done {
		t.Error("/quit with only messages to everyone outstanding did not leave")
	}
	b.modem("OK", "OK", "DATAGRAM SENT m1")
	b.c.leave()
	b.mustNotShow("first  (NOT")
	b.mustShow("> to everyone: second  (NOT known to be sent: this program ended first. It may still go out.)")

	// A session announced over one that was up: the lines were the old one's.
	b = talking(t)
	b.types("one", "two")
	b.modem("CONNECTED CEDAR ALDER NARROW", "BUFFER 4", "BUFFER 0")
	if b.shows("(NOT confirmed: the connection ended first") != 2 || b.shows("delivered") != 0 {
		t.Errorf("want both lines unconfirmed:\n%s", strings.Join(b.screen, "\n"))
	}
}

// ---- hanging up and leaving ----

// DISCONNECT does not wait for data still in the data socket (docs/TNC.md),
// so /bye waits for the lines on their way; asked twice, it does not.
func TestByeWaitsForLinesOnTheirWayAndTwiceDoesNot(t *testing.T) {
	b := talking(t)
	b.types("last words", "/bye")
	b.mustShow("Hanging up once 1 line(s) still on the way have arrived")
	if b.sent("DISCONNECT") != 0 {
		t.Fatal("DISCONNECT went out with a line unresolved")
	}
	b.types("too late")
	b.mustShow("Not sent: you are hanging up.")
	b.modem("BUFFER 11", "BUFFER 0")
	if b.sent("DISCONNECT") != 1 {
		t.Fatalf("sent %q, want DISCONNECT once the line was delivered", b.cmds)
	}
	b.modem("OK", "DISCONNECTED")
	b.mustShow("Disconnected from BIRCH.")
	b.mustNotShow("NOT ")

	b = talking(t)
	b.types("last words", "/bye", "/bye")
	if b.sent("DISCONNECT") != 1 {
		t.Fatalf("sent %q, want DISCONNECT at the second /bye", b.cmds)
	}
	b.modem("OK", "DISCONNECTED")
	b.mustShow("> last words  (NOT confirmed")
}

func TestQuit(t *testing.T) {
	b := started(t)
	b.types("/quit")
	if !b.c.done {
		t.Error("/quit with nothing going on did not leave")
	}

	b = talking(t)
	b.types("/quit")
	if b.c.done || b.sent("DISCONNECT") != 1 {
		t.Fatalf("/quit in a session: done=%v, sent %q; want a hang-up first", b.c.done, b.cmds)
	}
	b.modem("OK", "DISCONNECTED")
	if !b.c.done {
		t.Error("did not leave once the session had ended")
	}

	b = talking(t)
	b.types("/quit", "/quit")
	if !b.c.done {
		t.Error("/quit twice did not leave at once")
	}

	// The call being taken back is refused outright, so no DISCONNECTED
	// will come: with the input at its end nobody can type a second /quit.
	b = started(t)
	b.types("/call birch", "/quit")
	b.modem("WRONG", "OK")
	if !b.c.done {
		t.Error("/quit during a call the modem refused did not leave")
	}

	// Taken back too late: a session is up and is ended.
	b = started(t)
	b.types("/call birch")
	b.modem("OK")
	b.types("/quit")
	b.modem("CONNECTED CEDAR ALDER NARROW", "OK", "DISCONNECTED")
	if b.c.done || b.sent("DISCONNECT") != 1 {
		t.Errorf("done=%v, sent %q; want the session hung up first", b.c.done, b.cmds)
	}
	b.modem("OK", "DISCONNECTED")
	if !b.c.done {
		t.Error("did not leave once that session had ended")
	}
}

// What the modem can do is known once it has answered the opening commands,
// and what is typed before that waits for the answers.
func TestWhatIsTypedBeforeTheModemAnswersWaits(t *testing.T) {
	b := newBench(t)
	b.c.start()
	b.types("/all early", "/quit")
	if len(b.cmds) != 2 || b.c.done {
		t.Fatalf("acted before the modem answered: sent %q, done=%v", b.cmds, b.c.done)
	}
	b.modem("OK", "OK")
	if b.sent("DATAGRAM 2 ZWFybHk= m1") != 1 || !b.c.done {
		t.Errorf("sent %q, done=%v; want the message and then to leave", b.cmds, b.c.done)
	}

	// Nothing answers: said, and the program can be left, twice over.
	b = newBench(t)
	b.c.start()
	b.types("/all early", "/quit")
	b.later(answerWait)
	b.mustShow("The modem has not answered.")
	b.mustShow("Not done, the modem had not answered yet: /all early")
	if !b.c.done {
		t.Error("the end of the input at a silent modem did not leave")
	}
	b = newBench(t)
	b.c.start()
	b.types("/quit")
	if !b.c.done {
		t.Error("/quit with nothing else typed waited for the modem")
	}
}

// ---- calling ----

func TestWhoIsWhoInConnected(t *testing.T) {
	for _, tc := range []struct{ name, call, line, want string }{
		{"we called", "/call birch", "CONNECTED ALDER BIRCH NARROW", "Connected to BIRCH."},
		{"we were called", "", "CONNECTED BIRCH ALDER WIDE", "Connected to BIRCH."},
		{"we called, routed", "/call birch", "CONNECTED ALDER BIRCH VIA CEDAR NARROW", "Connected to BIRCH through CEDAR."},
		{"we were called, routed", "", "CONNECTED BIRCH ALDER VIA CEDAR N0HILL NARROW", "Connected to BIRCH through CEDAR and N0HILL."},
		// Called while calling somebody else: the far station is the caller.
		{"called while calling another", "/call cedar", "CONNECTED BIRCH ALDER NARROW", "Connected to BIRCH."},
	} {
		b := started(t)
		if tc.call != "" {
			b.types(tc.call)
			b.modem("OK")
		}
		b.modem(tc.line)
		if b.shows(tc.want) != 1 {
			t.Errorf("%s: the screen shows\n%s\nwant %q", tc.name, strings.Join(b.screen, "\n"), tc.want)
		}
	}
}

func TestCallingAndGivingUp(t *testing.T) {
	b := started(t)
	b.types("/call birch")
	if b.sent("CONNECT ME BIRCH") != 1 {
		t.Fatalf("sent %q, want CONNECT with a placeholder and the callsign in capitals", b.cmds)
	}
	b.modem("OK")
	b.mustShow("Calling BIRCH...")
	b.modem("PTT ON", "PTT OFF")
	b.clock = b.clock.Add(31 * time.Second)
	b.modem("DISCONNECTED")
	b.mustShow("No connection to BIRCH after 31 s: it did not answer, or it declined")

	b = started(t)
	b.types("/call birch")
	b.modem("OK")
	b.types("/bye")
	if b.sent("ABORT") != 1 {
		t.Fatalf("sent %q, want ABORT to take the call back", b.cmds)
	}
	b.modem("OK", "DISCONNECTED")
	b.mustShow("Stopped calling BIRCH.")
	b.mustNotShow("did not answer")

	b = started(t)
	b.types("/call birch")
	b.modem("WRONG")
	b.mustShow("The modem refused to call BIRCH: it is busy with another call")
	b.types("/call birch")
	if b.sent("CONNECT ME BIRCH") != 2 {
		t.Errorf("a refused call left the program thinking it was calling: sent %q", b.cmds)
	}
}

// Another station's call can be answered just as the operator calls a third
// one. The refusal of that CONNECT is a DISCONNECTED like the one that ends a
// session, and it has no order against the CONNECTED (docs/TNC.md, "Two calls
// at once"). Whichever is read first, the session is up afterwards.
func TestCalledWhileCallingAnother(t *testing.T) {
	const refusedLate = "The call to CEDAR was not made: BIRCH called first."
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"the session first":                 {[]string{"OK", "PENDING", "PTT ON", "CONNECTED BIRCH ALDER NARROW", "DISCONNECTED"}, refusedLate},
		"the session ahead of the answer":   {[]string{"PENDING", "CONNECTED BIRCH ALDER NARROW", "OK", "DISCONNECTED"}, refusedLate},
		"the session, then a plain refusal": {[]string{"CONNECTED BIRCH ALDER NARROW", "WRONG"}, refusedLate},
		"the refusal first":                 {[]string{"OK", "PENDING", "PTT ON", "DISCONNECTED", "CONNECTED BIRCH ALDER NARROW"}, "The call to CEDAR was not made: another station is calling you."},
	} {
		b := started(t)
		b.types("/call cedar")
		b.modem(tc.lines...)
		b.mustShow(tc.want)
		b.mustNotShow("has ended")
		b.mustNotShow("did not answer")
		b.types("hello")
		b.modem("BUFFER 6", "BUFFER 0")
		b.mustShow("> hello  (delivered to BIRCH's modem")
		// And the end of the session is still its end.
		b.modem("DISCONNECTED")
		if b.shows("The connection to BIRCH has ended") != 1 {
			t.Errorf("%s: the session's own end was not told of:\n%s", name, strings.Join(b.screen, "\n"))
		}
	}

	// Until the refusal has been read, a DISCONNECTED could be either, and a
	// line written then could be called delivered as its session ended.
	b := started(t)
	b.types("/call cedar")
	b.modem("OK", "CONNECTED BIRCH ALDER NARROW")
	b.types("hello")
	if len(b.wrote) != 0 {
		t.Errorf("wrote %q with a DISCONNECTED still owed", b.wrote)
	}
	b.modem("DISCONNECTED")
	if len(b.wrote) != 1 {
		t.Errorf("wrote %q once it had come, want the line", b.wrote)
	}

	// Two stations calling each other: the call has what it asked for, and
	// no DISCONNECTED is owed.
	b = started(t)
	b.types("/call birch")
	b.modem("OK", "PTT ON", "PENDING", "CONNECTED BIRCH ALDER NARROW", "DISCONNECTED")
	b.mustShow("The connection to BIRCH has ended")
}

// Why a call came to nothing is said only as far as the modem's lines go.
func TestACallThatWasNeverMadeIsNotCalledUnanswered(t *testing.T) {
	b := started(t)
	b.types("/call alder")
	b.modem("OK", "DISCONNECTED")
	b.mustShow("The call to ALDER was not made: the modem transmitted nothing.")
	b.mustNotShow("did not answer")

	// Given up as it was answered: ABORT drops the session, and nobody
	// hung up.
	b = started(t)
	b.types("/call birch")
	b.modem("OK", "PTT ON")
	b.types("/bye")
	b.modem("CONNECTED ALDER BIRCH NARROW", "OK", "DISCONNECTED")
	b.mustShow("The connection to BIRCH was dropped: it came up as you gave up calling.")
	b.mustNotShow("it hung up")
}

// A callsign is the far station's to choose, and one chosen to read as the
// start of this program's own lines is shown so that it does not.
func TestAStationCannotPassForTheProgram(t *testing.T) {
	for in, want := range map[string]string{
		"SM0ABC/P": "SM0ABC/P", "N0CALL-7": "N0CALL-7", "SM0åäö": "SM0åäö",
		">": `">"`, "*": `"*"`, `">`: `"">"`, "12:00:01": `"12:00:01"`, "A\u3164": `"A."`,
	} {
		if got := station(in); got != want {
			t.Errorf("station(%q) = %q, want %q", in, got, want)
		}
	}
	b := started(t)
	b.modem("DATAGRAM RX > 2 - aGk=", "CQFRAME * NARROW", "HEARD 1")
	b.types("/heard")
	b.modem("HEARD 1", "HEARD > 1s 2s 3", "CONNECTED * ALDER NARROW")
	b.c.dataBytes([]byte("hi\n"))
	for _, l := range b.screen[1:] {
		body := strings.TrimPrefix(l, "12:00:00 ")
		if strings.HasPrefix(body, "> ") || strings.HasPrefix(body, "* *") || strings.HasPrefix(body, "*:") {
			t.Errorf("reads as a line of the program's or the operator's: %q", l)
		}
	}
	b.mustShow(`"*": hi`)
}

// What is typed after /call goes into a command line, so it must be one
// field, and not one that makes the modem close the connection.
func TestACallsignThatCannotBeACommandFieldIsNotSent(t *testing.T) {
	for _, bad := range []string{"", "two words", "birch\u00a0via\u00a0cedar", "a\u2028b", "a\u3000http/1.1", "HTTP/1.1", "http/2", "a\x1bb", "bad\xffutf", strings.Repeat("A", 256)} {
		b := started(t)
		before := len(b.cmds)
		b.types("/call " + bad)
		if len(b.cmds) != before {
			t.Errorf("/call %q sent %q", bad, b.cmds[before:])
		}
	}
	// Not ASCII is not wrong, and only ASCII letters change case.
	b := started(t)
	b.types("/call sm0åäö/p")
	if b.sent("CONNECT ME SM0åäö/P") != 1 {
		t.Errorf("sent %q", b.cmds)
	}
}

// A CONNECT while connected is answered OK and then DISCONNECTED with the
// session untouched (docs/TNC.md), which reads as the session ending. So it
// is never sent.
func TestNoCallAndNoGeneralCallFromInsideASession(t *testing.T) {
	b := talking(t)
	before := len(b.cmds)
	b.types("/call cedar", "/cq", "/all hello")
	if len(b.cmds) != before {
		t.Errorf("sent %q from inside a session", b.cmds[before:])
	}
}

// ---- answers ----

// The modem answers the commands in the order it read them, so WRONG then
// OK is a monitor station that has datagrams.
func TestAReceiveOnlyModem(t *testing.T) {
	b := newBench(t)
	b.c.start()
	b.modem("WRONG", "OK")
	b.mustShow("This modem is set to receive only")
	b.mustNotShow("no messages to everyone")
	before := len(b.cmds)
	b.types("/call birch", "/cq", "/all hello")
	if len(b.cmds) != before {
		t.Errorf("a receive-only station was asked to transmit: %q", b.cmds[before:])
	}

	b = newBench(t)
	b.c.start()
	b.modem("OK", "WRONG")
	b.mustShow("no messages to everyone")
	before = len(b.cmds)
	b.types("/all hello")
	if len(b.cmds) != before {
		t.Errorf("sent %q to a modem without datagrams", b.cmds[before:])
	}
}

// HEARD is a query: answered by its own lines and by no OK. Were it counted
// as a command awaiting one, the OK to the general call below would be
// taken for its answer and the call never be seen as open.
func TestHeardTakesNoAnswer(t *testing.T) {
	b := started(t)
	b.types("/heard")
	b.modem("HEARD 2", "HEARD BIRCH 47s 12m0s 10 33.1", "HEARD CEDAR 1h2m3s 2h0m0s 3")
	b.mustShow("* Heard BIRCH 47s ago, signal 33.1 dB.")
	b.mustShow("* Heard CEDAR 1h2m3s ago.")
	b.types("/cq")
	b.modem("OK")
	b.types("/cq")
	b.mustShow("A general call is already on its way.")

	b = started(t)
	b.types("/heard")
	b.modem("HEARD 0")
	b.mustShow("No station has been heard since the modem started.")
	// A line nobody asked for is not a count.
	b.modem("HEARD 5", "HEARD BIRCH 1s 2s 3")
	b.mustNotShow("Heard BIRCH")
}

// ---- the general call ----

// PENDING and CANCELPENDING bracket our own general call and a call from
// another station alike, so nothing is announced on them; and a general call
// is said to have been sent only when the transmitter was seen keyed inside
// it, since there is no line for success.
func TestTheGeneralCall(t *testing.T) {
	const unknown = "did not say whether the general call went out"
	b := started(t)
	lines := len(b.screen)
	b.modem("PENDING", "CANCELPENDING")
	if len(b.screen) != lines {
		t.Errorf("PENDING and CANCELPENDING with nothing asked for printed %q", b.screen[lines:])
	}

	b.types("/cq")
	if b.sent("CQFRAME ME") != 1 {
		t.Fatalf("sent %q", b.cmds)
	}
	b.modem("OK", "PENDING", "PTT ON", "PTT OFF", "CANCELPENDING")
	b.mustShow("General call sent.")
	b.types("/cq")
	b.mustShow("One general call every 30 seconds: try again in 30 s.")
	if b.sent("CQFRAME ME") != 1 {
		t.Errorf("a second general call went to the modem inside the interval")
	}

	// Refused before the link layer took it up: the answer first, the
	// bracket not at all or afterwards.
	b = started(t)
	b.types("/cq")
	b.modem("OK", "CQ NOTSENT", "PENDING", "CANCELPENDING")
	if b.shows("The general call was not sent") != 1 {
		t.Errorf("want the not-sent line once:\n%s", strings.Join(b.screen, "\n"))
	}
	b.mustNotShow("General call sent")
	b.mustNotShow("calling you")

	// Keyed before the bracket opened, by something else the modem was
	// doing, and not inside it: nothing is claimed.
	b = started(t)
	b.types("/cq")
	b.modem("OK", "PTT ON", "PTT OFF", "PENDING", "CANCELPENDING")
	b.mustNotShow("General call sent")

	// Another station's call to us failed while ours waited its turn, and
	// its bracket read as ours. The modem's own word on ours corrects it,
	// and the next call is not held back by an interval that never began.
	b = started(t)
	b.types("/cq")
	b.modem("OK", "PENDING", "PTT ON", "PTT OFF", "CANCELPENDING")
	b.mustShow("General call sent.")
	b.modem("CQ NOTSENT")
	b.mustShow("Correction: the general call was not sent after all")
	b.types("/cq")
	if b.sent("CQFRAME ME") != 2 {
		t.Errorf("after the correction a new general call was not asked for: %q", b.cmds)
	}
	// A CQ NOTSENT with no call of ours to speak of is somebody else's.
	b = started(t)
	b.modem("CQ NOTSENT")
	b.mustNotShow("not sent")

	// A station that connects while the call is with the modem ends the
	// wait for it.
	b = started(t)
	b.types("/cq")
	b.modem("OK", "PENDING", "PTT ON", "CONNECTED BIRCH ALDER NARROW", "CANCELPENDING")
	b.mustNotShow("General call sent")

	// Bracketed and never keyed: nothing is claimed.
	b = started(t)
	b.types("/cq")
	b.modem("OK", "PENDING", "CANCELPENDING")
	b.mustNotShow("General call sent")
	b.later(cqSettle)
	b.later(time.Second)
	if b.shows(unknown) != 1 {
		t.Errorf("want it said once that nothing is known:\n%s", strings.Join(b.screen, "\n"))
	}

	// CQ NOTSENT may come after the bracket (docs/TNC.md).
	b = started(t)
	b.types("/cq")
	b.modem("OK", "PENDING", "CANCELPENDING", "CQ NOTSENT")
	b.mustShow("The general call was not sent")
	b.later(cqSettle)
	b.mustNotShow(unknown)

	// Nothing at all: let go in the end, and /cq is there again.
	b = started(t)
	b.types("/cq")
	b.modem("OK")
	b.later(cqGiveUp - time.Second)
	b.mustNotShow(unknown)
	b.later(time.Second)
	b.mustShow(unknown)
	b.types("/cq")
	if b.sent("CQFRAME ME") != 2 {
		t.Errorf("a general call the modem never spoke of again holds the next one back: %q", b.cmds)
	}

	b = started(t)
	b.types("/cq")
	b.modem("WRONG")
	b.mustShow("The modem refused the general call.")

	b = started(t)
	b.modem("CQFRAME BIRCH NARROW")
	b.mustShow("BIRCH is calling anyone. /call BIRCH to answer.")
	b.modem("CQFRAME B\u202eRCH NARROW")
	b.mustShow(`* "B.RCH" is calling anyone. /call B.RCH to answer.`)
}

// ---- to everyone ----

func TestEveryReasonAMessageToEveryoneDidNotGoHasItsSentence(t *testing.T) {
	for reason, want := range map[string]string{
		"BUSY":       "busy with a call or a connection",
		"MONITOR":    "set to receive only",
		"NOTKEYED":   "Nothing was transmitted; try again",
		"RATE":       "every 30 seconds",
		"TOOLONG":    "too long for this modem's settings",
		"TXERROR":    "may not have gone out",
		"NEWWORD":    "the modem gave the reason NEWWORD.",
		"NEW\x1b[2J": "the modem gave the reason NEW.[2J.",
	} {
		b := started(t)
		b.types("/all hi")
		if b.sent("DATAGRAM 2 aGk= m1") != 1 {
			t.Fatalf("sent %q", b.cmds)
		}
		b.modem("OK", "DATAGRAM FAILED m1 "+reason)
		if b.shows("> to everyone: hi  (NOT sent: ") != 1 || b.shows(want) != 1 {
			t.Errorf("%s: the screen shows\n%s\nwant %q", reason, strings.Join(b.screen, "\n"), want)
		}
	}
	b := started(t)
	b.types("/all hi")
	b.modem("OK", "DATAGRAM SENT m1")
	b.mustShow("> to everyone: hi  (sent; nobody confirms a message to everyone)")
	// An outcome for a reference this program never chose is not its own.
	b.modem("DATAGRAM SENT m7", "DATAGRAM FAILED m8 RATE")
	if b.shows("to everyone") != 1 {
		t.Errorf("an outcome for somebody else's reference was shown:\n%s", strings.Join(b.screen, "\n"))
	}

	b = started(t)
	b.types("/all hi")
	b.modem("WRONG")
	b.mustShow("> to everyone: hi  (NOT sent: the modem refused it.")
}

func TestWhatIsNotSentAtAll(t *testing.T) {
	b := started(t)
	before := len(b.cmds)
	b.types("/all " + strings.Repeat("x", maxAll+1))
	b.mustShow("holds 128 bytes and this is 129")
	b.types("hello, anyone?")
	b.mustShow("Not sent: you are not connected to anyone.")
	b.types("/all")
	b.types("caf\xe9")
	b.mustShow("not UTF-8 text")
	if len(b.cmds) != before || len(b.wrote) != 0 {
		t.Errorf("sent %q and wrote %q", b.cmds[before:], b.wrote)
	}
	b.types("/all " + strings.Repeat("x", maxAll))
	if len(b.cmds) != before+1 {
		t.Errorf("a message of exactly %d octets was not sent", maxAll)
	}
	b.types("/nonsense")
	if b.shows("/all TEXT says TEXT") != 2 {
		t.Errorf("an unknown command did not print the help line")
	}
}

// Kind 2 is whatever an application says it is, and the others are not text
// at all: only kind 2 that is UTF-8 is shown, and it is made safe to show.
func TestAMessageToEveryoneReceived(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	b := started(t)
	b.modem("DATAGRAM RX BIRCH 2 11.3 " + enc("hej på dig"))
	b.mustShow("BIRCH to everyone: hej på dig")
	b.modem("DATAGRAM RX BIRCH 2 - " + enc("clear\x1b[2Jscreen"))
	b.mustShow("BIRCH to everyone: clear.[2Jscreen")
	lines := len(b.screen)
	b.modem(
		"DATAGRAM RX BIRCH 1 11.3 "+enc("ax25"),
		"DATAGRAM RX BIRCH 2 11.3 "+enc("\xff\xfe binary"),
		"DATAGRAM RX BIRCH 2 11.3 not*base64",
		"DATAGRAM RX BIRCH 2 11.3",
		"DATAGRAM RX BIRCH 2 11.3 "+enc("\n"),
	)
	if len(b.screen) != lines {
		t.Errorf("shown and must not be: %q", b.screen[lines:])
	}
}

// ---- text ----

func TestTextReceived(t *testing.T) {
	b := talking(t)
	// A character cut in two by the blocks it arrived in.
	whole := "smörgåsbord\n"
	cut := strings.Index(whole, "ö") + 1
	b.c.dataBytes([]byte(whole[:cut]))
	b.mustNotShow("BIRCH: ")
	b.c.dataBytes([]byte(whole[cut:]))
	b.mustShow("BIRCH: smörgåsbord")
	// CRLF from a program that sends it, and empty lines.
	b.c.dataBytes([]byte("with a return\r\n\n\r\n"))
	if last := b.screen[len(b.screen)-1]; !strings.HasSuffix(last, "BIRCH: with a return") {
		t.Errorf("shown %q, want the line without its carriage return", last)
	}
	if n := b.shows("BIRCH: "); n != 2 {
		t.Errorf("%d lines shown, want 2: empty lines are not shown", n)
	}
	// What would move the cursor or reorder the line is shown as dots.
	b.c.dataBytes([]byte("a\x1b[1Ab\u202ec\u200bd\xffe\tf\n"))
	b.mustShow("BIRCH: a.[1Ab.c.d.e f")
	// No line end for a long time: shown once it is long, and once.
	b.c.dataBytes([]byte(strings.Repeat("z", maxPartial+1)))
	if n := b.shows(strings.Repeat("z", maxPartial+1)); n != 1 {
		t.Errorf("a %d-octet run with no line end was shown %d times, want once", maxPartial+1, n)
	}
	// And what is left when the session ends.
	b.c.dataBytes([]byte("unfinished"))
	b.modem("DISCONNECTED")
	b.mustShow("BIRCH: unfinished")
}

// The two sockets are read apart, so data can reach the program a moment
// before the CONNECTED of its session or after the DISCONNECTED. It is shown
// under the station it came from or not at all.
func TestDataOnTheWrongSideOfALine(t *testing.T) {
	b := started(t)
	b.c.dataBytes([]byte("early\n"))
	if len(b.screen) != 1 { // the help line
		t.Fatalf("data with no session known was shown: %q", b.screen)
	}
	b.modem("CONNECTED BIRCH ALDER NARROW")
	b.mustShow("BIRCH: early")
	b.modem("DISCONNECTED")
	b.c.dataBytes([]byte("late\n"))
	b.mustShow("BIRCH: late")

	// Long after, it is nobody's: not shown now, and not under the next
	// station's callsign.
	b.clock = b.clock.Add(time.Minute)
	b.c.dataBytes([]byte("stray\n"))
	b.clock = b.clock.Add(time.Minute)
	b.modem("CONNECTED CEDAR ALDER NARROW")
	b.mustNotShow("stray")

	// And it does not take a new session's first words with it.
	b = started(t)
	b.c.dataBytes([]byte("stray"))
	b.clock = b.clock.Add(time.Minute)
	b.c.dataBytes([]byte("\nfirst words\n"))
	b.modem("CONNECTED CEDAR ALDER NARROW")
	b.mustShow("CEDAR: first words")
	b.mustNotShow("stray")

	// What is held for a session is bounded.
	b = started(t)
	b.c.dataBytes([]byte("early\n" + strings.Repeat("x", maxHeld)))
	b.modem("CONNECTED CEDAR ALDER NARROW")
	b.mustNotShow("early")
}

func TestSafe(t *testing.T) {
	for in, want := range map[string]string{
		"plain åäö 日本":   "plain åäö 日本",
		"esc\x1b[2J":     "esc.[2J",
		"cr\rlf\n":       "cr.lf.",
		"rlo\u202eevil":  "rlo.evil",
		"zw\u200bsp":     "zw.sp",
		"lone\xffbyte":   "lone.byte",
		"c1\u009bcsi":    "c1.csi",
		"tab\there":      "tab here",
		"del\x7f":        "del.",
		"isolate\u2066x": "isolate.x",
		"bom\ufeffx":     "bom.x",
		// Separators some terminals start a new line at, spaces that are
		// not the space, and letters drawn as nothing.
		"ls\u2028x":    "ls.x",
		"ps\u2029x":    "ps.x",
		"nb\u00a0x":    "nb x",
		"wide\u3000x":  "wide x",
		"jam\u115fx":   "jam.x",
		"fill\u3164x":  "fill.x",
		"heart❤\ufe0f": "heart❤\ufe0f",
		// The joiners are spelling, not decoration: Persian, and an emoji
		// made of two.
		"می\u200cخواهم":              "می\u200cخواهم",
		"\U0001F469\u200d\U0001F680": "\U0001F469\u200d\U0001F680",
	} {
		if got := safe(in); got != want {
			t.Errorf("safe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitLine(t *testing.T) {
	long := strings.Repeat("räksmörgås och öl ", 40) // spaces to cut at
	solid := strings.Repeat("å", 300)                // none, and two octets a letter
	for _, in := range []string{"short", long, solid, strings.Repeat("x", maxLine), strings.Repeat("x", maxLine+1)} {
		parts := splitLine(in, maxLine)
		for _, p := range parts {
			if len(p) > maxLine || len(p) == 0 {
				t.Errorf("a piece of %d octets from a line of %d", len(p), len(in))
			}
			if !utf8.ValidString(p) {
				t.Errorf("a piece was cut inside a character: %q", p)
			}
		}
		if got, want := strings.Join(strings.Fields(strings.Join(parts, " ")), ""), strings.Join(strings.Fields(in), ""); got != want {
			t.Errorf("the pieces do not add up to the line (%d octets against %d)", len(got), len(want))
		}
	}
	if parts := splitLine(strings.Repeat("x", maxLine), maxLine); len(parts) != 1 {
		t.Errorf("a line of exactly %d octets was cut into %d", maxLine, len(parts))
	}
	if parts := splitLine("aaa bbb ccc", 7); len(parts) != 2 || parts[0] != "aaa bbb" || parts[1] != "ccc" {
		t.Errorf("cut at %q, want the last space that fits", parts)
	}

	// And a long line typed goes out as several, each within the limit.
	b := talking(t)
	b.types(long)
	if len(b.wrote) != 1 {
		t.Fatalf("wrote %d times", len(b.wrote))
	}
	for _, l := range strings.Split(strings.TrimSuffix(b.wrote[0], "\n"), "\n") {
		if len(l) > maxLine {
			t.Errorf("a line of %d octets went to the modem", len(l))
		}
	}
}

// ---- what the program may send, and what it is made of ----

// documented reads the command table of docs/TNC.md: the first cell of each
// row under "## Commands", up to the next heading.
func documented(t *testing.T) map[string]bool {
	doc, err := os.ReadFile("../../docs/TNC.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "\n## Commands\n")
	if !ok {
		t.Fatal("docs/TNC.md has no Commands section")
	}
	table, _, _ := strings.Cut(rest, "\n### ")
	verbs := map[string]bool{}
	word := regexp.MustCompile("`([A-Z][A-Z0-9]+)")
	for _, row := range strings.Split(table, "\n") {
		if !strings.HasPrefix(row, "| `") {
			continue
		}
		cell, _, _ := strings.Cut(row[2:], " |")
		for _, m := range word.FindAllStringSubmatch(cell, -1) {
			// "`CHAT ON` / `OFF`": the second span is the other
			// argument, not a command.
			if m[1] != "ON" && m[1] != "OFF" {
				verbs[m[1]] = true
			}
		}
	}
	if len(verbs) < 10 {
		t.Fatalf("read only %d commands from the table: %v", len(verbs), verbs)
	}
	return verbs
}

// documentedCommand reports whether a line the client sent begins with a
// command of that table.
func documentedCommand(verbs map[string]bool, line string) (string, bool) {
	verb, _, _ := strings.Cut(line, " ")
	return verb, verbs[verb]
}

// Every command the program can send, sent here: each is a command of the
// table in docs/TNC.md, and together they are the eight forms docs/CHAT.md
// lists. A new command has to be added here, and so to the document.
func TestEveryCommandTheProgramSendsIsInTheDocument(t *testing.T) {
	b := started(t)
	b.types("/heard", "/cq")
	b.modem("OK", "PENDING", "PTT ON", "CANCELPENDING")
	b.types("/all hi")
	b.modem("OK", "DATAGRAM SENT m1")
	b.types("/call birch")
	b.modem("OK")
	b.types("/bye")
	b.modem("OK", "DISCONNECTED")
	b.types("/call birch")
	b.modem("OK", "CONNECTED ALDER BIRCH NARROW")
	b.types("/bye")
	b.modem("OK", "DISCONNECTED")

	verbs := documented(t)
	forms := map[string]bool{}
	for _, line := range b.cmds {
		verb, ok := documentedCommand(verbs, line)
		if !ok {
			t.Errorf("the program sent %q: %s is not in the command table of docs/TNC.md", line, verb)
		}
		forms[line] = true
	}
	want := []string{"ABORT", "CHAT ON", "CONNECT ME BIRCH", "CQFRAME ME", "DATAGRAM 2 aGk= m1", "DATAGRAM ON", "DISCONNECT", "HEARD"}
	for _, w := range want {
		if !forms[w] {
			t.Errorf("this test no longer makes the program send %q", w)
		}
		delete(forms, w)
	}
	for extra := range forms {
		t.Errorf("the program sent %q, which is not one of the forms listed here and in docs/CHAT.md", extra)
	}
	// It does not set the station's callsign, ever.
	for _, line := range b.cmds {
		if strings.HasPrefix(line, "MYCALL") {
			t.Errorf("the program sent %q: the callsign is the modem's", line)
		}
	}
}

// The program is written from docs/TNC.md and could be written again from
// it: nothing but the standard library goes into it, and nothing of the
// modem's. Its tests build two modems and so import what they like.
func TestTheProgramImportsNothingOfTheModem(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	module := ""
	for _, l := range strings.Split(string(mod), "\n") {
		if rest, ok := strings.CutPrefix(l, "module "); ok {
			module = strings.TrimSpace(rest)
		}
	}
	if module == "" {
		t.Fatal("go.mod names no module")
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(path, "/")
			if strings.HasPrefix(path, module) || strings.Contains(first, ".") {
				t.Errorf("%s imports %s: only the standard library may go into this program", name, path)
			}
		}
	}
	if checked < 3 {
		t.Errorf("looked at %d source files, want main.go, chat.go and text.go at least", checked)
	}
}
