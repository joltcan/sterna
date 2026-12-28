package main

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxLine is the longest line of text sent in a session, in octets. With
	// its line feed it is 204: four frames of 51 octets, which is one
	// acknowledged group at the slowest mode of the narrowest profile
	// (anyradio at BPSK-1/2 carries 64 octets a frame, 13 of them the data
	// frame's header, and a group is four frames). So a line is at most one
	// group whatever mode the link has fallen to. Derived from the modem's
	// figures, not measured at that mode. A longer line is cut into several.
	maxLine = 203
	// maxAll is the most content a message to everyone holds (docs/TNC.md).
	maxAll = 128
	// maxPartial is how much text with no line end is held before it is
	// shown as it is: the far program need not be this one.
	maxPartial = 1024
	// maxHeld bounds what is kept of data that arrived with no session known
	// (see dataBytes).
	maxHeld = 64 << 10
	// lateData is how long after a session ended data still counts as that
	// session's (see dataBytes).
	lateData = 2 * time.Second
	// unseenAfter is how long a write may go with no BUFFER figure above 0
	// before its lines are reported as unconfirmed. The modem samples the
	// figure every half second; on the simulated cable every one of 80
	// lines showed one, the first within a second.
	unseenAfter = 5 * time.Second
	// slowAfter is when the operator is told a line is still on its way. A
	// line the other side was not typing over took 2 to 3 s to be
	// acknowledged on the simulated cable, and up to 12.5 s with both
	// typing at once.
	slowAfter = 10 * time.Second
	// cqEvery is the modem's interval between general calls (docs/TNC.md).
	cqEvery = 30 * time.Second
	// snFresh is how old a signal figure may be and still be shown: the
	// modem's own limit for one.
	snFresh = time.Minute
)

type state int

const (
	idle state = iota
	calling
	connected
	closing // DISCONNECT sent, DISCONNECTED not yet read
)

// What an unanswered command was. The modem answers every command that is
// not a query with one OK or WRONG, in the order it read them (docs/TNC.md,
// Conventions), so the oldest entry is the one the next answer belongs to.
const (
	askChat     = "chat"
	askEveryone = "everyone"
	askConnect  = "connect"
	askCQ       = "cq"
	askAll      = "all" // followed by a space and the reference
	askQuiet    = ""    // DISCONNECT, ABORT: the answer changes nothing
)

type line struct {
	text string
	at   time.Time
}

// chat is the whole client as a state machine with no input or output of its
// own: four inputs (a line the operator typed, a line from the modem's
// command socket, octets from its data socket, a clock tick) and three
// outputs (a line for the screen, a command, octets for the data socket).
// It knows the modem only through docs/TNC.md.
type chat struct {
	print func(string)
	cmd   func(string)
	data  func([]byte)
	now   func() time.Time

	replies []string

	receiveOnly bool // CHAT ON was refused: a monitor station
	everyone    bool // DATAGRAM ON was accepted

	state     state
	target    string // while calling
	peer      string // the far station, kept after the session for late data
	callAt    time.Time
	endedAt   time.Time
	withdrawn bool // the operator took the call back
	hangup    bool // the operator asked to end the session
	quit      bool
	done      bool

	// Delivery. One write is in flight at a time, so that the modem's
	// BUFFER figure, a count of everything unacknowledged, is about that
	// write and nothing else.
	queue   []line // typed, not yet written
	flight  []line // written, not yet resolved
	wroteAt time.Time
	nonzero bool // a BUFFER figure above 0 was read since the write
	noticed bool
	lastBuf int // the last BUFFER figure read; 0 before any
	partial []byte
	heldAt  time.Time // when data first arrived with no session known

	cqOpen  bool
	cqKeyed bool
	cqSaid  bool // "General call sent" was said of the last one asked for
	cqAt    time.Time

	ref       int
	all       map[string]line
	heardLeft int // entry lines of a HEARD answer still to come
	heardAsk  int // HEARD queries with no count line yet
	sn        string
	snAt      time.Time
}

func newChat() *chat { return &chat{all: map[string]line{}} }

func (c *chat) say(format string, a ...any) {
	c.print(c.now().Format("15:04:05") + " " + fmt.Sprintf(format, a...))
}

// send writes a command that the modem answers OK or WRONG.
func (c *chat) send(what, command string) {
	c.replies = append(c.replies, what)
	c.cmd(command)
}

const help = "* /all TEXT says TEXT to every station in range. /bye hangs up. /call CALLSIGN calls a station. " +
	"/cq calls anyone. /heard lists the stations heard. /quit leaves. " +
	"Anything else you type goes to the station you are connected to."

// start says what the commands are and turns on what the program needs.
// CHAT ON makes the modem answer calls and report a signal figure per block
// of data received; DATAGRAM ON asks for messages to everyone. Neither
// transmits. MYCALL is never sent: the station's callsign is the modem's,
// and a second place to type it could only disagree with the first.
func (c *chat) start() {
	c.say(help)
	c.send(askChat, "CHAT ON")
	c.send(askEveryone, "DATAGRAM ON")
}

// ---- the operator ----

func (c *chat) userLine(typed string) {
	typed = strings.TrimRight(typed, "\r\n")
	if strings.TrimSpace(typed) == "" {
		return
	}
	if !utf8.ValidString(typed) {
		// Text goes on the air as UTF-8 and nothing else, so that the far
		// program need not guess.
		c.say("* Not sent: that line is not UTF-8 text. Set your terminal to UTF-8.")
		return
	}
	if !strings.HasPrefix(typed, "/") {
		c.typed(typed)
		return
	}
	verb, rest, _ := strings.Cut(typed[1:], " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(verb) {
	case "all":
		c.userAll(rest)
	case "bye":
		c.userBye()
	case "call":
		c.userCall(rest)
	case "cq":
		c.userCQ()
	case "heard":
		// A query: the modem answers with its own lines and no OK.
		c.heardAsk++
		c.cmd("HEARD")
	case "quit":
		c.userQuit()
	default:
		c.say(help)
	}
}

func (c *chat) typed(text string) {
	switch {
	case c.state == closing || c.hangup:
		c.say("* Not sent: you are hanging up.")
	case c.state != connected:
		// Never turned into a message to everyone: that transmits to
		// every station in range under the operator's callsign, and has to
		// be asked for.
		c.say("* Not sent: you are not connected to anyone. /call CALLSIGN connects you to one station; " +
			"/all TEXT says it to everyone in range.")
	default:
		for _, part := range splitLine(safe(text), maxLine) {
			c.queue = append(c.queue, line{part, c.now()})
		}
		c.pump()
	}
}

// pump writes what has been typed once nothing written earlier is still
// unresolved, and hangs up once nothing is left if that was asked for.
func (c *chat) pump() {
	if c.state != connected || len(c.flight) > 0 {
		return
	}
	if len(c.queue) == 0 {
		if c.hangup {
			c.disconnect()
		}
		return
	}
	if c.lastBuf > 0 {
		// The modem is still counting something written earlier: a write
		// given up on as unseen, or data it took as a session ended.
		// Written now, this batch could not be told from that.
		return
	}
	var b strings.Builder
	for _, l := range c.queue {
		b.WriteString(l.text)
		b.WriteByte('\n')
	}
	c.flight, c.queue = c.queue, nil
	c.wroteAt, c.nonzero, c.noticed = c.now(), false, false
	c.data([]byte(b.String()))
}

func (c *chat) disconnect() {
	c.state, c.hangup = closing, false
	c.send(askQuiet, "DISCONNECT")
}

func (c *chat) userAll(text string) {
	text = safe(text)
	switch {
	case text == "":
		c.say("* /all needs the text to say, as in: /all hello from here")
	case !c.everyone:
		c.say("* Not sent: this modem has no messages to everyone.")
	case c.receiveOnly:
		c.say("* Not sent: this modem is set to receive only.")
	case c.state != idle:
		// The modem would answer BUSY; said here in words, and without
		// asking it.
		c.say("* Not sent: a message to everyone cannot go out while you are connected to a station or calling one. /bye first.")
	case len(text) > maxAll:
		// Not cut into several: each would cost the 30 seconds the modem
		// keeps between two of them.
		c.say("* Not sent: a message to everyone holds %d bytes and this is %d. Shorten it (a letter such as å counts as two).",
			maxAll, len(text))
	default:
		c.ref++
		ref := "m" + strconv.Itoa(c.ref)
		c.all[ref] = line{text, c.now()}
		c.send(askAll+" "+ref, "DATAGRAM 2 "+base64.StdEncoding.EncodeToString([]byte(text))+" "+ref)
	}
}

func (c *chat) userBye() {
	switch c.state {
	case calling:
		// ABORT withdraws a call in flight; the modem then reports the
		// call's end as DISCONNECTED.
		c.withdrawn = true
		c.send(askQuiet, "ABORT")
	case connected:
		if c.hangup {
			// Asked twice: stop waiting for what is still on its way.
			c.disconnect()
			return
		}
		c.hangup = true
		if n := len(c.queue) + len(c.flight); n > 0 {
			// DISCONNECT does not wait for data still in the data socket
			// (docs/TNC.md), so it is held back until the modem has
			// reported on everything written.
			c.say("* Hanging up once %d line(s) still on the way have arrived. /bye again hangs up now.", n)
		}
		c.pump()
	case closing:
		c.say("* Already hanging up.")
	default:
		c.say("* You are not connected to anyone.")
	}
}

func (c *chat) userQuit() {
	if c.quit || c.state == idle {
		// Asked twice, or nothing to end. The modem tears a session down
		// by itself when its client goes.
		c.done = true
		return
	}
	c.quit = true
	if c.state == connected && c.hangup {
		c.disconnect()
		return
	}
	if c.state != closing {
		c.userBye()
	}
}

func (c *chat) userCall(call string) {
	switch {
	case c.receiveOnly:
		c.say("* This modem is set to receive only; it cannot call.")
	case callsignProblem(call) != "":
		c.say("* %s", callsignProblem(call))
	case c.state != idle:
		// A CONNECT sent while connected is answered OK and then
		// DISCONNECTED with the session untouched, which cannot be told
		// from the session ending. So it is never sent.
		c.say("* You are already connected or calling. /bye first.")
	default:
		c.state, c.target, c.callAt, c.withdrawn = calling, upperCall(call), c.now(), false
		// The first argument is not read by the modem (docs/TNC.md,
		// "Arguments accepted and not read"): the call goes out under the
		// station's own callsign, which this program never sets and does
		// not know yet. ME stands in for it.
		c.send(askConnect, "CONNECT ME "+c.target)
	}
}

func (c *chat) userCQ() {
	switch {
	case c.receiveOnly:
		c.say("* This modem is set to receive only; it cannot call.")
	case c.state != idle:
		c.say("* A general call is for finding someone to talk to; you are already connected or calling.")
	case c.cqOpen:
		c.say("* A general call is already on its way.")
	case !c.cqAt.IsZero() && c.now().Sub(c.cqAt) < cqEvery:
		left := cqEvery - c.now().Sub(c.cqAt)
		c.say("* One general call every 30 seconds: try again in %d s.", int((left+time.Second-1)/time.Second))
	default:
		c.send(askCQ, "CQFRAME ME")
	}
}

// ---- the modem's command socket ----

func (c *chat) modemLine(l string) {
	f := strings.Fields(l)
	if len(f) == 0 {
		return
	}
	switch f[0] {
	case "OK", "WRONG":
		if len(f) != 1 || len(c.replies) == 0 {
			return
		}
		what := c.replies[0]
		c.replies = c.replies[1:]
		c.answered(what, f[0] == "OK")
	case "BUFFER":
		if len(f) == 2 {
			if n, err := strconv.Atoi(f[1]); err == nil && n >= 0 {
				c.buffer(n)
			}
		}
	case "CONNECTED":
		c.connectedLine(f)
	case "DISCONNECTED":
		c.disconnected()
	case "PENDING", "PTT", "CANCELPENDING":
		c.bracket(f)
	case "CQ":
		if len(f) != 2 || f[1] != "NOTSENT" {
			break
		}
		switch {
		case c.cqOpen:
			c.cqOpen = false
			c.say("* The general call was not sent: the channel stayed busy, or the modem was. Try /cq again.")
		case c.cqSaid:
			// The bracket that was read as this call's was another
			// station's call to us (see bracket). The modem's own word
			// on the call has now come, and it stands.
			c.cqSaid, c.cqAt = false, time.Time{}
			c.say("* Correction: the general call was not sent after all: the channel stayed busy, or the modem was. Try /cq again.")
		}
	case "CQFRAME":
		if len(f) >= 2 {
			c.say("* %s is calling anyone. /call %s to answer.", safe(f[1]), safe(f[1]))
		}
	case "SN":
		if len(f) == 2 {
			if _, err := strconv.ParseFloat(f[1], 64); err == nil {
				c.sn, c.snAt = f[1], c.now()
			}
		}
	case "HEARD":
		c.heardLine(f)
	case "DATAGRAM":
		c.datagram(f)
	}
}

// bracket reads PENDING, PTT ON and CANCELPENDING while a general call of
// ours is with the modem. There is no line for a call that went, so the
// only evidence is the transmitter keyed between the PENDING and the
// CANCELPENDING that bracket it.
//
// The same pair brackets a call from another station, and nothing says
// which is which (docs/TNC.md, Notifications). So nothing is announced on
// them: an incoming call is announced on CONNECTED. And a call to us that
// fails while our general call waits its turn reads here as our call having
// gone; if the modem then reports ours unsent, CQ NOTSENT corrects it.
func (c *chat) bracket(f []string) {
	if !c.cqOpen {
		return
	}
	switch {
	case f[0] == "PENDING":
		// What keyed before the bracket opened was not this call.
		c.cqKeyed = false
	case f[0] == "PTT" && len(f) == 2 && f[1] == "ON":
		c.cqKeyed = true
	case f[0] == "CANCELPENDING":
		c.cqOpen = false
		if c.cqKeyed {
			c.cqAt, c.cqSaid = c.now(), true
			c.say("* General call sent. A station that heard it may call you.")
		}
	}
}

func (c *chat) answered(what string, ok bool) {
	switch {
	case what == askChat && !ok:
		c.receiveOnly = true
		c.say("* This modem is set to receive only (-monitor). You can read what is said to everyone, and cannot call or send.")
	case what == askEveryone:
		c.everyone = ok
		if !ok {
			c.say("* This modem has no messages to everyone, so /all is not available.")
		}
	case what == askConnect && ok:
		c.say("* Calling %s... /bye gives up.", safe(c.target))
	case what == askConnect && !ok:
		if c.state == calling {
			c.state = idle
		}
		c.say("* The modem refused to call %s. Check the callsign; the modem's own log says why.", safe(c.target))
	case what == askCQ && ok:
		c.cqOpen, c.cqKeyed, c.cqSaid = true, false, false
	case what == askCQ && !ok:
		c.say("* The modem refused the general call. One is allowed every 30 seconds; try again shortly.")
	case strings.HasPrefix(what, askAll+" ") && !ok:
		ref := strings.TrimPrefix(what, askAll+" ")
		if l, known := c.all[ref]; known {
			delete(c.all, ref)
			c.say("> to everyone: %s  (NOT sent: the modem refused it. Its own log says why.)", l.text)
		}
	}
}

func (c *chat) connectedLine(f []string) {
	if len(f) < 4 {
		return
	}
	// Call order: the caller, then the callsign that was called. The far
	// station is the one this program called, or else the caller.
	peer := f[1]
	if c.state == calling && sameCall(f[2], c.target) {
		peer = f[2]
	}
	via := ""
	if len(f) > 5 && f[3] == "VIA" {
		via = " through " + safe(strings.Join(f[4:len(f)-1], " and "))
	}
	c.state, c.peer, c.hangup, c.withdrawn = connected, peer, false, false
	// A general call still with the modem has done its work or is beside
	// the point; nothing more is said of it.
	c.cqOpen = false
	c.queue, c.flight = nil, nil
	c.say("* Connected to %s%s%s. Type to talk; /bye hangs up.", safe(c.peer), via, c.signal())
	// What arrived on the data socket just before this line was read is
	// this session's: see dataBytes. Anything older is nobody's.
	if c.now().Sub(c.heldAt) > lateData {
		c.partial = nil
	}
	c.lines()
}

func (c *chat) signal() string {
	if c.sn == "" || c.now().Sub(c.snAt) > snFresh {
		return ""
	}
	return " (signal " + c.sn + " dB)"
}

// buffer reads one BUFFER line: octets the modem has accepted and the far
// modem has not acknowledged, all writes together. The lines in flight count
// as delivered when the figure has been above 0 since they were written and
// is 0 again with the session still up, and by nothing else: a 0 with no
// figure above it in between may be older than the write (docs/TNC.md,
// "Knowing that data arrived").
func (c *chat) buffer(n int) {
	c.lastBuf = n
	if (c.state != connected && c.state != closing) || len(c.flight) == 0 {
		c.pump()
		return
	}
	if n > 0 {
		c.nonzero = true
		return
	}
	if !c.nonzero {
		return
	}
	took := c.now().Sub(c.wroteAt).Seconds()
	for _, l := range c.flight {
		c.say("> %s  (delivered to %s's modem, %.1f s)", l.text, safe(c.peer), took)
	}
	c.flight = nil
	c.pump()
}

func (c *chat) disconnected() {
	switch c.state {
	case calling:
		switch {
		case c.withdrawn:
			c.say("* Stopped calling %s.", safe(c.target))
		default:
			// The line carries no reason: a call that was declined and
			// one nobody heard differ only in how long they took.
			c.say("* No connection to %s after %d s: it did not answer, or it declined (busy or not taking calls). "+
				"If it is on the air, both stations must run the same -profile.",
				safe(c.target), int(c.now().Sub(c.callAt).Seconds()))
		}
	case connected, closing:
		c.flush()
		for _, l := range append(c.flight, c.queue...) {
			// Not "lost": with only the acknowledgements failing, the
			// far station has the line and this one is told the link
			// dropped.
			c.say("> %s  (NOT confirmed: the connection ended first. It may not have arrived.)", l.text)
		}
		if c.state == closing {
			c.say("* Disconnected from %s.", safe(c.peer))
		} else {
			c.say("* The connection to %s has ended: it hung up, or the radio link was lost.", safe(c.peer))
		}
		c.endedAt = c.now()
	default:
		// A general call's bracket ends with CANCELPENDING and a refused
		// incoming call says nothing, so a DISCONNECTED read with no call
		// and no session known is not this program's to explain.
		return
	}
	c.state, c.queue, c.flight, c.hangup, c.withdrawn = idle, nil, nil, false, false
	if c.quit {
		c.done = true
	}
}

// heardLine reads the answer to HEARD: a count line, then that many entry
// lines, most recently heard first. The two are told apart by their length:
// the count line has one field after the word and an entry at least four.
func (c *chat) heardLine(f []string) {
	if len(f) == 2 && c.heardAsk > 0 {
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 0 {
			return
		}
		c.heardAsk--
		c.heardLeft = n
		if n == 0 {
			c.say("* No station has been heard since the modem started.")
		}
		return
	}
	if c.heardLeft > 0 && len(f) >= 5 {
		c.heardLeft--
		signal := ""
		if len(f) >= 6 {
			signal = ", signal " + safe(f[5]) + " dB"
		}
		c.say("* Heard %s %s ago%s.", safe(f[1]), safe(f[2]), signal)
	}
}

// datagramWhy turns the modem's reason word for a datagram that did not go
// into something the operator can act on.
var datagramWhy = map[string]string{
	"BUSY":     "the modem is busy with a call or a connection. Try again when it is over.",
	"MONITOR":  "this modem is set to receive only.",
	"NOTKEYED": "the channel stayed busy, or the modem was. Nothing was transmitted; try again.",
	"RATE":     "one message to everyone is allowed every 30 seconds. Try again shortly.",
	"TOOLONG":  "it is too long for this modem's settings. Shorten it and try again.",
	"TXERROR":  "something went wrong while transmitting, and it may not have gone out. Wait 30 seconds before trying again.",
}

func (c *chat) datagram(f []string) {
	switch {
	case len(f) == 3 && f[1] == "SENT":
		if l, ok := c.all[f[2]]; ok {
			delete(c.all, f[2])
			// It left this transmitter. Nothing acknowledges a datagram,
			// so nothing more can be said.
			c.say("> to everyone: %s  (sent; nobody confirms a message to everyone)", l.text)
		}
	case len(f) == 4 && f[1] == "FAILED":
		l, ok := c.all[f[2]]
		if !ok {
			return
		}
		delete(c.all, f[2])
		why := datagramWhy[f[3]]
		if why == "" {
			// The set of reasons may grow; a word not known here is
			// still a failure.
			why = "the modem gave the reason " + safe(f[3]) + "."
		}
		c.say("> to everyone: %s  (NOT sent: %s)", l.text, why)
	case len(f) == 6 && f[1] == "RX":
		// Kind 2 is octets an application defines, so other programs may
		// use it for something that is not text; kinds 0 and 1 are not
		// text at all. What is not kind 2 and UTF-8 is not shown, and
		// nothing is said about it.
		if f[3] != "2" {
			return
		}
		b, err := base64.StdEncoding.Strict().DecodeString(f[5])
		if err != nil || !utf8.Valid(b) {
			return
		}
		text := strings.TrimRight(string(b), "\r\n")
		if strings.TrimSpace(text) == "" {
			return
		}
		c.say("%s to everyone: %s", safe(f[2]), safe(text))
	}
}

// ---- the modem's data socket ----

// dataBytes takes what the far station sent. The modem writes CONNECTED
// before a session's first data and DISCONNECTED after its last, but on two
// sockets, and this program reads them on two goroutines, so a few octets
// can reach here on the wrong side of either line. Data that arrives with no
// session known is therefore the tail of the one that has just ended, if one
// has, and otherwise is kept for the CONNECTED that is about to be read. It
// is never shown under a callsign it might not belong to.
func (c *chat) dataBytes(b []byte) {
	held := len(c.partial) > 0
	c.partial = append(c.partial, b...)
	switch {
	case c.state == connected || c.state == closing:
		c.lines()
	case c.peer != "" && c.now().Sub(c.endedAt) < lateData:
		c.flush()
	case len(c.partial) > maxHeld:
		c.partial = nil
	case !held:
		c.heldAt = c.now()
	}
}

// lines shows every whole line received so far. Text is one line per
// message, ended by a line feed; a carriage return in front of it is
// dropped, since the far program need not be this one.
func (c *chat) lines() {
	for {
		i := strings.IndexByte(string(c.partial), '\n')
		if i < 0 {
			if len(c.partial) > maxPartial {
				c.flush()
			}
			return
		}
		c.show(string(c.partial[:i]))
		c.partial = c.partial[i+1:]
	}
}

// flush shows everything received, whole lines and what has no line end yet.
func (c *chat) flush() {
	for _, text := range strings.Split(string(c.partial), "\n") {
		c.show(text)
	}
	c.partial = nil
}

func (c *chat) show(text string) {
	text = strings.TrimSuffix(text, "\r")
	if strings.TrimSpace(text) != "" {
		c.say("%s: %s", safe(c.peer), safe(text))
	}
}

// ---- the clock ----

func (c *chat) tick() {
	if (c.state != connected && c.state != closing) || len(c.flight) == 0 {
		return
	}
	since := c.now().Sub(c.wroteAt)
	if !c.nonzero && since >= unseenAfter {
		// The modem has said nothing about this write. Asking it with a
		// BUFFER query would not help: the answer has no order against
		// DISCONNECTED and can come before the modem has read the write.
		for _, l := range c.flight {
			c.say("> %s  (sent, NOT confirmed: the modem reported nothing about it.)", l.text)
		}
		c.flight = nil
		c.pump()
		return
	}
	if !c.noticed && since >= slowAfter {
		c.noticed = true
		c.say("* Still trying to get your last line through to %s...", safe(c.peer))
	}
}
