package arq

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// lockedBuffer is a log sink a test can read while a session writes to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// otherVersion is a well-formed frame from a station speaking protocol version
// v: everything after the invariant prefix is v1's layout, which a v1 receiver
// must not read anyway (SPEC §10.4).
func otherVersion(t *testing.T, v uint8) []byte {
	t.Helper()
	raw := encoded(t, &wire.Frame{Type: wire.TypeConnect, Src: "SM0NEW", Dst: "W1AW", Session: 0x33})
	raw[1] = v
	return raw
}

// A frame of another protocol version is reported at the default level, with
// both versions named, and at most once per interval: an operator whose calls
// go unanswered sees why, and a channel full of newer stations cannot fill the
// log. It was reported only at Debug, so the operator saw a frame arrive at the
// PHY and then nothing — the same silence as a mistyped callsign. Nothing is
// sent back, whichever wait hears it.
func TestAnotherProtocolVersionIsReportedAtWarnOnceAnInterval(t *testing.T) {
	ea, eb, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	s.SetLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo})))
	s.SetListen(true)
	warnings := func() int { return strings.Count(log.String(), "level=WARN") }

	s.handleIncoming(context.Background(), otherVersion(t, 2))
	if n := warnings(); n != 1 {
		t.Fatalf("one frame of version 2 gave %d warnings at the default level, want 1:\n%s", n, log.String())
	}
	if out := log.String(); !strings.Contains(out, "version=2") || !strings.Contains(out, "speaks=1") {
		t.Errorf("the warning does not name both versions:\n%s", out)
	}

	// The next one, heard while waiting for a reply, is inside the interval.
	ea.inbox <- otherVersion(t, 3)
	if _, err := s.awaitAny(context.Background(), 100*time.Millisecond, wire.TypeAck); err == nil {
		t.Fatal("a frame of another version was returned as the reply being waited for")
	}
	if n := warnings(); n != 1 {
		t.Errorf("a second frame inside the interval gave %d warnings in all, want the first alone:\n%s", n, log.String())
	}

	// Once the interval has passed, it is reported again, from the wait too.
	s.versionWarnedAt = time.Now().Add(-versionWarnEvery)
	ea.inbox <- otherVersion(t, 3)
	_, _ = s.awaitAny(context.Background(), 100*time.Millisecond, wire.TypeAck)
	if n := warnings(); n != 2 || !strings.Contains(log.String(), "version=3") {
		t.Errorf("a frame after the interval gave %d warnings in all, want 2, the second naming version 3:\n%s",
			n, log.String())
	}

	if sent := sentSince(eb.inbox); len(sent) != 0 {
		t.Errorf("a station hearing another protocol version transmitted %d frames; v1 sends nothing back", len(sent))
	}
	if heard := s.Heard(); len(heard) != 0 {
		t.Errorf("a frame of another version entered the heard list: %+v", heard)
	}
}
