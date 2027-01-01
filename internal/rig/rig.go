// Package rig controls a transceiver through hamlib's rigctld daemon.
//
// Talking to rigctld over TCP rather than linking hamlib directly is a
// deliberate choice with two payoffs. First, it keeps the build free of cgo, so
// a single `go build` still cross-compiles to a Raspberry Pi. Second, and more
// importantly, a radio's CAT serial port can only be held by one process at a
// time — and the clients that drive this modem (Pat, Winlink Express) often do
// their own rig control. rigctld exists precisely to multiplex one radio across
// several clients, so going through it means the modem and the client can share
// a rig instead of fighting over the port.
//
// A Controller satisfies the PTT keyer interface, so a station that already
// runs rigctld needs no separate PTT wiring at all.
package rig

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultAddr is rigctld's conventional listening address.
const DefaultAddr = "127.0.0.1:4532"

// Mode is a radio operating mode as hamlib names it.
type Mode string

const (
	ModeFM  Mode = "FM"
	ModeUSB Mode = "USB"
)

// Controller is a connection to rigctld.
type Controller struct {
	mu   sync.Mutex
	addr string
	conn net.Conn
	br   *bufio.Reader

	timeout time.Duration
	// closed is set by Close. A closed controller does not key: see Key.
	closed bool
}

// errClosed is what Key reports after Close.
var errClosed = errors.New("rig: the controller is closed")

// Dial connects to rigctld. An empty address means DefaultAddr; a bare host or
// port is completed sensibly, so "localhost", ":4532" and a full host:port all
// work.
func Dial(addr string) (*Controller, error) {
	addr = strings.TrimSpace(addr)
	switch {
	case addr == "":
		addr = DefaultAddr
	case strings.HasPrefix(addr, ":"):
		addr = "127.0.0.1" + addr
	case !strings.Contains(addr, ":"):
		addr += ":4532"
	}
	c := &Controller{addr: addr, timeout: 3 * time.Second}
	if err := c.connect(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Controller) connect() error {
	conn, err := net.DialTimeout("tcp", c.addr, c.timeout)
	if err != nil {
		return fmt.Errorf("rig: connecting to rigctld at %s: %w (is rigctld running? try: rigctld -m <model> -r <device>)", c.addr, err)
	}
	c.conn = conn
	c.br = bufio.NewReader(conn)
	return nil
}

func (c *Controller) reset() {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
		c.br = nil
	}
}

// exchange sends one command and reads the reply lines it produces.
//
// rigctld answers a command that returns no data with "RPRT <code>", where 0
// means success and anything else is a hamlib error. Commands that return data
// emit that data as bare lines instead, with no RPRT at all — so the number of
// lines expected has to come from the caller. With none expected, "RPRT 0"
// is the only reply that counts as success.
func (c *Controller) exchange(cmd string, wantLines int) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exchangeLocked(cmd, wantLines)
}

func (c *Controller) exchangeLocked(cmd string, wantLines int) ([]string, error) {
	if c.conn == nil {
		if err := c.connect(); err != nil {
			return nil, err
		}
	}
	_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := fmt.Fprintf(c.conn, "%s\n", cmd); err != nil {
		c.reset()
		return nil, fmt.Errorf("rig: writing %q: %w", cmd, err)
	}

	lines := make([]string, 0, wantLines)
	for i := 0; i < max(wantLines, 1); i++ {
		line, err := c.br.ReadString('\n')
		if err != nil {
			c.reset()
			return nil, fmt.Errorf("rig: reading reply to %q: %w", cmd, err)
		}
		line = strings.TrimRight(line, "\r\n")
		// An error can arrive in place of the data we asked for.
		if strings.HasPrefix(line, "RPRT ") {
			code := strings.TrimPrefix(line, "RPRT ")
			if code == "0" {
				if wantLines == 0 {
					return nil, nil
				}
				// Success where data was expected: nothing more is coming.
				return lines, nil
			}
			return nil, fmt.Errorf("rig: %q failed: hamlib error %s", cmd, code)
		}
		if wantLines == 0 {
			// A command that returns no data is answered by its report and
			// by nothing else, so this line is the answer to something
			// asked earlier and the connection is out of step. It used to
			// be returned as success, and for "T 0" that is a release
			// believed on no word from rigctld that it was made: a
			// transmitter left keyed with nothing trying again. An error
			// has Unkey ask again and Key release. The connection goes
			// too: the report still to come on it would otherwise be read
			// as the answer to the next command, which may be that "T 0".
			c.reset()
			return nil, fmt.Errorf("rig: %q was answered with %q, not with a report: the connection to rigctld is out of step", cmd, line)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// Frequency reports the current VFO frequency in Hz.
func (c *Controller) Frequency() (int64, error) {
	lines, err := c.exchange("f", 1)
	if err != nil {
		return 0, err
	}
	if len(lines) == 0 {
		return 0, fmt.Errorf("rig: no frequency in reply")
	}
	hz, err := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("rig: unparsable frequency %q: %w", lines[0], err)
	}
	return hz, nil
}

// Mode reports the operating mode and its passband in Hz. A passband of zero
// means the radio did not report one.
func (c *Controller) Mode() (Mode, int, error) {
	lines, err := c.exchange("m", 2)
	if err != nil {
		return "", 0, err
	}
	if len(lines) == 0 {
		return "", 0, fmt.Errorf("rig: no mode in reply")
	}
	mode := Mode(strings.TrimSpace(lines[0]))
	passband := 0
	if len(lines) > 1 {
		if n, err := strconv.Atoi(strings.TrimSpace(lines[1])); err == nil {
			passband = n
		}
	}
	return mode, passband, nil
}

// SetMode changes the operating mode. A passband of zero asks the radio for its
// default for that mode, which is nearly always what you want.
func (c *Controller) SetMode(m Mode, passbandHz int) error {
	_, err := c.exchange(fmt.Sprintf("M %s %d", m, passbandHz), 0)
	return err
}

// StrengthDB reports the S-meter reading in dB relative to S9, which is how
// hamlib expresses it: 0 is S9, negative is weaker.
func (c *Controller) StrengthDB() (int, error) {
	lines, err := c.exchange("l STRENGTH", 1)
	if err != nil {
		return 0, err
	}
	if len(lines) == 0 {
		return 0, fmt.Errorf("rig: no signal strength in reply")
	}
	// Some backends answer with a float.
	f, err := strconv.ParseFloat(strings.TrimSpace(lines[0]), 64)
	if err != nil {
		return 0, fmt.Errorf("rig: unparsable signal strength %q: %w", lines[0], err)
	}
	return int(f), nil
}

// Keyed reports whether the transmitter is currently keyed.
func (c *Controller) Keyed() (bool, error) {
	lines, err := c.exchange("t", 1)
	if err != nil {
		return false, err
	}
	if len(lines) == 0 {
		return false, fmt.Errorf("rig: no PTT state in reply")
	}
	return strings.TrimSpace(lines[0]) != "0", nil
}

// Key asserts PTT, satisfying the modem's keyer interface.
//
// A key that fails is released before the error is returned, because the
// error does not say the rig is unkeyed. rigctld can obey "T 1" and its
// reply be lost: the read times out, the connection is reset, and the rig
// is transmitting. That used to be returned as a plain failure with no
// "T 0" sent (found by audit, 2026-12-27). A hamlib refusal gets the same
// release, since it says the command failed, not where the rig was left.
//
// The "T 0" goes down a fresh connection where the reply was lost or the
// write failed, because the old one has been reset by then. After a refusal
// the connection is still good and carries it; Unkey moves to a fresh one
// only if that first "T 0" fails.
//
// What this cannot cover: a rigctld that has not yet acted on the "T 1" when
// the "T 0" arrives on the new connection, and acts on it afterwards. And a
// rigctld that refuses both (radio off, CAT cable out) fails this release
// and the guard's after it, which ends in the guard's latch.
//
// A closed controller does not key. Every command reconnects when there is
// no connection, which is what makes the retries work, and it also meant a
// Key after Close connected again and keyed a rig that nothing would then
// release: Close had already sent its "T 0" (found by audit, 2026-12-27).
// The check and the "T 1" are under one lock with Close's mark, so a key
// that got in ahead of Close is followed by Close's release, and one behind
// it is refused. Only Key is refused: a release after Close is still sent.
func (c *Controller) Key() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errClosed
	}
	_, err := c.exchangeLocked("T 1", 0)
	c.mu.Unlock()
	if err == nil {
		return nil
	}
	if rerr := c.Unkey(); rerr != nil {
		return fmt.Errorf("%w; and the release sent after it failed too, so the transmitter may still be keyed: %w", err, rerr)
	}
	return err
}

// Unkey releases PTT. Releasing the transmitter is the one operation worth
// retrying on a fresh connection, because failing silently leaves the station
// transmitting.
//
// Both attempts are under one lock, so no key gets between a release that
// failed and its retry. After Close the release is still sent, on a
// connection made for it, and that connection is dropped again here: Close
// has already done its own reset and nothing else would, so it used to stay
// open to rigctld for the life of the process (found in review, 2026-12-28).
func (c *Controller) Unkey() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		defer c.reset()
	}
	_, err := c.exchangeLocked("T 0", 0)
	if err == nil {
		return nil
	}
	c.reset()
	if _, retryErr := c.exchangeLocked("T 0", 0); retryErr == nil {
		return nil
	}
	return err
}

// Close unkeys and disconnects.
func (c *Controller) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	_ = c.Unkey()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reset()
	return nil
}

// Hangup disconnects and sends the radio nothing: the way out for a
// connection that only read. Close is the keyer's, and releases PTT first,
// which is right for the connection that keys and wrong for any other:
// rigctld is shared so that the modem and a client can use one radio, and a
// release from a reader cuts short whatever another program is transmitting
// through it.
func (c *Controller) Hangup() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reset()
}

// String describes the connection for logs and status output.
func (c *Controller) String() string { return "rigctld " + c.addr }

// Readiness is the result of a pre-flight check against the radio.
type Readiness struct {
	Frequency int64
	Mode      Mode
	Passband  int
	// Problems lists things that will stop the modem working, in plain language.
	Problems []string
}

// Check reads back the radio's state and reports anything that will prevent the
// modem from working.
//
// This exists because the most common cause of "it does not decode" is a radio
// in the wrong mode: an FM waveform through an SSB filter produces nothing at
// all, and the operator has no way to see that from the modem's output. Reading
// the radio's own state turns a mystifying silence into one clear sentence.
func (c *Controller) Check(want Mode) Readiness {
	var r Readiness
	if hz, err := c.Frequency(); err != nil {
		r.Problems = append(r.Problems, "cannot read the frequency: "+err.Error())
	} else {
		r.Frequency = hz
	}

	mode, passband, err := c.Mode()
	if err != nil {
		r.Problems = append(r.Problems, "cannot read the mode: "+err.Error())
		return r
	}
	r.Mode, r.Passband = mode, passband

	if want != "" && !modeCompatible(mode, want) {
		r.Problems = append(r.Problems, fmt.Sprintf(
			"the radio is in %s but this waveform needs %s — an FM signal through an SSB filter will not decode at all",
			mode, want))
	}
	return r
}

// modeCompatible accepts the several names radios use for the same thing. FM
// and its packet variant are interchangeable for our purposes; which one a
// radio reports depends on whether audio is routed to the data port.
func modeCompatible(got, want Mode) bool {
	norm := func(m Mode) string {
		s := strings.ToUpper(strings.TrimSpace(string(m)))
		s = strings.TrimPrefix(s, "PKT")
		return strings.TrimSuffix(s, "-D")
	}
	return norm(got) == norm(want)
}
