package radio

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
)

// The lead the session may ask for is bounded on both sides by the owner of
// the carrier: never shorter than the operator configured, and never an
// unbounded unmodulated carrier on a shared channel.
func TestSetLeadTimeKeepsToTheConfiguredDelayAndTheCap(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TXDelay = 500 * time.Millisecond
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)

	if got := r.LeadTime(); got != 500*time.Millisecond {
		t.Fatalf("a new radio's lead is %v, want the configured TXDelay", got)
	}
	for _, c := range []struct {
		ask, want time.Duration
	}{
		{0, 500 * time.Millisecond},                      // zero restores the configured delay
		{300 * time.Millisecond, 500 * time.Millisecond}, // never shorter than configured
		{900 * time.Millisecond, 900 * time.Millisecond},
		{10 * time.Second, maxLeadTime},
	} {
		if got := r.SetLeadTime(c.ask); got != c.want {
			t.Errorf("SetLeadTime(%v) = %v, want %v", c.ask, got, c.want)
		}
		if got := r.LeadTime(); got != c.want {
			t.Errorf("after SetLeadTime(%v), LeadTime() = %v, want %v", c.ask, got, c.want)
		}
	}

	// An operator who configured more than the cap keeps it: the cap bounds
	// what the session may ADD, not what the operator chose.
	cfg.TXDelay = 3 * time.Second
	r = New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if got := r.SetLeadTime(0); got != 3*time.Second {
		t.Errorf("with TXDelay 3 s configured, SetLeadTime(0) = %v", got)
	}
}

// timedKeyer and timedDevice record when the transmitter keyed and when audio
// began, so a test can measure the carrier held between them.
type timedKeyer struct {
	mu      sync.Mutex
	keyedAt time.Time
}

func (k *timedKeyer) Key() error {
	k.mu.Lock()
	k.keyedAt = time.Now()
	k.mu.Unlock()
	return nil
}
func (k *timedKeyer) Unkey() error   { return nil }
func (k *timedKeyer) Close() error   { return nil }
func (k *timedKeyer) String() string { return "timed" }

type timedDevice struct {
	idleDevice
	mu       sync.Mutex
	playedAt time.Time
}

func (d *timedDevice) Play([]int16) error {
	d.mu.Lock()
	d.playedAt = time.Now()
	d.mu.Unlock()
	return nil
}

// The lead is what the far radio gets to come back to receive before our
// preamble arrives, so it must actually be held — and a lengthened one must
// take effect from the next keyup.
func TestTheRadioHoldsItsLeadBeforeModulating(t *testing.T) {
	dev, key := &timedDevice{idleDevice: idleDevice{level: 300}}, &timedKeyer{}
	cfg := DefaultConfig()
	cfg.TXDelay = 100 * time.Millisecond
	cfg.TXTail = 10 * time.Millisecond
	r := New(cfg, dev, key, &levelModem{rx: &levelRx{}}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := r.Squelch(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the squelch never learned a floor")
		}
		time.Sleep(10 * time.Millisecond)
	}

	gap := func() time.Duration {
		t.Helper()
		if err := r.Send(ctx, []byte("lead")); err != nil {
			t.Fatal(err)
		}
		key.mu.Lock()
		dev.mu.Lock()
		defer key.mu.Unlock()
		defer dev.mu.Unlock()
		return dev.playedAt.Sub(key.keyedAt)
	}
	// Scheduling can only add to a sleep, so the lower bound is exact and the
	// upper one is slack for a loaded test machine.
	const slack = 250 * time.Millisecond
	if g := gap(); g < 100*time.Millisecond || g > 100*time.Millisecond+slack {
		t.Errorf("with the configured 100 ms lead, audio began %v after keying", g)
	}
	r.SetLeadTime(600 * time.Millisecond)
	if g := gap(); g < 600*time.Millisecond || g > 600*time.Millisecond+slack {
		t.Errorf("after lengthening the lead to 600 ms, audio began %v after keying", g)
	}
}

// A lost acknowledgement is judged by the rung it went out at, so the rung
// reported must be the one AtRxCappedRung actually sends it at — capped at
// what the far station's data decoded at — not the transmit rung.
func TestAckRungIndexIsTheRungTheAcknowledgementGoesOutAt(t *testing.T) {
	for _, c := range []struct {
		rx          string
		start, want int
	}{
		{"QPSK-1/2", 4, 1},  // capped at the rung the data arrived on
		{"QAM64-3/4", 2, 2}, // transmitting below it already
		{"", 4, 4},          // nothing decoded yet: nothing to cap at
	} {
		r := ladderRadio(c.rx, c.start)
		got, ok := r.AckRungIndex()
		var sent int
		_ = r.AtRxCappedRung(func() error {
			sent = r.modem.(modeIndexer).TxModeIndex()
			return nil
		})
		if !ok || got != c.want || got != sent {
			t.Errorf("rx %q from rung %d: AckRungIndex = %d (ok %v), AtRxCappedRung sent at %d; want %d",
				c.rx, c.start, got, ok, sent, c.want)
		}
	}
	r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if _, ok := r.AckRungIndex(); ok {
		t.Error("a ladderless modem reported an acknowledgement rung")
	}
}

// The transmit cap bounds how long one keyup holds the channel, and a lead the
// session lengthened is part of that keyup. Only the lengthening counts: the
// configured TXDelay never has, and a cap tuned against it must not start
// refusing frames it always accepted.
func TestALengthenedLeadCountsAgainstTheTransmitCap(t *testing.T) {
	m := fsk.New()
	cfg := DefaultConfig()
	const size = 64
	one := m.FrameDuration(size)
	cfg.TXDelay = 500 * time.Millisecond
	cfg.MaxTransmit = 2*one + cfg.InterFrameGap + one/2
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, m, nil)

	if got := r.MaxBatch([]int{size, size, size}); got != 2 {
		t.Fatalf("at the configured lead, MaxBatch = %d; want 2", got)
	}
	r.SetLeadTime(cfg.TXDelay + one)
	if got := r.MaxBatch([]int{size, size, size}); got != 1 {
		t.Errorf("with the lead one frame longer, MaxBatch = %d; want 1", got)
	}

	_, d, err := r.modulate([][]byte{make([]byte, size)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	extra := cfg.MaxTransmit - d + 10*time.Millisecond
	if cfg.TXDelay+extra > maxLeadTime {
		t.Fatalf("test needs a %v lead, past the %v cap", cfg.TXDelay+extra, maxLeadTime)
	}
	r.SetLeadTime(cfg.TXDelay + extra)
	err = r.Send(context.Background(), make([]byte, size))
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("a frame that fits only without the lengthened lead was sent: err = %v", err)
	}
}
