package radio

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// chattyRx decodes one frame in every chunk, at whatever level it is told
// the channel has.
type chattyRx struct {
	mu     sync.Mutex
	chunks int
	level  float64
}

func (c *chattyRx) Process([]int16) [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chunks++
	return [][]byte{[]byte(fmt.Sprintf("frame %d", c.chunks))}
}

func (c *chattyRx) Level() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.level
}

func (c *chattyRx) Reset() {}

func (c *chattyRx) set(level float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.level = level
}

func (c *chattyRx) seen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chunks
}

type chattyModem struct {
	phy.Modem
	rx *chattyRx
}

func (m chattyModem) NewReceiver() phy.Receiver { return m.rx }

// When whatever reads Frames() stops reading, the capture loop drops frames
// and keeps going. It is the only goroutine that updates carrier sense, the
// level and the squelch, so a loop blocked on a full queue freezes all three
// where they stood: stuck clear, the station transmits over traffic it can no
// longer hear; stuck busy, every send waits out carrier sense and is given
// up. The branch that drops was never executed by a test, and with it removed
// (the send then blocks) every test passed (audit 2026-12-27,
// radio-audio-14).
//
// Chunks go in by hand through an unbuffered channel, so a loop that has
// stopped taking them shows as a send that does not complete, and that is
// what fails here, not a timeout of the test binary.
func TestAStalledConsumerDoesNotStopTheReceiver(t *testing.T) {
	rx := &chattyRx{}
	dev := &handDevice{ch: make(chan []int16)}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, dev, &recordingKeyer{}, chattyModem{Modem: fsk.New(), rx: rx}, nil)
	log := &syncBuffer{}
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	feed := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			select {
			case dev.ch <- make([]int16, 4800):
			case <-time.After(10 * time.Second):
				t.Fatalf("the capture loop stopped taking audio after %d chunks, with %d frames queued "+
					"and nobody reading them", rx.seen(), len(r.Frames()))
			}
		}
	}

	// Nobody reads Frames(). The queue holds what it holds and the rest is
	// dropped; one more chunk than was fed has to be taken before the last of
	// those is known to have been processed.
	room := cap(r.Frames())
	feed(room + 9)
	if r.Busy() {
		t.Fatal("a quiet channel read busy")
	}
	// The channel goes busy while the consumer is still stalled, and carrier
	// sense has to follow it.
	rx.set(0.5)
	feed(2)
	if !r.Busy() {
		t.Error("carrier sense did not follow the channel going busy while frames were being dropped")
	}
	if got := r.Level(); got != 0.5 {
		t.Errorf("the level reads %v with the channel at 0.5", got)
	}
	rx.set(0)
	feed(2)
	if r.Busy() {
		t.Error("carrier sense did not follow the channel clearing while frames were being dropped")
	}

	if n := len(r.Frames()); n != room {
		t.Errorf("%d frames are queued; the queue holds %d and it should be full", n, room)
	}
	if n := strings.Count(log.String(), "frame dropped"); n < 8 {
		t.Errorf("%d drops were logged for at least 8 frames that found the queue full:\n%s", n, log.String())
	}
	// What was kept is the oldest, in order: a consumer that comes back reads
	// on from where it stopped, and the gap is what the log said it was.
	for i := 1; i <= 3; i++ {
		if got, want := string(<-r.Frames()), fmt.Sprintf("frame %d", i); got != want {
			t.Fatalf("frame %d out of the queue is %q, want %q", i, got, want)
		}
	}
}
