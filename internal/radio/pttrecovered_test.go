package radio

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joltcan/sterna/phy/fsk"
)

// recoveringKeyer releases every time, and on the keyups named in drops it
// does so the way a keyer does whose interface fell off USB while keyed and
// came back: the release succeeds, and its count of reopened releases rises.
type recoveringKeyer struct {
	recordingKeyer
	drops     map[int32]bool
	recovered atomic.Int32
}

func (k *recoveringKeyer) Unkey() error {
	if k.drops[k.keys.Load()] {
		k.recovered.Add(1)
	}
	return nil
}

func (k *recoveringKeyer) Recovered() int { return int(k.recovered.Load()) }

// A transmission released only after the PTT device was reopened is said in
// the station log.
//
// The keyers count such releases (ptt.Recovered) and nothing read the count:
// the release returns nil, so the log showed an ordinary transmission for an
// interface that had dropped off USB with the radio keyed. One line for each
// keyup it happened on, and none for the keyups around it.
func TestAReleaseThatNeededAReopenIsLogged(t *testing.T) {
	const line = "the PTT interface dropped while the transmitter was keyed and came back"
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: nothing captures
	cfg.Persistence = 1.0
	key := &recoveringKeyer{drops: map[int32]bool{2: true, 4: true}}
	r := New(cfg, &recordingDevice{}, key, fsk.New(), nil)
	log := &syncBuffer{}
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))

	want := []int{0, 1, 1, 2, 2}
	for i, n := range want {
		if err := r.Send(context.Background(), []byte("a frame")); err != nil {
			t.Fatalf("send %d: %v", i+1, err)
		}
		if got := strings.Count(log.String(), line); got != n {
			t.Fatalf("after keyup %d the log holds the line %d times, want %d:\n%s", i+1, got, n, log.String())
		}
	}
	if !strings.Contains(log.String(), "recovered_releases=2") {
		t.Errorf("the line does not carry the keyer's count:\n%s", log.String())
	}
}

// A keyer that does not count (none, rigctld) says nothing.
func TestAKeyerThatDoesNotCountLogsNoRecovery(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0
	cfg.Persistence = 1.0
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	log := &syncBuffer{}
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	for i := 0; i < 3; i++ {
		if err := r.Send(context.Background(), []byte("a frame")); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(log.String(), "PTT interface dropped") {
		t.Errorf("a keyer with no count was reported as recovered:\n%s", log.String())
	}
}
