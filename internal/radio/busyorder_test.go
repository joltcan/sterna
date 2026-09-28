package radio

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// scriptedRx hears three chunks of carrier, decoding a frame in the chunk it
// rises in, then decodes another in the same chunk the carrier drops: the
// last frame of a keyup, completing as the transmission ends.
type scriptedRx struct {
	mu     sync.Mutex
	chunks int
	level  float64
}

func (s *scriptedRx) Process([]int16) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chunks++
	switch {
	case s.chunks == 1:
		s.level = 0.5
		return [][]byte{[]byte("a frame decoded as the carrier rises")}
	case s.chunks <= 3:
		s.level = 0.5
	case s.chunks == 4:
		s.level = 0
		return [][]byte{[]byte("the last frame of a keyup")}
	default:
		s.level = 0
	}
	return nil
}

func (s *scriptedRx) Level() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.level
}

func (s *scriptedRx) Reset() {}

// scriptedModem transmits as FSK, which this test never does, and receives
// by script.
type scriptedModem struct {
	phy.Modem
	rx *scriptedRx
}

func (m scriptedModem) NewReceiver() phy.Receiver { return m.rx }

// When carrier sense reads the channel clear, every frame decoded up to that
// edge is already on Frames(); when it reads busy, it does so before the
// frames of the chunk it rose in are handed on, so a reply to one of them
// cannot find the channel clear in between.
//
// A relay depends on it. It repeats what it has decoded by the time carrier
// sense clears as one transmission (arq's transmitRepeats), so a frame
// published a moment after the clear edge can miss that transmission and go
// out in a keyup of its own — with a carrier drop ahead of it at the far end,
// which is the thing assembling after carrier sense exists to prevent.
func TestTheClearEdgeFollowsTheFramesDecodedBeforeIt(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, playbackDevice{}, &recordingKeyer{}, scriptedModem{Modem: fsk.New(), rx: &scriptedRx{}}, nil)
	rose, cleared := make(chan int, 1), make(chan int, 1)
	r.SetBusyHandler(func(busy bool) {
		edge := cleared
		if busy {
			edge = rose
		}
		select {
		case edge <- len(r.Frames()):
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		edge chan int
		name string
		want int
		why  string
	}{
		{rose, "busy", 0, "the frame decoded in the chunk the carrier rose was published before the busy edge"},
		{cleared, "clear", 2, "the frame decoded in the chunk the carrier dropped was published after the clear edge"},
	} {
		select {
		case n := <-c.edge:
			if n != c.want {
				t.Errorf("the channel read %s with %d frames queued, want %d: %s", c.name, n, c.want, c.why)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the channel never read %s", c.name)
		}
	}
}
