package radio

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// handedRx decodes, in the next chunk it is given, the frames a test has
// handed it, and nothing after that until it is handed more.
type handedRx struct {
	mu   sync.Mutex
	next [][]byte
}

func (h *handedRx) Process([]int16) [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.next
	h.next = nil
	return out
}

func (h *handedRx) hand(frames ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range frames {
		h.next = append(h.next, []byte(f))
	}
}

func (*handedRx) Level() float64 { return 0 }
func (*handedRx) Reset()         {}

type handedModem struct {
	phy.Modem
	rx *handedRx
}

func (m handedModem) NewReceiver() phy.Receiver { return m.rx }

// TestOwnEcho holds ownEcho's rules on a Radio built by hand. What makes
// them work on a station is three lines elsewhere: the transmission's frames
// are written to the ledger at keyup, the window is opened at unkey, and the
// capture loop asks before it publishes. Each could be removed with every
// test in this package passing; only internal/link's
// TestStationDoesNotAcknowledgeItself, a transfer in real time that short
// mode skips, noticed (audit 2026-12-27, weak tests).
//
// A station sends two frames and then decodes both of them, with a peer's
// frame between: the peer's is published and its own two are not. A frame
// byte-equal to one it sent, arriving after that one was heard, is the peer's
// retransmission and is published.
func TestAStationDoesNotPublishItsOwnTransmission(t *testing.T) {
	rx := &handedRx{}
	dev := &handDevice{ch: make(chan []int16)}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 0.5 // an explicit threshold: carrier sense answers without a measured floor
	cfg.Persistence = 1.0
	r := New(cfg, dev, &recordingKeyer{}, handedModem{Modem: fsk.New(), rx: rx}, nil)
	r.now = newTestClock().now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// chunk hands the receiver its frames and has the loop take a chunk, then
	// a second: the first is processed by the time the second is taken.
	chunk := func(frames ...string) {
		t.Helper()
		rx.hand(frames...)
		for i := 0; i < 2; i++ {
			select {
			case dev.ch <- make([]int16, 4800):
			case <-time.After(10 * time.Second):
				t.Fatal("the capture loop stopped taking audio")
			}
		}
	}
	published := func() (got []string) {
		for {
			select {
			case f := <-r.Frames():
				got = append(got, string(f))
			default:
				return got
			}
		}
	}

	// Carrier sense wants a reading no older than a chunk and a little, so
	// the station hears one first, on a clock that then stands still.
	chunk()
	if err := r.SendBatch(context.Background(), [][]byte{[]byte("ours, first"), []byte("ours, second")}); err != nil {
		t.Fatal(err)
	}
	chunk("ours, first", "theirs", "ours, second")
	if got := published(); len(got) != 1 || got[0] != "theirs" {
		t.Fatalf("after hearing its own two frames around a peer's, the station published %q; want only the peer's", got)
	}
	chunk("ours, first")
	if got := published(); len(got) != 1 || got[0] != "ours, first" {
		t.Fatalf("a frame equal to one already heard once was published as %q; it is the peer's and must pass", got)
	}
}
