package tnc

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/kiss"
)

// The KISS port: a third listener, off unless asked for, that carries the
// data of standard KISS data frames between sterna stations as unconnected
// datagrams of kind 3 (SPEC §30.15). On the air they are sterna's BEACON
// frames, not AX.25: only another sterna station with this port on hands
// them to a KISS client. Only the framing of the 1987 KISS description is
// spoken: no other modem's additions to it.
//
// A KISS client cannot be told anything. So every frame it writes is either
// sent or dropped, counted and logged, at once: none waits (SPEC §30.15.2
// forbids holding a datagram back). And the port reaches the transmitter
// only through admitDatagram, the way the DATAGRAM command does, so the
// monitor interlock, the session rule and the link layer's bounds are the
// same ones, met by both ports together.

const (
	// kissPortOffset is where the KISS port is: this far above the command
	// port. The data port is one above it already, so the next free number
	// needs no second setting.
	kissPortOffset = 2
	// kissMaxClients bounds the connections served at once. Each is sent
	// every frame received. More would be more goroutines and queues than a
	// station's one transmitter and one frame in thirty seconds are worth.
	kissMaxClients = 4
	// kissQueue is how many received frames wait for one client that is
	// not reading. The link layer's own lane holds eight (datagramQueue).
	kissQueue = 16
	// kissFrameMax is the most the decoder holds of one frame: the type
	// octet and what a datagram is sent with. A longer frame is counted to
	// its end and dropped.
	kissFrameMax = 1 + arq.DatagramMaxContent
	// kissLogEvery spaces the summary of frames not sent. One line per
	// frame would be a log any program on the machine could fill.
	kissLogEvery = time.Minute
)

// Why a frame a KISS client wrote was not sent, beside the DATAGRAM
// reasons, which are used as they are.
const (
	kissNotPortZero = "PORT"      // a data frame for a KISS port other than 0
	kissUnknown     = "COMMAND"   // a command that is not in the 1987 set
	kissMalformed   = "MALFORMED" // a bad escape
	kissEmpty       = "EMPTY"     // a data frame with no data
)

// kissClient is one connection to the port. Its counts are read and written
// under kissState.mu, and logged when it goes.
type kissClient struct {
	conn net.Conn
	out  chan []byte
	// frames it wrote, how many of them were sent, frames written to it,
	// and frames dropped for it because it was not reading.
	fromClient, sent, toClient, toClientLost int
	// going is its frames the link layer has admitted and not yet come back
	// with: one waits for a clear channel for up to thirty seconds, and a
	// program that writes one frame and closes is gone long before. gone
	// says the totals line has been written, so that what such a frame came
	// to is said in a line of its own and not lost.
	going int
	gone  bool
}

type kissState struct {
	mu      sync.Mutex
	clients map[*kissClient]struct{}
	// counts since the server started, by reason; and what the last
	// summary line had got to.
	sent     uint64
	ignored  uint64
	notSent  map[string]uint64
	lastSaid map[string]uint64
	saidAt   time.Time
	// summary is the timer that will say the drops no line has yet said,
	// nil when there are none. every is kissLogEvery, a field so that a
	// test can have the timer fire while it waits.
	summary   *time.Timer
	every     time.Duration
	refusedAt time.Time
	lostAt    time.Time
	// connections closed for not beginning with FEND: since the last
	// warning, and when that was.
	notKISS   int
	notKISSAt time.Time
}

// logEvery is the spacing of the lines that are spaced.
func (k *kissState) logEvery() time.Duration {
	if k.every > 0 {
		return k.every
	}
	return kissLogEvery
}

// KISSCounts is what the KISS port has done since the station started.
type KISSCounts struct {
	Sent    uint64            // data frames that left the transmitter
	Ignored uint64            // parameter and Return frames
	NotSent map[string]uint64 // data frames dropped, by reason
}

// KISSCounts reports the port's counters.
func (s *Server) KISSCounts() KISSCounts {
	s.kiss.mu.Lock()
	defer s.kiss.mu.Unlock()
	c := KISSCounts{Sent: s.kiss.sent, Ignored: s.kiss.ignored, NotSent: map[string]uint64{}}
	for k, v := range s.kiss.notSent {
		c.NotSent[k] = v
	}
	return c
}

// serveKISS serves one connection to the KISS port.
func (s *Server) serveKISS(ctx context.Context, conn net.Conn) {
	tuneKeepAlive(conn, s.log)
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	defer conn.Close()

	c := &kissClient{conn: conn, out: make(chan []byte, kissQueue)}
	s.kiss.mu.Lock()
	if s.kiss.clients == nil {
		s.kiss.clients = map[*kissClient]struct{}{}
		s.kiss.notSent = map[string]uint64{}
		s.kiss.lastSaid = map[string]uint64{}
	}
	full := len(s.kiss.clients) >= kissMaxClients
	say := false
	if full {
		say = time.Since(s.kiss.refusedAt) >= kissLogEvery
		if say {
			s.kiss.refusedAt = time.Now()
		}
	} else {
		s.kiss.clients[c] = struct{}{}
	}
	s.kiss.mu.Unlock()
	if full {
		if say {
			s.log.Warn("refused a connection to the KISS port: it already has as many clients as it serves",
				"clients", kissMaxClients, "peer", conn.RemoteAddr())
		}
		return
	}
	// What a connection writes to the log at Info is bounded by what it has
	// shown itself to be. Any program on the machine, and a page in a
	// browser, can open connections as fast as it likes, so a line for each
	// would be a log they could fill. A connection is announced when its
	// first octet begins a KISS frame, and its totals are given at its going
	// if it began one or was written one. One that did neither, a page's
	// request or a connection that came and went in silence, is at Debug,
	// and the page's has the one spaced warning below. The cost: a program
	// that only listens is not in the log at Info until it has been written
	// a frame and has gone.
	s.log.Debug("connection to KISS port", "peer", conn.RemoteAddr())
	began := false
	writerDone := make(chan struct{})
	go s.kissWriter(c, writerDone)
	defer func() {
		s.kiss.mu.Lock()
		delete(s.kiss.clients, c)
		close(c.out)
		s.kiss.mu.Unlock()
		<-writerDone
		s.kiss.mu.Lock()
		from, sent, to, lost, going := c.fromClient, c.sent, c.toClient, c.toClientLost, c.going
		c.gone = true
		s.kiss.mu.Unlock()
		say := s.log.Debug
		if began || to > 0 {
			say = s.log.Info
		}
		// still_going is frames admitted and not yet sent or given up: each
		// gets a line of its own when it is (kissFrame), since this one
		// could only have counted it as not sent.
		say("KISS client disconnected", "peer", conn.RemoteAddr(),
			"frames_from_client", from, "sent", sent, "still_going", going,
			"frames_to_client", to, "not_delivered", lost)
	}()

	dec := kiss.NewDecoder(kissFrameMax)
	dec.Frame = func(f kiss.Frame) { s.kissFrame(c, f) }
	dec.Dropped = func(why kiss.Drop, typ byte, _ int) {
		s.kiss.mu.Lock()
		c.fromClient++
		s.kiss.mu.Unlock()
		switch why {
		case kiss.DropMalformed:
			s.kissNotSent(kissMalformed)
		case kiss.DropOversized:
			// Too long to hold, and still answered by what it is: a
			// SetHardware frame of any length is ignored like a short one,
			// and only data for this port is a frame that was too long.
			switch ignored, drop := kissFrameKind(kiss.Frame{Type: typ}); {
			case ignored != "":
				s.kissIgnored(c, ignored)
			case drop != "":
				s.kissNotSent(drop)
			default:
				s.kissNotSent(reasonTooLong)
			}
		}
	}
	buf := make([]byte, 1024)
	first := true
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if first && buf[0] != kiss.FEND {
				// Every KISS frame begins with FEND, and nothing a web
				// browser sends does: its request begins with a method.
				// A decoder that skipped to the first FEND, as one on a
				// noisy serial line must, would take a frame from the
				// body of a page's POST and key the transmitter with it.
				// At most one line in kissLogEvery, with the count, and no
				// other line above Debug for such a connection: a page that
				// retries would otherwise write the log as fast as it can
				// open connections.
				s.kiss.mu.Lock()
				s.kiss.notKISS++
				closed := s.kiss.notKISS
				say := time.Since(s.kiss.notKISSAt) >= s.kiss.logEvery()
				if say {
					s.kiss.notKISSAt, s.kiss.notKISS = time.Now(), 0
				}
				s.kiss.mu.Unlock()
				if say {
					s.log.Warn("closed a connection to the KISS port: what it sent first is not "+
						"the start of a KISS frame", "peer", conn.RemoteAddr(), "first_octet", buf[0],
						"closed_since_last_report", closed)
				}
				return
			}
			if first {
				first, began = false, true
				s.log.Info("client connected to KISS port", "peer", conn.RemoteAddr())
			}
			_, _ = dec.Write(buf[:n]) // never fails
		}
		if err != nil {
			return
		}
	}
}

// kissWriter writes one client's received frames, and closes the
// connection on the first write that does not finish: a frame cut short is
// ended by the FEND that starts the next, and what the client would read is
// a shorter frame that nobody sent, with no check in it to say so.
func (s *Server) kissWriter(c *kissClient, done chan struct{}) {
	defer close(done)
	for frame := range c.out {
		_ = c.conn.SetWriteDeadline(time.Now().Add(s.cmdWait))
		if _, err := c.conn.Write(frame); err != nil {
			c.conn.Close()
			s.log.Warn("closed a KISS client that was not taking its frames", "peer", c.conn.RemoteAddr(), "err", err)
			for range c.out {
			}
			return
		}
	}
}

// kissDeliver hands a received datagram to the KISS clients, if it is one
// of theirs. It never waits: it runs on the event pump, which also carries
// CONNECTED and BUFFER.
func (s *Server) kissDeliver(d arq.Datagram) {
	if d.Kind != arq.DatagramKindKISS {
		// The command client is told of every kind with its number. A KISS
		// client has no field for one, so it is handed its own kind only.
		return
	}
	s.kiss.mu.Lock()
	defer s.kiss.mu.Unlock()
	if len(s.kiss.clients) == 0 {
		return
	}
	// Port 0, a data frame. The escapes are what keep content another
	// station chose from ending this frame and starting one of its own.
	frame := kiss.Encode(nil, kiss.CmdData, d.Content)
	lost := 0
	for c := range s.kiss.clients {
		select {
		case c.out <- frame:
			c.toClient++
		default:
			c.toClientLost++
			lost++
		}
	}
	if lost > 0 && time.Since(s.kiss.lostAt) >= kissLogEvery {
		s.kiss.lostAt = time.Now()
		s.log.Info("dropped a received frame for a KISS client that is not reading", "clients", lost, "from", d.Source)
	}
}

// kissFrameKind reads a frame's type octet and nothing else: the name of a
// frame that is accepted and ignored, or the reason one is dropped, or
// neither for data on port 0.
func kissFrameKind(f kiss.Frame) (ignored, drop string) {
	switch {
	case f.IsReturn():
		// "Leave KISS mode": there is no other mode here to return to.
		return "Return", ""
	case f.Command() >= kiss.CmdTXDelay && f.Command() <= kiss.CmdSetHardware:
		// The transmit lead is the operator's (-txdelay), and persistence,
		// the slot and carrier sense itself are fixed: a client that could
		// set FullDuplex could transmit over a busy channel. Accepted, so
		// the client goes on; nothing is changed.
		return [...]string{"", "TXDELAY", "P", "SlotTime", "TXtail", "FullDuplex", "SetHardware"}[f.Command()], ""
	case f.Command() != kiss.CmdData:
		return "", kissUnknown
	case f.Port() != 0:
		// There is one radio. Sent on it, a frame meant for another port
		// would go out on a channel its sender did not choose.
		return "", kissNotPortZero
	}
	return "", ""
}

// kissFrame acts on one frame a client wrote.
func (s *Server) kissFrame(c *kissClient, f kiss.Frame) {
	s.kiss.mu.Lock()
	c.fromClient++
	s.kiss.mu.Unlock()
	switch ignored, drop := kissFrameKind(f); {
	case ignored != "":
		s.kissIgnored(c, ignored)
		return
	case drop != "":
		s.kissNotSent(drop)
		return
	case len(f.Data) == 0:
		s.kissNotSent(kissEmpty)
		return
	}
	content := append([]byte(nil), f.Data...)
	s.dgMu.Lock()
	s.mu.Lock()
	callBusy := s.cqInFlight || s.callInFlight
	s.mu.Unlock()
	send, reason, _ := s.admitDatagram(arq.DatagramKindKISS, content, callBusy)
	s.dgMu.Unlock()
	if reason != "" {
		s.kissNotSent(reason)
		return
	}
	// One at a time: the link layer holds its gate until send returns, and
	// what arrives meanwhile is refused BUSY above.
	s.kiss.mu.Lock()
	c.going++
	s.kiss.mu.Unlock()
	go func() {
		err := send()
		s.kiss.mu.Lock()
		c.going--
		gone := c.gone
		if err == nil {
			s.kiss.sent++
			c.sent++
		}
		s.kiss.mu.Unlock()
		if err != nil {
			s.kissNotSent(datagramReason(err))
		}
		switch {
		case gone:
			// Its client's totals have been written, with this frame as
			// still going. At Info, and bounded by the link layer's gate:
			// one frame is admitted at a time.
			s.log.Info("a KISS frame whose client had already disconnected came to its end",
				"peer", c.conn.RemoteAddr(), "sent", err == nil, "bytes", len(content))
		case err == nil:
			s.log.Debug("KISS frame sent", "bytes", len(content))
		}
	}()
}

func (s *Server) kissIgnored(c *kissClient, what string) {
	s.kiss.mu.Lock()
	s.kiss.ignored++
	s.kiss.mu.Unlock()
	s.log.Debug("KISS "+what+" frame accepted and ignored: a KISS client changes nothing of the station's",
		"peer", c.conn.RemoteAddr())
}

// kissNotSent counts a frame that was dropped, and says so: the first time
// for each reason at once, and every other one in a line of counts by
// reason, written at most once in kissLogEvery. A drop that no line has
// said arms a timer for that line, so the last drops before a program goes
// quiet are said too, and not only when a later one arrives.
func (s *Server) kissNotSent(reason string) {
	s.kiss.mu.Lock()
	s.kiss.notSent[reason]++
	firstOfReason := s.kiss.notSent[reason] == 1
	if firstOfReason {
		// Its own line is this drop said, and a line: the counts wait
		// their minute from it as from one of their own.
		s.kiss.lastSaid[reason]++
		s.kiss.saidAt = time.Now()
	} else if s.kiss.summary == nil {
		wait := s.kiss.logEvery() - time.Since(s.kiss.saidAt)
		s.kiss.summary = time.AfterFunc(max(wait, 0), s.kissSummary)
	}
	sent := s.kiss.sent
	s.kiss.mu.Unlock()
	if firstOfReason {
		s.log.Info("a KISS frame was not sent; a KISS client cannot be told, so it is dropped and counted here",
			"reason", reason, "sent_so_far", sent)
	}
}

// kissSummary writes the line of drops no line has said yet. It is the
// timer's, and the server's as it stops.
func (s *Server) kissSummary() {
	s.kiss.mu.Lock()
	if s.kiss.summary != nil {
		s.kiss.summary.Stop()
		s.kiss.summary = nil
	}
	var summary []any
	for _, r := range kissReasons() {
		if n := s.kiss.notSent[r]; n != s.kiss.lastSaid[r] {
			summary = append(summary, r, n-s.kiss.lastSaid[r])
			s.kiss.lastSaid[r] = n
		}
	}
	if summary != nil {
		s.kiss.saidAt = time.Now()
	}
	s.kiss.mu.Unlock()
	if summary != nil {
		s.log.Info("KISS frames not sent since the last report, by reason", summary...)
	}
}

// kissReasons is every reason a frame is dropped for, in the order a
// summary gives them.
func kissReasons() []string {
	return append(append([]string(nil), datagramReasons...), kissEmpty, kissMalformed, kissNotPortZero, kissUnknown)
}
