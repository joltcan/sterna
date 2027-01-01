package tnc

import (
	"net"
	"sync"
	"time"
)

// Host data belongs to the session it was written in.
//
// The data socket is a byte stream with no marks in it, and one that a client
// may keep open across sessions. When a session ends with a write still
// coming through, the rest of it is in the socket, in the client's own buffer
// or on its way out of the client, and nothing in it says whose it is. It
// used to be read on and offered to the link layer, which asked only whether
// some session was up: with another station's call answered in the meantime,
// the rest of a write for one station was transmitted to the next (H-3 of the
// 2026-12-28 security review).
//
// Two rules close that, one at each end of the queue.
//
// What has been read is bound. serveData notes, with each read, the session
// the client had been told of at that moment, and the link layer carries the
// octets in that session or not at all (arq.SendIn).
//
// What has not been read is discarded before the next session is announced.
// Nothing a client wrote before it was sent CONNECTED can be meant for the
// station CONNECTED names, so that line waits until the data socket has been
// read empty (openHostSession), and only what is read after it belongs to the
// new session. Calls are not refused meanwhile: the wait is this side's own,
// between this server and its client, and the caller has its answer.
//
// What the rules cannot see is a client that goes on writing after it was
// told DISCONNECTED. It is given handoverSettle to have read the line and
// stopped; docs/TNC.md states it as what a client must do.

const (
	// drainLook is how long the socket must stay empty to be taken as empty:
	// after a chunk has gone, before serveData stops counting it as in hand,
	// and between two sessions where nothing has been discarded. Long enough
	// for the far side of a loopback connection to move what its client has
	// already written; short beside the seconds a chunk takes on the air.
	drainLook = 20 * time.Millisecond
	// handoverSettle is how long after DISCONNECTED was written the data
	// socket is read and discarded before a CONNECTED may follow it. The
	// client has to read the one line and stop writing in that time.
	// drainLook alone would catch it between two writes. It costs nothing
	// unless a session opens within half a second of the last one's end.
	//
	// It is also how long the socket has to stay empty after an octet that
	// was discarded. A client found writing is one that may be between two
	// writes, and for how long is its machine's business as much as its own:
	// one writing every millisecond, on a machine with other work to do, was
	// once quiet for the 20 ms this used to be, and 6765 octets it went on
	// to write were taken for the next session's.
	handoverSettle = 500 * time.Millisecond
	// handoverLimit bounds the discard, and with it how long CONNECTED can
	// be held back, for a client that never stops writing.
	handoverLimit = 5 * time.Second
)

// dataClient is the data connection, with what lets the event pump take the
// reading of it over from serveData for a moment.
type dataClient struct {
	net.Conn
	// rd is held for one read and for the note of what session it was for,
	// so an octet is read either before a handover or after it.
	rd sync.Mutex
	// mu guards paused and the setting of the read deadline, so a pause
	// cannot fall between a reader's look at paused and its read.
	mu     sync.Mutex
	paused chan struct{} // closed when the pause ends; nil outside one
}

// pause stops serveData's reading, a read in progress included, until resume
// is called. The caller may read the connection itself meanwhile.
func (c *dataClient) pause() (resume func()) {
	ch := make(chan struct{})
	c.mu.Lock()
	c.paused = ch
	_ = c.SetReadDeadline(time.Now())
	c.mu.Unlock()
	c.rd.Lock()
	return func() {
		c.mu.Lock()
		c.paused = nil
		c.mu.Unlock()
		c.rd.Unlock()
		close(ch)
	}
}

// next reads what the client writes next, waiting for it as long as it takes,
// or for no longer than wait when that is not zero. sess is what session
// reports as the read ends.
func (c *dataClient) next(buf []byte, wait time.Duration, session func() uint64) (n int, sess uint64, err error) {
	for {
		c.rd.Lock()
		c.mu.Lock()
		if ch := c.paused; ch != nil {
			c.mu.Unlock()
			c.rd.Unlock()
			<-ch
			continue
		}
		var deadline time.Time
		if wait > 0 {
			// In the future, always: a deadline already past fails the read
			// without trying it, and would report a full socket as empty.
			deadline = time.Now().Add(wait)
		}
		_ = c.SetReadDeadline(deadline)
		c.mu.Unlock()
		n, err = c.Read(buf)
		sess = session()
		c.mu.Lock()
		interrupted := n == 0 && isTimeout(err) && c.paused != nil
		c.mu.Unlock()
		c.rd.Unlock()
		if !interrupted {
			return n, sess, err
		}
	}
}

// discard reads and drops everything the client has written, until the socket
// is empty and it is no earlier than until. Empty is drainLook with nothing to
// read, or handoverSettle since the last octet if there were any. It reports how
// much there was, and false when the client was still writing at the limit. A
// connection that has ended is empty; its reader sees the end for itself.
func (c *dataClient) discard(until, limit time.Time) (octets int, empty bool) {
	buf := make([]byte, 64<<10)
	for {
		quiet := drainLook
		if octets > 0 {
			quiet = handoverSettle
		}
		look := time.Now().Add(quiet)
		if look.Before(until) {
			look = until
		}
		_ = c.SetReadDeadline(look)
		n, err := c.Read(buf)
		octets += n
		if err != nil {
			return octets, true
		}
		if time.Now().After(limit) {
			return octets, false
		}
	}
}

// currentSession is the session host data read now is for: the one the client
// was last told of, 0 when none is up.
func (s *Server) currentSession() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostSess
}

// closeHostSession ends the binding of host data as the client is told its
// session is over: what it writes from here on is for nobody.
func (s *Server) closeHostSession() {
	s.mu.Lock()
	s.hostSess = 0
	s.hostSessEnded = time.Now()
	s.mu.Unlock()
}

// openHostSession binds host data to the session numbered no, once everything
// the client wrote before it has been read and discarded. Called from
// pumpEvents only, before the client is told of the session.
func (s *Server) openHostSession(no uint64) {
	s.mu.Lock()
	until := s.hostSessEnded.Add(handoverSettle)
	s.mu.Unlock()
	limit := time.Now().Add(handoverLimit)
	dropped := 0
	for {
		s.mu.Lock()
		c := s.dataConn
		if c == nil {
			s.hostSess = no
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		resume := c.pause()
		n, empty := c.discard(until, limit)
		dropped += n
		if !empty {
			// Nothing now to come can be told from what it is still sending.
			// Its stream ends here, as it does where received data cannot be
			// delivered, rather than carry one session's data into another.
			c.Close()
		}
		s.mu.Lock()
		if !empty && s.dataConn == c {
			s.dataConn = nil
		}
		// Only if this is still the client's data connection: one opened in
		// the meantime may have been written to already, and is emptied too.
		bound := s.dataConn == c || s.dataConn == nil
		if bound {
			s.hostSess = no
		}
		s.mu.Unlock()
		resume()
		if !empty {
			s.warn("the data client went on writing after its session ended; its data "+
				"connection was closed so that none of it goes to the next station",
				"discarded_bytes", dropped, "after", handoverLimit)
		}
		if bound {
			break
		}
	}
	if dropped > 0 {
		s.info("discarded data the client wrote before this session opened", "bytes", dropped)
	}
}
