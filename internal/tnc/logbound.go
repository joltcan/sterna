package tnc

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// What a client makes this server log is bounded.
//
// Most of what is logged here is logged because of something a client did: a
// command refused, a connection closed, a callsign set. A program that does
// it in a loop, and a refused command answered WRONG is just what a program
// retries, wrote a line each time, as fast as loopback carries them, onto
// what is often an SD card (L-25 of the 2026-12-28 security review). So each
// message has a store of lines, spent one at a time and filled again slowly.
// What is held back is still logged at Debug, and the next line that goes
// out says how many were.
//
// The bound is the station's and not the client's, because reconnecting is
// one of the loops. It is kept per message text, which is always a constant
// of this package, so the table cannot grow with what clients send.
const (
	logBurst  = 8           // lines of one message at once
	logRefill = time.Minute // and then one line in this long
)

type logBound struct {
	mu   sync.Mutex
	msgs map[string]*logStore
}

type logStore struct {
	spent float64 // lines spent and not yet filled again
	at    time.Time
	held  int
}

// take reports whether msg may be logged now, and how many of it were held
// back since it last was.
func (b *logBound) take(msg string, burst int, now time.Time) (held int, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.msgs[msg]
	if st == nil {
		if b.msgs == nil {
			b.msgs = map[string]*logStore{}
		}
		st = &logStore{at: now}
		b.msgs[msg] = st
	}
	st.spent = max(0, st.spent-max(0, now.Sub(st.at).Seconds())/logRefill.Seconds())
	st.at = now
	if st.spent+1 > float64(burst) {
		st.held++
		return 0, false
	}
	st.spent++
	held, st.held = st.held, 0
	return held, true
}

func (s *Server) info(msg string, attrs ...any) { s.say(slog.LevelInfo, logBurst, msg, attrs) }
func (s *Server) warn(msg string, attrs ...any) { s.say(slog.LevelWarn, logBurst, msg, attrs) }

// say logs msg, a constant, within its bound.
func (s *Server) say(level slog.Level, burst int, msg string, attrs []any) {
	held, ok := s.logged.take(msg, burst, time.Now())
	if !ok {
		level = slog.LevelDebug
	} else if held > 0 {
		attrs = append(attrs[:len(attrs):len(attrs)], "same_not_logged", held)
	}
	s.log.Log(context.Background(), level, msg, attrs...)
}
