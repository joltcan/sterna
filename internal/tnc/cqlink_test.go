package tnc

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// countedAir is a radio that counts its keyups, as the real one does, on a
// channel the test opens and closes: while busy it refuses every frame
// without keying, the way carrier sense gives a transmission back.
type countedAir struct {
	mu     sync.Mutex
	busy   bool
	keyups uint64
	frames chan []byte
}

func (a *countedAir) Send(context.Context, []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return errors.New("radio: channel busy for 30s, giving up on this transmission")
	}
	a.keyups++
	return nil
}
func (a *countedAir) Frames() <-chan []byte { return a.frames }
func (a *countedAir) Keyups() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.keyups
}
func (a *countedAir) setBusy(busy bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy = busy
}

// The same rule through the real link layer, which is where "nothing was
// keyed" is decided: a general call carrier sense gave back may be made again
// at once, and one that went out may not.
func TestAGeneralCallTheChannelRefusedMayBeMadeAgainAtOnce(t *testing.T) {
	air := &countedAir{frames: make(chan []byte), busy: true}
	h := newLinkBehindHostOn(t, air)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.sess.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	cmds := &lines{t: t, r: h.r}

	for attempt := 1; attempt <= 2; attempt++ {
		send(t, h.c, "CQFRAME W1AW")
		expect(t, h.r, "OK")
		// Bracketed, as a call the link layer took up always is, and
		// reported. The report comes from the request and the bracket from
		// the link layer's events, so the three lines arrive in any order
		// that keeps PENDING ahead of CANCELPENDING.
		seen := map[string]int{}
		for n := 0; len(seen) < 3; n++ {
			raw, err := h.r.ReadString('\r')
			if err != nil {
				t.Fatalf("attempt %d: reading what followed the OK: %v (so far %v)", attempt, err, seen)
			}
			line := strings.TrimSuffix(raw, "\r")
			if strings.HasPrefix(line, "BUFFER ") {
				continue
			}
			if line != "PENDING" && line != "CANCELPENDING" && line != cqNotSent {
				t.Fatalf("attempt %d: a call the channel refused was followed by %q", attempt, line)
			}
			if _, twice := seen[line]; twice {
				t.Fatalf("attempt %d: %q came twice", attempt, line)
			}
			seen[line] = n
		}
		if seen["PENDING"] > seen["CANCELPENDING"] {
			t.Fatalf("attempt %d: CANCELPENDING came before PENDING", attempt)
		}
		waitFor(t, func() bool {
			h.srv.mu.Lock()
			defer h.srv.mu.Unlock()
			return !h.srv.cqInFlight
		}, "the general call to come back from the link layer")
	}
	if got := air.Keyups(); got != 0 {
		t.Fatalf("the transmitter was keyed %d times on a channel that never cleared", got)
	}

	// The channel clears: this one goes out, and now the interval runs.
	air.setBusy(false)
	send(t, h.c, "CQFRAME W1AW")
	cmds.expectReply("OK")
	waitFor(t, func() bool {
		h.srv.mu.Lock()
		defer h.srv.mu.Unlock()
		return !h.srv.cqInFlight && !h.srv.cqEndedAt.IsZero()
	}, "the general call to go out")
	if got := air.Keyups(); got == 0 {
		t.Fatal("a general call on a clear channel keyed nothing")
	}
	send(t, h.c, "CQFRAME W1AW")
	cmds.expectReply("WRONG")
}
