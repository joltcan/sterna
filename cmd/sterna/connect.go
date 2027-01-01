package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/joltcan/sterna/wire"
)

// A client for sterna's own host interface.
//
// It deliberately goes through the TCP dialect on 8300/8301 rather than calling
// the link layer directly, which makes it a test of the interface as well as a
// way to move a file: if this works, Pat and VarAC are talking to something
// that behaves. It is also the only worked example of the dialect that ships
// with the modem, and the thing to read when writing a client of your own.
//
// It is not the start of an application. The decision that sterna stays a modem
// and that chat belongs in a separate program still holds — this is a
// bring-up and demonstration tool in the same family as `tx` and `rx`, and it
// earns its place by exercising the compatibility surface every real client
// depends on.

func cmdConnect(args []string) error {
	fs := newFlagSet("connect")
	host := fs.String("host", "127.0.0.1", "address of a running 'sterna run'")
	port := fs.Int("port", 8300, "command port; the data port is this plus one")
	mycall := fs.String("mycall", "", "your callsign (required)")
	target := fs.String("target", "", "callsign to call; leave empty to wait for a call instead")
	via := fs.String("via", "",
		"digipeater path to the target, comma separated, at most two hops "+
			"(-via N0DIGI). Each named station must be running with -digipeat "+
			"or the call goes nowhere: nothing relays uninvited")
	send := fs.String("send", "", "send this file once connected, then hang up")
	recv := fs.String("recv", "",
		"write received data to this file instead of to the terminal. A listener stays up "+
			"after a session ends, and each later session writes beside the file, to FILE.2, "+
			"FILE.3 and on, so that a later caller never overwrites what an earlier one sent")
	wait := fs.Duration("wait", 5*time.Minute,
		"when calling, give up if no session is established in this long. "+
			"Ignored when listening: a station waiting for a call waits until "+
			"you stop it")
	verbose := fs.Bool("v", false, "show PTT, busy and buffer notifications as they arrive")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*mycall) == "" {
		return fmt.Errorf("-mycall is required: the station must identify itself")
	}

	cmd, err := net.Dial("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		return fmt.Errorf("connecting to the command port: %w (is 'sterna run' started?)", err)
	}
	defer cmd.Close()
	data, err := net.Dial("tcp", net.JoinHostPort(*host, strconv.Itoa(*port+1)))
	if err != nil {
		return fmt.Errorf("connecting to the data port: %w", err)
	}
	defer data.Close()

	sess := &tncClient{cmd: cmd, verbose: *verbose,
		connected: make(chan string, 1), disconnected: make(chan struct{}),
		lost: make(chan struct{})}
	// Set before the reader starts, or the drain wait races it and reads the
	// zero value as "nothing outstanding" the instant a file is written.
	sess.buffered.Store(-1)
	go sess.readCommands()

	// Each command's answer is read before going on. The client ignored
	// them, so a modem that refused LISTEN ON (a -monitor station does)
	// left it printing "Listening" and waiting for ever, and a refused
	// CONNECT waited out the whole of -wait; and as the dialect's one worked
	// example it taught every reader to ignore a refusal.
	if err := sess.ask("MYCALL " + asciiUpper(*mycall)); err != nil {
		return err
	}
	listening := *target == ""

	// A listening station goes back to listening when a session ends, and
	// waits without a deadline. It used to share the caller's -wait and stop
	// after five minutes, which is the wrong shape entirely: a caller has
	// somewhere to give up to, and a station left monitoring a frequency does
	// not. Leaving it running overnight is the normal way to be reachable.
	for {
		if listening {
			if err := sess.ask("LISTEN ON"); err != nil {
				return err
			}
			fmt.Printf("Listening as %s. Waiting for a call — Ctrl-C to stop.\n",
				asciiUpper(*mycall))
		} else {
			cmd := "CONNECT " + asciiUpper(*mycall) + " " + asciiUpper(*target)
			if hops := splitPath(*via); len(hops) > 0 {
				cmd += " VIA " + strings.Join(hops, " ")
			}
			if err := sess.ask(cmd); err != nil {
				return err
			}
			fmt.Printf("Calling %s as %s...\n", asciiUpper(*target), asciiUpper(*mycall))
		}

		var who string
		var giveUp <-chan time.Time
		if !listening {
			giveUp = time.After(*wait)
		}
		select {
		case who = <-sess.connected:
		case <-sess.lost:
			// The command socket itself died, which is a different ending
			// from a session closing: no CONNECTED can ever arrive again,
			// and no channel here has a writer left. A listener that kept
			// waiting anyway was this client's one deadlock — the modem
			// restarted under it, the reader goroutine exited, and the
			// select below line 95 slept on channels nobody held until the
			// runtime called it: "all goroutines are asleep".
			return errModemLost
		case <-sess.done():
			// A session can end as it opens, its CONNECTED and DISCONNECTED
			// read together, and select picks among ready cases at random.
			// Taken here as a call that never opened, the session went
			// unreported and its CONNECTED stayed in the channel, for the
			// re-armed listener to take as a new session that was already
			// over. Against a stub modem that answers and hangs up at once,
			// the session went unreported in 12 runs of 40.
			opened := false
			select {
			case who = <-sess.connected:
				opened = true
			default:
			}
			if opened {
				break // to the session, which finds itself already over
			}
			// A call that ends before it opens. For a caller that is the
			// answer; for a listener it is just an unanswered ring, and the
			// station carries on monitoring.
			//
			// The caller is the station that gets no other hint. A profile
			// mismatch, the commonest dead link two newcomers build, is
			// explained only at the station that hears a carrier it cannot
			// decode, and the station that called hears nothing back at all.
			// DISCONNECTED does not say whether the call went unanswered or
			// was refused, so both are allowed for.
			if !listening {
				t := asciiUpper(*target)
				return fmt.Errorf("the call to %s did not open, and the modem's log says why. "+
					"If it went unanswered while %s is on the air, check that both stations "+
					"run the same -profile: a station on another profile cannot hear the call "+
					"at all, which from here looks exactly like nobody being there", t, t)
			}
			sess.rearm()
			continue
		case <-giveUp:
			return fmt.Errorf("no session after %s; giving up", *wait)
		}
		// who is the far station's callsign as it came off the air, and
		// this line starts every session, so it is filtered as the chat
		// lines are rather than trusting what the callsign check admits.
		fmt.Printf("Connected: %s\n", terminalSafe(who))

		if *send != "" {
			return sess.sendFile(data, *send)
		}
		if err := sess.interactive(data, *recv, *mycall, *target, who); err != nil {
			return err
		}
		if !listening {
			return nil
		}
		sess.rearm()
	}
}

// errModemLost ends the client when the command socket dies.
var errModemLost = errors.New("lost the connection to the modem; is 'sterna run' still up?")

// replyWait bounds the wait for the modem's answer to a command. The modem
// answers at once; the bound is only so that one that never does is reported
// rather than waited on for ever.
const replyWait = 30 * time.Second

type tncClient struct {
	cmd     net.Conn
	verbose bool

	// replies holds a waiter for each command sent and not yet answered,
	// oldest first, or nil for a command nobody waits on. The modem answers
	// every command with OK or WRONG, in order, so the next answer to arrive
	// belongs to the oldest entry. replyMu also orders the writes, so that
	// the order of the entries is the order the modem saw the commands in,
	// whichever goroutine sent them.
	replyMu sync.Mutex
	replies []chan string

	connected    chan string
	disconnected chan struct{}
	// lost is closed when the command socket dies. disconnected ends one
	// session; lost ends them all — a listener re-arms after the former and
	// must exit on the latter, because the goroutine that feeds every other
	// channel here is gone.
	lost      chan struct{}
	closeOnce bool
	// mu guards disconnected and closeOnce, which a listening station replaces
	// between calls while the command reader may be closing them.
	mu sync.Mutex
	// stdinOnce keeps a single reader on the terminal across successive
	// sessions. Starting a second would leave two goroutines racing for the
	// operator's typing, and a line would go to whichever won.
	stdinOnce sync.Once
	// dataOnce keeps a single reader on the data socket for the same reason,
	// learned the same way: a reader per session never exits, so the leaked
	// reader from session N steals the first read of session N+1 and writes
	// it into a file that is already closed. Measured: a listening receiver's
	// second and later sessions each arrived exactly one read-chunk short,
	// missing their first 204 bytes.
	dataOnce sync.Once
	// sinkMu orders the single data reader against session changeover. The
	// reader delivers to the current session's sink when one is installed,
	// and otherwise into idle — a modem that starts forwarding the moment it
	// says CONNECTED can land the first bytes before the client has opened
	// the session's file, and those bytes belong to the session, not the
	// floor. Discarding them was this fix's own first bug.
	sinkMu sync.Mutex
	cur    *dataSink
	idle   []byte
	// chat is the transcript for the session in progress, swapped in by
	// interactive and read by the single terminal reader.
	chat     atomic.Value
	buffered atomic.Int64 // last BUFFER value, -1 until one arrives
	// bufSeq counts BUFFER notifications. The value alone cannot say whether a
	// transfer has drained: the modem reports BUFFER 0 while idle too, so a
	// wait for "zero" is satisfied before the first byte is even sent. Waiting
	// for a zero that arrived *after* the write is the difference between
	// timing the radio and timing a memcpy.
	bufSeq atomic.Int64
	// bufWake is closed at each BUFFER notification, and made again for the
	// next waiter to ask. It is what lets waitDrained end on the notification
	// itself; polling the two fields above from a timer is what rounded every
	// reported transfer time up to that timer. bufMu guards the channel: the
	// command reader closes it, a waiter asks for it.
	bufMu   sync.Mutex
	bufWake chan struct{}

	// recvSessions counts the sessions that have opened a -recv file, and
	// nextRecv is the number the next later one tries first. Only the
	// session loop touches either.
	recvSessions, nextRecv int
}

// recvFile opens the file one session's received bytes go to, and returns
// the name it opened. The first session writes the file the operator named;
// each later one a numbered sibling that did not exist, so nothing an
// earlier session wrote, or anything else already on disk, is overwritten.
//
// A listener re-arms after every session, and it used to reopen the named
// file each time: the next station to call, a stranger or the same sender
// retrying, truncated the transfer just received the moment it connected,
// before it had sent a byte. Appending instead would splice that caller's
// bytes onto a finished transfer and spoil both.
func (c *tncClient) recvFile(path string) (*os.File, string, error) {
	c.recvSessions++
	if c.recvSessions == 1 {
		c.nextRecv = 2
		f, err := os.Create(path)
		return f, path, err
	}
	for tries := 0; tries < 1000; tries++ {
		name := fmt.Sprintf("%s.%d", path, c.nextRecv)
		c.nextRecv++
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, name, err
		}
	}
	return nil, "", fmt.Errorf("no unused name beside %s for this session's data: "+
		"a thousand numbered files already exist there", path)
}

// send writes a command whose answer nobody waits for.
func (c *tncClient) send(line string) { c.sendFor(line, nil) }

func (c *tncClient) sendFor(line string, reply chan string) {
	c.replyMu.Lock()
	defer c.replyMu.Unlock()
	c.replies = append(c.replies, reply)
	// Carriage return only. Clients split their read buffer on \r, so a stray
	// newline becomes the first byte of the next token — see docs/TNC.md.
	fmt.Fprintf(c.cmd, "%s\r", line)
}

// ask sends a command and waits for the modem's answer. WRONG is the modem
// refusing it, and the modem logs the reason, which this side never sees.
func (c *tncClient) ask(line string) error {
	reply := make(chan string, 1)
	c.sendFor(line, reply)
	select {
	case r := <-reply:
		if r == "WRONG" {
			return fmt.Errorf("the modem refused %s; its log says why", line)
		}
		return nil
	case <-c.lost:
		return errModemLost
	case <-time.After(replyWait):
		return fmt.Errorf("the modem did not answer %s within %s", line, replyWait)
	}
}

// answered hands an OK or WRONG to whoever waits on the oldest command.
func (c *tncClient) answered(verb string) {
	c.replyMu.Lock()
	var w chan string
	if len(c.replies) > 0 {
		w, c.replies = c.replies[0], c.replies[1:]
	}
	c.replyMu.Unlock()
	if w != nil {
		w <- verb
	}
}

// readCommands consumes the command socket forever, turning notifications into
// channel sends. Everything on that socket is CR-delimited in both directions.
func (c *tncClient) readCommands() {
	// Closed on the way out: this goroutine is the sole writer of every
	// signal the client waits on, so its exit must itself be a signal.
	defer close(c.lost)
	rd := bufio.NewReader(c.cmd)
	for {
		line, err := rd.ReadString('\r')
		if err != nil {
			c.finish()
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		verb, rest, _ := strings.Cut(line, " ")
		switch v := strings.ToUpper(verb); v {
		case "OK", "WRONG":
			c.answered(v)
		case "CONNECTED":
			select {
			case c.connected <- rest:
			default:
			}
		case "DISCONNECTED":
			c.finish()
		case "BUFFER":
			if n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				c.noteBuffer(n)
			}
		case "IAMALIVE":
			// Keepalive on an idle socket; nothing to do, and noisy to print.
			continue
		}
		if c.verbose {
			fmt.Fprintf(os.Stderr, "  < %s\n", terminalSafe(line))
		}
	}
}

// noteBuffer records a BUFFER notification and wakes whoever waits on one.
// The value goes in before the count moves. The other way round, a waiter
// could see a count newer than its snapshot beside the value from before it,
// and the modem's idle BUFFER 0 would pass for the transfer's.
func (c *tncClient) noteBuffer(n int64) {
	c.buffered.Store(n)
	c.bufSeq.Add(1)
	c.bufMu.Lock()
	if c.bufWake != nil {
		close(c.bufWake)
		c.bufWake = nil
	}
	c.bufMu.Unlock()
}

// bufferChange is a channel closed at the next BUFFER notification.
func (c *tncClient) bufferChange() <-chan struct{} {
	c.bufMu.Lock()
	defer c.bufMu.Unlock()
	if c.bufWake == nil {
		c.bufWake = make(chan struct{})
	}
	return c.bufWake
}

func (c *tncClient) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closeOnce {
		c.closeOnce = true
		close(c.disconnected)
	}
}

// done is the channel closed when the current session ends. Read through a
// method because a listening station gets a fresh one per call, and the
// command reader closes it from its own goroutine.
func (c *tncClient) done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.disconnected
}

// rearm readies the client for the next call.
func (c *tncClient) rearm() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disconnected = make(chan struct{})
	c.closeOnce = false
}

// sendFile writes a file to the data socket and waits for the far end to
// acknowledge all of it before hanging up.
//
// BUFFER is the only flow-control signal the dialect has: it counts bytes
// accepted from us but not yet acknowledged by the other station. Hanging up
// while it is non-zero would discard exactly the traffic we came to send, so
// the wait for BUFFER 0 is the whole point rather than politeness.
func (c *tncClient) sendFile(data net.Conn, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	fmt.Printf("Sending %s (%d bytes)...\n", path, info.Size())

	before := c.bufSeq.Load()
	started := time.Now()
	wrote, err := io.Copy(data, f)
	if err != nil {
		return fmt.Errorf("sending: %w", err)
	}

	if err := c.waitDrained(before, wrote, true); err != nil {
		return err
	}
	elapsed := time.Since(started)
	// To a tenth of a second, and the tenth always printed. That tells this
	// line from the ones printed while the wait was polled: those were whole
	// seconds rounded up to a multiple of three, and a bytes/s figure taken
	// from one of them is a lower bound.
	fmt.Printf("Sent %d bytes in %.1fs (%.0f bytes/s). Hanging up.\n",
		info.Size(), elapsed.Seconds(), float64(info.Size())/elapsed.Seconds())

	c.send("DISCONNECT")
	select {
	case <-c.disconnected:
	case <-time.After(30 * time.Second):
		fmt.Fprintln(os.Stderr, "warning: no DISCONNECTED from the modem; closing anyway")
	}
	return nil
}

// waitDrained blocks until the far end has acknowledged everything queued since
// the caller's snapshot of bufSeq.
//
// Every path that finishes sending has to do this before hanging up. BUFFER is
// the only flow-control signal the dialect offers, and DISCONNECT does not wait
// for the radio: disconnecting straight after a write discards precisely the
// traffic that was just handed over. Chat found this the hard way — two typed
// lines vanished because end-of-input hung up while they were still queued.
//
// It returns on the BUFFER 0 notification itself. The check used to run only
// when the 3-second ticker fired, so every time sendFile reported was rounded
// up to a multiple of 3 s: a 2000-byte transfer over the air that the modem's
// log put at 6.2 s was reported as "9s (222 bytes/s)" (2026-11-13). The ticker
// now paces the progress lines and nothing else. What remains is the modem's
// own tick: sterna's looks for a changed BUFFER every 500 ms (pumpEvents in
// internal/tnc), so the zero arrives up to about half a second after the
// acknowledgement that caused it.
//
// wrote is what the caller handed to the data socket after its snapshot. A
// session that drops with no BUFFER report since then has not delivered those
// bytes as far as anyone can tell: the modem never said it had them, let alone
// that the far end did. That drop used to count as nothing outstanding, and on
// 2026-12-09 a VARA FM link that connected and then carried nothing for 157
// minutes ended in "Sent 2000 bytes in 9465.9s": not one BUFFER line in the
// whole session, and 0 bytes at the other station.
func (c *tncClient) waitDrained(before, wrote int64, progress bool) error {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		// Asked for before the check, so a notification that lands between
		// the check and the select has closed this channel and is not slept
		// through until the next one.
		changed := c.bufferChange()
		if c.bufSeq.Load() > before && c.buffered.Load() == 0 {
			return nil
		}
		select {
		case <-c.disconnected:
			if n := c.buffered.Load(); n > 0 {
				return fmt.Errorf("the session dropped with %d bytes unacknowledged", n)
			}
			if wrote > 0 && c.bufSeq.Load() == before {
				return fmt.Errorf("the session dropped before the modem reported any of the %d bytes acknowledged", wrote)
			}
			return nil
		case <-changed:
		case <-tick.C:
			if n := c.buffered.Load(); progress && n > 0 {
				fmt.Printf("  %d bytes still unacknowledged\n", n)
			}
		}
	}
}

// interactive copies the terminal to the radio and back, which is a chat
// session. With -recv it writes what arrives to a file instead, which is how
// the receiving end of a file transfer is run.
func (c *tncClient) interactive(data net.Conn, recvPath, mycall, target, who string) error {
	var out io.Writer
	var log *chatLog
	if recvPath != "" {
		f, name, err := c.recvFile(recvPath)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
		fmt.Printf("Writing everything received to %s. Ctrl-C when the transfer is finished.\n", name)
	} else {
		log = newChatLog(who, mycall, target)
		c.chat.Store(log)
		fmt.Println("Chat: type a line and press enter. Ctrl-C to hang up.")
	}

	sk := &dataSink{out: out, log: log}
	c.sinkMu.Lock()
	if len(c.idle) > 0 {
		sk.deliver(c.idle)
		c.idle = nil
	}
	c.cur = sk
	c.sinkMu.Unlock()
	c.dataOnce.Do(func() { go c.readData(data) })

	if recvPath == "" {
		c.stdinOnce.Do(func() { go func() { _ = c.readTyping(data) }() })
	}

	<-c.done()
	// Retire this session's sink before its file closes; bytes arriving in
	// the changeover gap collect in idle for the next session to claim.
	c.sinkMu.Lock()
	c.cur = nil
	c.sinkMu.Unlock()
	if log != nil {
		log.Close()
	}
	fmt.Printf("\nSession ended. %d bytes received.\n", sk.got.Load())
	return nil
}

// dataSink is one session's destination for received bytes.
type dataSink struct {
	out io.Writer
	log *chatLog
	got atomic.Int64
}

func (sk *dataSink) deliver(b []byte) {
	sk.got.Add(int64(len(b)))
	switch {
	case sk.log != nil:
		sk.log.Received(b)
	case sk.out != nil:
		_, _ = sk.out.Write(b)
	}
}

// idleCap bounds what the changeover buffer will hold. A megabyte is hours
// of this link's traffic; anything past it means no session is coming to
// claim the bytes, and holding more would just be the leak chapter again.
const idleCap = 1 << 20

// readData owns the data socket for the life of the process, delivering to
// whichever session's sink is current — one reader, many sessions, no
// goroutine leaked per call and no stolen first read.
func (c *tncClient) readData(data net.Conn) {
	buf := make([]byte, 4096)
	for {
		n, err := data.Read(buf)
		if n > 0 {
			c.sinkMu.Lock()
			if c.cur != nil {
				c.cur.deliver(buf[:n])
			} else if len(c.idle)+n <= idleCap {
				c.idle = append(c.idle, buf[:n]...)
			}
			c.sinkMu.Unlock()
		}
		if err != nil {
			c.finish()
			return
		}
	}
}

// readTyping owns the terminal for the life of the process, so a station that
// returns to listening after a QSO does not accumulate one reader per call.
func (c *tncClient) readTyping(data net.Conn) error {
	in := bufio.NewScanner(os.Stdin)
	before := c.bufSeq.Load()
	var wrote int64
	for in.Scan() {
		before = c.bufSeq.Load()
		text := in.Text()
		n, err := data.Write([]byte(text + "\n"))
		if err != nil {
			return err
		}
		wrote = int64(n)
		if log, _ := c.chat.Load().(*chatLog); log != nil {
			log.Sent(text)
		}
	}
	// Standard input ended, so the operator is done talking — but the
	// last line is still somewhere between here and the other station's
	// screen, and DISCONNECT does not wait for it.
	_ = c.waitDrained(before, wrote, false)
	c.send("DISCONNECT")
	return nil
}

// chatLog renders a QSO the way a chat client should: who said it, when, and
// in what order.
//
// The plain byte stream this replaces was unreadable as soon as both stations
// were talking — the operator's own lines and the far end's arrived in one
// undifferentiated column, and a message that took twenty seconds to cross
// appeared with nothing to say it was late. Callsign and clock fix both.
//
// The numbers are local, and deliberately not sent. What an operator wants
// from them is the assurance that nothing was missed, and on this link that
// assurance already exists lower down: the ARQ layer holds an out-of-order
// frame until the gap before it is filled and only then releases it, so a line
// cannot arrive early and a lost line cannot be skipped past. When repair
// fails the session ends and says so. Numbering the air would therefore spend
// airtime restating a guarantee the transport already makes; numbering the
// transcript costs nothing and still gives two operators a way to say "say 14
// again".
type chatLog struct {
	mu     sync.Mutex
	w      io.Writer
	n      int
	mine   string
	theirs string
	tty    bool
	rest   []byte // an incoming line that arrived in pieces
	now    func() time.Time
}

func newChatLog(who, mycall, target string) *chatLog {
	mine := asciiUpper(mycall)
	theirs := asciiUpper(target)
	// CONNECTED names both stations in call order, so which field is the far
	// end depends on who called. Take whichever one is not us.
	for _, f := range strings.Fields(who) {
		if u := asciiUpper(f); u != mine && wire.ValidCallsign(u) == nil {
			theirs = u
			break
		}
	}
	if theirs == "" {
		theirs = "PEER"
	}
	st, err := os.Stdout.Stat()
	return &chatLog{w: os.Stdout, now: time.Now, mine: mine, theirs: theirs,
		tty: err == nil && st.Mode()&os.ModeCharDevice != 0}
}

// line renders one entry. Held under the mutex so a message arriving while the
// operator is mid-sentence cannot interleave with their own echoed line.
func (c *chatLog) line(who, text string) {
	c.n++
	fmt.Fprintf(c.w, "%4d  %s  %-12s %s\n", c.n, c.now().Format("15:04:05"),
		"<"+terminalSafe(who)+">", terminalSafe(text))
}

// terminalSafe renders text that came off the air for the operator's
// terminal. It comes from a station nothing authenticates, and a terminal
// obeys what it is sent: a carriage return, an erase or an escape sequence in
// the middle of a line can overprint the transcript so that the far
// station's words read as the operator's own, retitle the window, or clear
// the screen. Controls (C0, DEL and C1), bidirectional formatting, which
// reorders what follows it on screen, and bytes that are not UTF-8 each
// become a dot, as rx's printable does; a tab becomes a space. Everything
// else is kept as sent, because the first QSO over this link was in Swedish.
func terminalSafe(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r == utf8.RuneError && size == 1, unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			b.WriteByte('.')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Sent redraws the line the terminal has just echoed, so the operator's own
// words appear in the same shape as everyone else's rather than as a bare
// string above them. Without a terminal there is nothing to redraw and the
// line is simply added.
func (c *chatLog) Sent(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tty {
		fmt.Fprint(c.w, "\033[1A\033[2K\r")
	}
	c.line(c.mine, text)
}

// Received folds a chunk of the incoming byte stream into whole lines. A
// message split across two reads is held rather than printed as two, which
// otherwise happens exactly when the channel is worst and the transcript is
// most worth trusting.
func (c *chatLog) Received(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rest = append(c.rest, b...)
	for {
		i := bytes.IndexByte(c.rest, '\n')
		if i < 0 {
			return
		}
		text := strings.TrimRight(string(c.rest[:i]), "\r")
		c.rest = c.rest[i+1:]
		if strings.TrimSpace(text) == "" {
			continue
		}
		c.line(c.theirs, text)
	}
}

// Close prints anything the far end sent without a final newline, which is
// otherwise silently dropped at the end of a session.
func (c *chatLog) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if text := strings.TrimRight(string(c.rest), "\r\n"); strings.TrimSpace(text) != "" {
		c.line(c.theirs, text)
	}
	c.rest = nil
}

// splitPath turns a comma-separated route into the hops the dialect wants,
// dropping empty entries so a trailing comma is a typo rather than a refusal.
func splitPath(v string) []string {
	var out []string
	for _, h := range strings.Split(v, ",") {
		if h = asciiUpper(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}
