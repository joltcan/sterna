package tnc

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/joltcan/sterna/internal/arq"
)

// The DATAGRAM lines: unconnected datagrams (SPEC §30.15) on the command
// port. A sterna extension, not part of the VARA dialect. The lines are
// shaped so that they could be shared with the DATAGRAM lines proposed for
// vardeFM (its issue #26: `DATAGRAM ON|OFF`, a send with a reference, and
// SENT, FAILED and RX lines), which is the one other open design for this
// that the project knows of; docs/TNC.md says what is that proposal's shape
// and what is sterna's own choice where it recorded none.
//
// Three things here are not like the rest of the command port, and each is
// the reason for something below.
//
// Content another station chose reaches the socket. Everywhere else the
// only strings from the air are validated callsigns. So content travels as
// one base64 token and never any other way: its alphabet has no whitespace
// and no control character, so nothing sent over the air can end a line or
// start a field.
//
// The words that follow such a token on the socket (IAMALIVE, BUFFER,
// CONNECTED, a callsign) are all in the base64 alphabet. A line cut short by
// a client that stalled, with the next line written after it, would be a
// well-formed token that decodes to content nobody sent, the one way this
// interface could hand over wrong content and not merely none. So a
// DATAGRAM line that is written in part closes the connection (replyWhole).
//
// An outcome names a reference the client chose. Written to whichever
// client is attached when it is known, as CQ NOTSENT is, it would tell a
// client that took the port over about a datagram it never sent, under a
// reference it may be using itself. So an outcome goes to the connection
// that asked and to no other.

const (
	datagramSent   = "DATAGRAM SENT"
	datagramFailed = "DATAGRAM FAILED"
	datagramRX     = "DATAGRAM RX"

	// The reasons a datagram answered OK was not sent, or cannot be vouched
	// for. A closed set of fixed words: nothing of an error's text goes to
	// the socket.
	reasonBusy     = "BUSY"     // a session, a call, a probe, a general call or another datagram
	reasonMonitor  = "MONITOR"  // the station is receive-only
	reasonNotKeyed = "NOTKEYED" // taken up or not, nothing was transmitted
	reasonRate     = "RATE"     // inside the interval
	reasonTooLong  = "TOOLONG"  // over the cap, the waveform's frame or the keyed-time limit
	reasonTXError  = "TXERROR"  // it failed keyed, or the radio cannot say

	// maxDatagramRef bounds the reference a client names its datagram with.
	// It is echoed on a line, so it is short and of an alphabet that cannot
	// split one; and it has no slash, so no reference makes a line's last
	// field read as an HTTP version (httpShaped).
	maxDatagramRef = 32
)

// datagramReasons is every reason, for the test that holds the documents to
// them.
var datagramReasons = []string{reasonBusy, reasonMonitor, reasonNotKeyed, reasonRate, reasonTooLong, reasonTXError}

// datagramReason is the word for why the link layer did not send, or cannot
// vouch for, a datagram.
//
// The order is the point. What the run loop refuses is marked as having
// keyed nothing as well as with its own reason, and the reason is the more
// useful word. Anything that is none of them failed after the transmitter
// keyed, or on a radio that does not count its keyups: the identification
// may have gone out, and the interval is running.
func datagramReason(err error) string {
	switch {
	case errors.Is(err, arq.ErrDatagramTooLong):
		return reasonTooLong
	case errors.Is(err, arq.ErrDatagramRate):
		return reasonRate
	case errors.Is(err, arq.ErrDatagramBusy):
		return reasonBusy
	case errors.Is(err, arq.ErrNotKeyed):
		return reasonNotKeyed
	}
	return reasonTXError
}

// datagramKind reads the kind field: one to three digits, no sign and no
// leading zero, 0 to 255. One spelling per value, because this line is meant
// to be shared and two implementations that each take what their library's
// integer parser takes would not accept the same lines: strconv.Atoi reads
// +2, 002 and -0, as it read BW+2300 before that was closed.
func datagramKind(tok string) (uint8, bool) {
	if len(tok) == 0 || len(tok) > 3 || (len(tok) > 1 && tok[0] == '0') {
		return 0, false
	}
	n := 0
	for i := 0; i < len(tok); i++ {
		if tok[i] < '0' || tok[i] > '9' {
			return 0, false
		}
		n = n*10 + int(tok[i]-'0')
	}
	if n > 255 {
		return 0, false
	}
	return uint8(n), true
}

// datagramContent decodes the base64 field: the standard alphabet of RFC
// 4648 section 4, padded, and canonical, which is to say exactly the token
// that encoding the content again gives. One spelling per content, for the
// reason the kind has one: this decoder takes non-zero trailing bits even
// when told to be strict about padding only, so aGl= and aGk= both read as
// "hi", and it skips a line end inside a token; two implementations would
// disagree about which lines are well formed. Empty content is not a
// datagram.
func datagramContent(tok string) ([]byte, bool) {
	b, err := base64.StdEncoding.DecodeString(tok)
	if err != nil || len(b) == 0 || base64.StdEncoding.EncodeToString(b) != tok {
		return nil, false
	}
	return b, true
}

// validDatagramRef reports whether tok can name a datagram: 1 to 32
// characters of A-Z a-z 0-9 . _ -
func validDatagramRef(tok string) bool {
	if len(tok) == 0 || len(tok) > maxDatagramRef {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// handleDatagram answers a DATAGRAM command read from conn: the switch, or
// a send.
//
// From conn, and not from whoever is the client: a displaced client's
// reader is still handling the lines that were in its buffer when it was
// displaced (up to 4096 octets of them), and reply writes to the client
// that displaced it. Such a line is dropped here, unanswered: its DATAGRAM
// ON would opt the new client in to content it never asked for, its send
// would key the transmitter for a client that has gone and report the
// outcome under a reference the new client did not choose, and its OK or
// WRONG would be read by the new client as the answer to a command of its
// own. Every decision is taken under dgMu, which the takeover holds too,
// so a line is wholly before a takeover or wholly after it.
func (s *Server) handleDatagram(conn net.Conn, args []string) {
	s.dgMu.Lock()
	s.mu.Lock()
	current := conn != nil && s.cmdConn == conn
	on := current && s.datagramConn == conn
	callBusy := s.cqInFlight || s.callInFlight
	s.mu.Unlock()
	if !current {
		s.dgMu.Unlock()
		s.log.Debug("dropped a DATAGRAM line from a command client that has been displaced")
		return
	}
	if len(args) == 1 && (args[0] == "ON" || args[0] == "OFF") {
		// Exactly ON or OFF, as PROBERESPOND takes them. Receiving is what
		// a monitor station is for, so this is not refused under -monitor;
		// and WRONG to DATAGRAM ON is how a host finds a modem without the
		// feature, so it must not mean anything else.
		s.mu.Lock()
		if args[0] == "ON" {
			s.datagramConn = conn
		} else {
			s.datagramConn = nil
		}
		s.mu.Unlock()
		s.syncDatagrams()
		s.dgMu.Unlock()
		s.replyTo(conn, "OK")
		return
	}
	if len(args) != 3 || !on {
		s.dgMu.Unlock()
		// No send without the opt-in: every DATAGRAM line this station
		// writes is then one the client asked to be sent.
		s.logRefusedVerb("DATAGRAM", "refused DATAGRAM: not ON, OFF or a send of three fields "+
			"after DATAGRAM ON", "fields", len(args), "datagrams_on", on)
		s.replyTo(conn, "WRONG")
		return
	}
	kind, okKind := datagramKind(args[0])
	content, okContent := datagramContent(args[1])
	if !okKind || kind != arq.DatagramKindOctets || !okContent || !validDatagramRef(args[2]) {
		s.dgMu.Unlock()
		s.logRefusedVerb("DATAGRAM", "refused DATAGRAM: a send is <kind> <base64> <reference>, "+
			"with kind 2, padded canonical base64 of at least one octet and a reference of "+
			"1 to 32 letters, digits, dots, underscores and hyphens")
		s.replyTo(conn, "WRONG")
		return
	}
	ref := args[2]
	// Well formed, so it is answered OK and then with exactly one outcome.
	// Everything from here that stops it is an outcome with a reason, so a
	// client reads one stream of results and not two.
	//
	// Decided now, in this goroutine and before dgMu is let go: a refusal
	// costs no goroutine, so a burst of lines is a burst of answers and one
	// transmission; and a connection that is displaced a moment later was
	// the client when its datagram was admitted.
	var (
		send   func() error
		reason string
		err    error
	)
	send, reason, err = s.admitDatagram(kind, content, callBusy)
	s.dgMu.Unlock()
	s.replyTo(conn, "OK")
	fail := func(reason string, err error) {
		s.logDatagramFailure(reason, err)
		s.replyWhole(conn, datagramFailed+" "+ref+" "+reason)
	}
	if reason != "" {
		fail(reason, err)
		return
	}
	// Admitted, so there is one of these at a time: the link layer holds
	// its gate until send returns. Not behind txMu, which would have the
	// datagram wait out a general call and go when it ended; the link layer
	// gives it back if it is not taken up promptly.
	go func() {
		if err := send(); err != nil {
			fail(datagramReason(err), err)
			return
		}
		s.mu.Lock()
		s.datagramFailLogged = ""
		s.mu.Unlock()
		s.log.Debug("datagram sent", "ref", ref, "bytes", len(content))
		s.replyWhole(conn, datagramSent+" "+ref)
	}()
}

// logDatagramFailure reports a datagram that was not sent: a reason the
// first time it comes, and at Debug while it repeats. A client that asks
// again each time it is refused gets here as fast as it can write lines.
func (s *Server) logDatagramFailure(reason string, err error) {
	s.mu.Lock()
	repeat := s.datagramFailLogged == reason
	s.datagramFailLogged = reason
	s.mu.Unlock()
	say := s.log.Info
	if repeat {
		say = s.log.Debug
	}
	say("datagram not sent", "reason", reason, "err", err)
}

// replyDatagram writes a received datagram to the client, if it asked.
func (s *Server) replyDatagram(d arq.Datagram) {
	s.mu.Lock()
	conn := s.datagramConn
	s.mu.Unlock()
	if conn == nil {
		// The link layer was told to stop when the client that asked went;
		// this is one that was already on its way.
		return
	}
	if d.Source == "" || strings.ContainsAny(d.Source, " \t\r\n") {
		// The two words and four fields, or nothing. The link layer hands over only a source
		// that wire.Decode validated, so this is for a Session that is not
		// the link layer.
		s.log.Info("a datagram with no usable source was not reported", "source", d.Source)
		return
	}
	// The receiver's newest measurement, as the SN line gives it, and not
	// tied to this frame. A dash where there is none younger than a minute:
	// the field is always there, so the content is always the last token.
	snr := "-"
	if v, ok := s.freshSN(); ok {
		snr = fmt.Sprintf("%.1f", v)
	}
	s.replyWhole(conn, fmt.Sprintf("%s %s %d %s %s", datagramRX, d.Source, d.Kind, snr,
		base64.StdEncoding.EncodeToString(d.Content)))
}

// replyWhole writes one line to conn, if conn is still the command client,
// and closes conn if the line went out in part.
//
// To conn and not to whoever is attached: see the note at the top. Closed on
// a part write, where reply leaves the connection open: a line without its
// terminator is continued by the next one, and for these lines the result
// can be a well-formed token or reference that nobody sent. The close comes
// before anything else, the log line included, and with no other line let
// in between (writeLine). The client sees its stream end, with the cut line
// as the last thing in it: docs/TNC.md tells it to discard a line that has
// no terminator. A write that put nothing on the wire tore nothing, and
// the line is dropped as a datagram's may be.
func (s *Server) replyWhole(conn net.Conn, msg string) {
	if conn == nil {
		return
	}
	s.writeLine(conn, msg, true)
}

// admitDatagram is the one way a datagram is admitted, whichever port asked:
// the word for why not, or the function that sends it. Called with dgMu
// held.
func (s *Server) admitDatagram(kind uint8, content []byte, callBusy bool) (send func() error, reason string, err error) {
	switch {
	case s.cfg.Monitor:
		// Said here for the word. The guarantee is the radio's interlock,
		// which would refuse the frames all the same.
		return nil, reasonMonitor, nil
	case callBusy:
		// A call, a probe or a general call of this station's own is with
		// the link layer, which serves one request at a time. The datagram
		// would wait behind it and be given back after five seconds; said
		// at once, and as what it is.
		return nil, reasonBusy, nil
	}
	if send, err = s.sess.AdmitDatagram(kind, content); err != nil {
		return nil, datagramReason(err), err
	}
	return send, "", nil
}

// syncDatagrams tells the link layer whether anybody wants received
// datagrams: the command client that sent DATAGRAM ON, or the KISS port,
// whose clients ask by connecting. One place, so that the command client
// going does not switch off what the KISS port is still reading. Called
// with dgMu held: two callers that each read the state and then told the
// link layer could otherwise tell it in the other order.
func (s *Server) syncDatagrams() {
	s.mu.Lock()
	on := s.datagramConn != nil || s.kissOn
	s.mu.Unlock()
	s.sess.SetDatagrams(on)
}
