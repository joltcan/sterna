package radio

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// The probe exchange finds these capabilities by type assertion, which fails
// silently: a method renamed here would not break the build, it would leave
// every probe unanswered and every octet-10 figure reading zero. Assert them.
var (
	_ arq.Prober                 = (*Radio)(nil)
	_ arq.ChannelWaitTransceiver = (*Radio)(nil)
)

// The same for the count of keyups the link layer reads around a general
// call. Renamed here, a call refused by carrier sense would silently go back
// to starting the interval between general calls, with every test of either
// package still passing.
var _ arq.KeyCounter = (*Radio)(nil)

// Seam 3's leftover: a frame that must state how long this station waited for
// the channel can only carry a true figure if it is built after carrier sense
// and before the transmitter is keyed. Measured after the fact it would
// describe the previous transmission; measured before the wait it would be
// zero.
func TestFramesCanBeBuiltAfterCarrierSenseAndSeeTheWait(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.SlotTime = 10 * time.Millisecond
	cfg.Persistence = 1
	// An explicit threshold marks the squelch ready, so carrier sense answers
	// from measurement rather than treating an unheard channel as busy.
	cfg.BusyThreshold = 0.5
	r := New(cfg, dev, key, fsk.New(), nil)

	// Busy for a few slots, then clear: the wait is real and the builder must
	// see it.
	r.busy.Store(true)
	go func() {
		time.Sleep(60 * time.Millisecond)
		r.busy.Store(false)
	}()

	var saw time.Duration
	built := 0
	err := r.SendBatchAfterWait(context.Background(), func(wait time.Duration) ([][]byte, error) {
		saw, built = wait, built+1
		return [][]byte{[]byte("pong")}, nil
	})
	if err != nil {
		t.Fatalf("SendBatchAfterWait: %v", err)
	}
	if built != 1 {
		t.Fatalf("the frame was built %d times; one transmission is one build", built)
	}
	if saw < 50*time.Millisecond {
		t.Fatalf("the builder was told the channel wait was %s; it was held for about 60ms", saw)
	}
	if n := key.keys.Load(); n != 1 {
		t.Fatalf("the transmitter was keyed %d times", n)
	}
	if n := dev.plays.Load(); n != 1 {
		t.Fatalf("%d transmissions reached the device", n)
	}
}

// The interlock is the first thing on every transmit path, and this one is a
// transmit path like any other. A monitor-only station must not even acquire
// the channel: believing it had is how a later change turns into a key-up.
func TestSendBatchAfterWaitObeysTheMonitorInterlock(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.Monitor = true
	r := New(cfg, dev, key, fsk.New(), nil)

	built := false
	err := r.SendBatchAfterWait(context.Background(), func(time.Duration) ([][]byte, error) {
		built = true
		return [][]byte{[]byte("pong")}, nil
	})
	if !errors.Is(err, ErrMonitorOnly) {
		t.Fatalf("SendBatchAfterWait = %v; want ErrMonitorOnly", err)
	}
	if built {
		t.Error("a monitor-only station built a frame to transmit")
	}
	if key.keys.Load() != 0 || dev.plays.Load() != 0 {
		t.Error("a monitor-only station reached the transmitter")
	}
}

// A station with no measurement has nothing truthful to say, and says nothing.
// The alternative — a plausible-looking zero — is a wrong measurement of
// somebody else's transmitter.
func TestProbeMeasurementIsAbsentUntilSomethingHasBeenHeard(t *testing.T) {
	r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if _, ok := r.ProbeMeasurement(); ok {
		t.Fatal("a radio that has heard nothing produced a measurement")
	}

	n := 50
	snd := phy.Sounding{
		Serial: 1, At: time.Now(), Stage: phy.StagePayload,
		ProfName: "dataport", CarLo: 8, CarHi: 57,
		ModeName: "BPSK-1/2", ModeBits: 1,
		Pilot:   make([]bool, n),
		LevelDB: make([]float64, n),
		MERdB:   make([]float64, n),
		SNRdB:   21.5, SNRValid: true,
	}
	for i := 0; i < n; i++ {
		snd.Pilot[i] = probe.IsPilot(i)
		snd.MERdB[i] = 22
	}
	r.pathMu.Lock()
	r.lastSnd, r.haveSnd = snd, true
	r.pathMu.Unlock()

	m, ok := r.ProbeMeasurement()
	if !ok {
		t.Fatal("a complete sounding produced no measurement")
	}
	if m.CarLo != 8 || m.CarHi != 57 || m.ModeName() != "BPSK-1/2" {
		t.Fatalf("measurement describes %d..%d at %s", m.CarLo, m.CarHi, m.ModeName())
	}
	if _, err := probe.EncodePong(m); err != nil {
		t.Fatalf("the measurement would not encode: %v", err)
	}
}

// The catalogue a probe result is analysed against has to be the same table the
// passive report uses, or a probe and the window could recommend profiles from
// two different lists.
func TestProbeAndPathShareOneCatalogue(t *testing.T) {
	r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	got, want := r.Profiles(), pathCatalogue()
	if len(got) != len(want) || len(got) == 0 {
		t.Fatalf("the probe catalogue has %d entries and the path catalogue %d",
			len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("entry %d differs: %+v against %+v", i, got[i], want[i])
		}
	}
}
