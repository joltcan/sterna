package radio

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"sterna/internal/phy"
	"sterna/internal/phy/fsk"
)

// recordingDevice and recordingKeyer let a test assert what the radio did to the
// hardware, which is the only way to check an interlock: it is not enough that
// Send returns an error, nothing may reach the transmitter.
type recordingDevice struct {
	plays atomic.Int32
}

func (d *recordingDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}
func (d *recordingDevice) Play(s []int16) error { d.plays.Add(1); return nil }
func (d *recordingDevice) Close() error         { return nil }
func (d *recordingDevice) String() string       { return "recording" }

type recordingKeyer struct {
	keys atomic.Int32
}

func (k *recordingKeyer) Key() error     { k.keys.Add(1); return nil }
func (k *recordingKeyer) Unkey() error   { return nil }
func (k *recordingKeyer) Close() error   { return nil }
func (k *recordingKeyer) String() string { return "recording" }

// A monitor-only station shares an antenna with another program that owns the
// PTT line. Refusing to transmit therefore has to be structural: no keying, no
// audio, no exceptions, regardless of what the layers above ask for.
func TestMonitorOnlyNeverReachesTheTransmitter(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.Monitor = true
	var pttEvents atomic.Int32
	r := New(cfg, dev, key, fsk.New(), func(bool) { pttEvents.Add(1) })

	if !r.MonitorOnly() {
		t.Fatal("MonitorOnly() should report true")
	}
	for i := 0; i < 5; i++ {
		err := r.Send(context.Background(), []byte("this must never go out"))
		if !errors.Is(err, ErrMonitorOnly) {
			t.Fatalf("Send() = %v; want ErrMonitorOnly", err)
		}
	}
	if n := key.keys.Load(); n != 0 {
		t.Errorf("transmitter was keyed %d times on a monitor-only station", n)
	}
	if n := dev.plays.Load(); n != 0 {
		t.Errorf("audio was played %d times on a monitor-only station", n)
	}
	if n := pttEvents.Load(); n != 0 {
		t.Errorf("%d PTT notifications were emitted on a monitor-only station", n)
	}
}

// The same radio without the interlock must still transmit, or the test above
// would pass for the wrong reason.
func TestNormalStationDoesTransmit(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: no capture is running to update the level
	cfg.Persistence = 1.0
	r := New(cfg, dev, key, fsk.New(), nil)

	if r.MonitorOnly() {
		t.Fatal("a normal station should not report monitor-only")
	}
	if err := r.Send(context.Background(), []byte("hello")); err != nil {
		t.Fatalf("Send() = %v; want success", err)
	}
	if key.keys.Load() != 1 || dev.plays.Load() != 1 {
		t.Fatalf("expected exactly one key and one play, got %d and %d",
			key.keys.Load(), dev.plays.Load())
	}
}

// Guard against the frame-size cap silently disappearing: a waveform that would
// hold the transmitter down beyond the limit must be refused before keying.
func TestOverlongFrameRefusedBeforeKeying(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.MaxTransmit = 1 // effectively zero
	r := New(cfg, dev, key, fsk.New(), nil)
	if err := r.Send(context.Background(), []byte("too long for this limit")); err == nil {
		t.Fatal("expected the transmit-time limit to refuse this frame")
	}
	if key.keys.Load() != 0 {
		t.Error("the transmitter was keyed despite the frame being refused")
	}
}

var _ phy.Modem = fsk.New()
