// Command sterna-chat is a keyboard-to-keyboard chat for a running sterna
// modem: call a station or be called, type lines to each other, and say a
// short line to every station in range.
//
// It is a separate program from the modem on purpose. sterna is a modem and
// stays one; applications live outside it, on its host interface. This one
// knows the modem only through docs/TNC.md, the two TCP sockets and the
// lines that document lists, and its non-test files import nothing of this
// module, so that it could be written again from that document alone, in any
// language. Where the document was found not to be enough, that was a fault in
// the document and was fixed there. docs/CHAT.md describes what it does and
// why.
//
// It does not identify the station, and must not try: the modem identifies
// every transmission under the callsign it was started with, and no client
// can change that.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// What reaches the state machine, from three readers, in one order.
type event struct {
	kind eventKind
	text string
	data []byte
}

type eventKind int

const (
	fromUser eventKind = iota
	fromModem
	fromData
	userGone  // end of the operator's input
	modemGone // the command socket ended
	dataGone  // the data socket ended
)

// writeWait bounds one write to the modem. It answers at once; the bound is
// so that a modem that has stopped reading ends the program with a reason
// and does not hang it.
const writeWait = 10 * time.Second

var (
	errModemLost = errors.New("lost the connection to the modem: it stopped, or another program took it over")
	errDataLost  = errors.New("lost the data connection to the modem: it stopped, another program took it over, " +
		"or it could not hand this program what it received")
)

// run joins the state machine to a modem and a terminal, and returns when
// the operator leaves (nil) or the modem is lost.
func run(host string, port int, in io.Reader, out io.Writer) error {
	cmd, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("no modem at %s port %d: start 'sterna run' first (%w)", host, port, err)
	}
	defer cmd.Close()
	// The data socket is opened before anything is sent and read all the
	// time: a modem that cannot hand received data to its client ends the
	// session (docs/TNC.md, "The data socket").
	data, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port+1)))
	if err != nil {
		return fmt.Errorf("the modem's data port, %d: %w", port+1, err)
	}
	defer data.Close()

	events := make(chan event, 64)
	stop := make(chan struct{})
	defer close(stop)
	post := func(e event) bool {
		select {
		case events <- e:
			return true
		case <-stop:
			return false
		}
	}
	go func() {
		// A line from the modem ends with a carriage return, and what a
		// stream ends with, without one, is not a line (docs/TNC.md).
		r := bufio.NewReader(cmd)
		for {
			l, err := r.ReadString('\r')
			if err != nil {
				post(event{kind: modemGone})
				return
			}
			if !post(event{kind: fromModem, text: strings.Trim(l, "\r\n")}) {
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := data.Read(buf)
			if n > 0 && !post(event{kind: fromData, data: append([]byte(nil), buf[:n]...)}) {
				return
			}
			if err != nil {
				post(event{kind: dataGone})
				return
			}
		}
	}()
	go func() {
		r := bufio.NewReader(in)
		for {
			l, err := r.ReadString('\n')
			if l != "" && !post(event{kind: fromUser, text: l}) {
				return
			}
			if err != nil {
				post(event{kind: userGone})
				return
			}
		}
	}()

	var lost error
	c := newChat()
	c.now = time.Now
	c.print = func(s string) { fmt.Fprintln(out, s) }
	c.cmd = func(s string) {
		_ = cmd.SetWriteDeadline(time.Now().Add(writeWait))
		// One carriage return ends a command, never a line feed as well.
		if _, err := io.WriteString(cmd, s+"\r"); err != nil && lost == nil {
			lost = errModemLost
		}
	}
	c.data = func(b []byte) {
		_ = data.SetWriteDeadline(time.Now().Add(writeWait))
		if _, err := data.Write(b); err != nil && lost == nil {
			lost = errDataLost
		}
	}
	c.start()

	clock := time.NewTicker(250 * time.Millisecond)
	defer clock.Stop()
	for !c.done && lost == nil {
		select {
		case e := <-events:
			switch e.kind {
			case fromUser:
				c.userLine(e.text)
			case fromModem:
				c.modemLine(e.text)
			case fromData:
				c.dataBytes(e.data)
			case userGone:
				// The end of the input is the operator leaving: as /quit,
				// so a session is hung up and not dropped.
				c.userLine("/quit")
			case modemGone:
				lost = errModemLost
			case dataGone:
				lost = errDataLost
			}
		case <-clock.C:
			c.tick()
		}
	}
	c.leave()
	return lost
}

func main() {
	fs := flag.NewFlagSet("sterna-chat", flag.ExitOnError)
	host := fs.String("host", "127.0.0.1", "address of a running 'sterna run'")
	port := fs.Int("port", 8300, "its command port; the data port is this plus one")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "sterna-chat: type to another station through a running sterna modem.")
		fmt.Fprintln(fs.Output(), "Start 'sterna run' first; the station's callsign is the modem's. See docs/CHAT.md.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[1:])
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "sterna-chat: unexpected argument %q\n", fs.Arg(0))
		os.Exit(2)
	}
	if err := run(*host, *port, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sterna-chat:", err)
		os.Exit(1)
	}
}
