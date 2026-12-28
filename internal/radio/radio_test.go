package radio

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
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
func (d *recordingDevice) Play(_ []int16) error { d.plays.Add(1); return nil }
func (d *recordingDevice) Close() error         { return nil }
func (d *recordingDevice) String() string       { return "recording" }

// The keyer counts its releases as well as its keys. It used not to, so no
// test built on it could notice a transmission that never unkeyed (audit
// 2026-12-27, weak tests).
type recordingKeyer struct {
	keys   atomic.Int32
	unkeys atomic.Int32
}

func (k *recordingKeyer) Key() error     { k.keys.Add(1); return nil }
func (k *recordingKeyer) Unkey() error   { k.unkeys.Add(1); return nil }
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
	// And it ends: Send has returned, so the release has been made or it
	// never will be. The order of key, audio and release is held by
	// TestEveryPTTOnHasItsOff.
	if n := key.unkeys.Load(); n != 1 {
		t.Fatalf("one transmission released the transmitter %d times", n)
	}
}

// Guard against the frame-size cap silently disappearing: a waveform that would
// hold the transmitter down beyond the limit must be refused before keying.
func TestOverlongFrameRefusedBeforeKeying(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.MaxTransmit = 1 // effectively zero
	// A channel that reads clear and a draw that always wins. Without them
	// the unmeasured squelch read busy, and this test accepted any error: with
	// the cap gone, carrier sense gave up after its half minute and that
	// refusal passed for the cap's (audit 2026-12-27, weak tests). Now the
	// only thing between this frame and the transmitter is the cap.
	cfg.BusyThreshold = 1.0
	cfg.Persistence = 1.0
	r := New(cfg, dev, key, fsk.New(), nil)
	err := r.Send(context.Background(), []byte("too long for this limit"))
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("send returned %v; want the transmit-time limit to refuse this frame", err)
	}
	if key.keys.Load() != 0 || dev.plays.Load() != 0 {
		t.Error("the transmitter was reached despite the frame being refused")
	}
}

var _ phy.Modem = fsk.New()

// A step down the mode ladder stretches every frame — fewer bits per symbol,
// same payload — and a step that made frames illegal under the transmit
// budget would kill the session the moment it tried to help it. The radio
// owns the budget, so the radio refuses the step and leaves the mode alone.
func TestStepDownRefusedWhenFramesWouldNoLongerFit(t *testing.T) {
	w, err := ofdm.NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(127) // 9.2 s at QAM16-1/2; the rung below is 12.3 s

	cfg := DefaultConfig()
	cfg.MaxTransmit = 10 * time.Second
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, w, nil)
	if r.TxMode() != "QAM16-1/2" {
		t.Fatalf("TxMode = %q", r.TxMode())
	}
	if r.StepDown() {
		t.Fatal("stepped down into frames that cannot be transmitted")
	}
	if r.TxMode() != "QAM16-1/2" {
		t.Fatalf("refused step left the mode at %s", r.TxMode())
	}

	// The same step under a budget that fits it must be allowed.
	w2, _ := ofdm.NewWaveform("QAM16-1/2")
	w2.SetPayloadBlocks(127)
	cfg.MaxTransmit = 60 * time.Second
	r2 := New(cfg, &recordingDevice{}, &recordingKeyer{}, w2, nil)
	if !r2.StepDown() || r2.TxMode() != "QPSK-3/4" {
		t.Fatalf("step refused under a 60 s budget; mode %s", r2.TxMode())
	}

	// A modem without a ladder reports no mode and refuses every step, which
	// is how the link layer knows rate control has nothing to work with.
	r3 := New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if r3.TxMode() != "" || r3.StepDown() || r3.StepUp() {
		t.Fatal("a ladderless modem pretended to have a mode ladder")
	}
}

// MaxBatch is what lets the link layer group by airtime instead of finding
// out from a refusal: the answer must match what SendBatch will actually
// accept, gaps included, and must never be zero — a lone over-limit frame is
// refused at send time with an error naming the limit, not hidden here.
func TestMaxBatchMatchesWhatSendBatchAccepts(t *testing.T) {
	m := fsk.New()
	cfg := DefaultConfig()

	size := 64 // encoded frame bytes; airtime comes from the modem itself
	one := m.FrameDuration(size)

	// A limit of 2.5 frames' airtime: two fit (one gap), three do not.
	cfg2 := cfg
	cfg2.MaxTransmit = 2*one + cfg.InterFrameGap + one/2
	r2 := New(cfg2, &recordingDevice{}, &recordingKeyer{}, m, nil)
	if got := r2.MaxBatch([]int{size, size, size, size}); got != 2 {
		t.Errorf("MaxBatch under a 2.5-frame limit = %d; want 2", got)
	}

	// No limit configured: the whole window fits.
	cfg3 := cfg
	cfg3.MaxTransmit = 0
	r3 := New(cfg3, &recordingDevice{}, &recordingKeyer{}, m, nil)
	if got := r3.MaxBatch([]int{size, size, size}); got != 3 {
		t.Errorf("MaxBatch with no limit = %d; want 3", got)
	}

	// A single frame over the limit still reports 1, so the refusal happens
	// loudly in SendBatch rather than as a session that never sends anything.
	cfg4 := cfg
	cfg4.MaxTransmit = one / 2
	r4 := New(cfg4, &recordingDevice{}, &recordingKeyer{}, m, nil)
	if got := r4.MaxBatch([]int{size, size}); got != 1 {
		t.Errorf("MaxBatch with an over-limit first frame = %d; want 1", got)
	}
}

// The instantaneous level is a smoothed RMS sampled whenever a status tick
// happens to fire, so on a channel that is idle between transmissions it
// reports the noise floor far more often than the signal. Gain was being set
// from it, which understated the signal by tens of dB. The peak hold is the
// number that answers "how loud was the transmission".
func TestPeakLevelHoldsTheLoudestAndResets(t *testing.T) {
	r := &Radio{}
	for _, lvl := range []float64{0.001, 0.2, 0.003, 0.05} {
		r.observePeak(lvl)
	}
	if got := r.PeakLevel(); got != 0.2 {
		t.Errorf("PeakLevel() = %v, want the loudest seen (0.2)", got)
	}
	// Reading starts a fresh measurement, so a quiet interval after a loud one
	// reports quiet rather than the old maximum forever.
	r.observePeak(0.004)
	if got := r.PeakLevel(); got != 0.004 {
		t.Errorf("PeakLevel() = %v after a reset, want 0.004", got)
	}
	if got := r.PeakLevel(); got != 0 {
		t.Errorf("PeakLevel() = %v with nothing heard, want 0", got)
	}
}

// A station that has not yet heard the channel must not call it clear. The
// measured squelch exists so carrier sense cannot be blind, and it answered
// this correctly from the start — but Busy() read a latch updated only on
// transitions by the capture goroutine, whose zero value is "clear". For the
// first captured chunk after Start, a station would therefore have transmitted
// over anyone already on frequency. Found by the session harness.
func TestUnmeasuredChannelCountsAsBusy(t *testing.T) {
	cfg := DefaultConfig()
	// No BusyThreshold: the floor is to be measured, and nothing has been
	// captured yet, so nothing is known.
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if _, _, ready := r.Squelch(); ready {
		t.Fatal("the squelch claimed to be ready before hearing anything")
	}
	if !r.Busy() {
		t.Error("a channel this station has never listened to was reported clear")
	}

	// A deliberate override is a decision, not a measurement, and must still
	// bypass it.
	cfg.BusyThreshold = 1.0
	if o := New(cfg, &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil); o.Busy() {
		t.Error("an explicitly configured threshold was overridden by the guard")
	}
}
