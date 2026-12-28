package radio

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/phy/ofdm"
)

// spanKeyer records how long each transmission held the key, and pacedDevice
// takes as long to play audio as a sound card does, so the span is the keyed
// time a station would have: lead, audio and tail.
type spanKeyer struct {
	mu    sync.Mutex
	on    time.Time
	spans []time.Duration
}

func (k *spanKeyer) Key() error {
	k.mu.Lock()
	k.on = time.Now()
	k.mu.Unlock()
	return nil
}
func (k *spanKeyer) Unkey() error {
	k.mu.Lock()
	k.spans = append(k.spans, time.Since(k.on))
	k.mu.Unlock()
	return nil
}
func (k *spanKeyer) Close() error   { return nil }
func (k *spanKeyer) String() string { return "span" }

type pacedDevice struct {
	recordingDevice
	rate int
}

func (d *pacedDevice) Play(s []int16) error {
	time.Sleep(time.Duration(float64(len(s)) / float64(d.rate) * float64(time.Second)))
	return nil
}

// A general call goes out at the rung the rate ladder stands on and at the
// lead the radio holds at that moment, in one transmission with its
// identification. docs/TNC.md gives its keyed time on those terms, and
// TestWhatTheGeneralCallIntervalCosts in internal/tnc computes the figures
// from the waveform's samples; here the real radio behind the real link layer
// keys for them.
//
// Neither is the calling rung nor the configured lead by any rule: a station
// that has held no session stands on its ceiling, QAM16-3/4 as shipped, one
// whose last session stepped down calls from where that left it, and a call
// made during a session goes at the lead the session has lengthened.
func TestAGeneralCallKeysForWhatTheDocumentsSay(t *testing.T) {
	if testing.Short() {
		t.Skip("keys four general calls in real time")
	}
	// Joined as the program joins them: the shipped radio defaults but for
	// the persistence draw, anyradio at the shipped QAM16-3/4, rate control
	// on.
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	key := &spanKeyer{}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.5 // marks the squelch ready
	cfg.Persistence = 1     // a clear channel is taken at the first slot
	r := New(cfg, &pacedDevice{rate: w.SampleRate()}, key, w, nil)
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = "SM0ABC"
	lcfg.Adapt = true
	s, err := arq.New(lcfg, r)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	go func() {
		for range s.Events() {
		}
	}()
	t.Cleanup(func() { cancel(); <-done })

	call := func(what, rung string, lead, want time.Duration) {
		t.Helper()
		if got := r.TxMode(); got != rung {
			t.Fatalf("%s: the ladder stands on %s, want %s", what, got, rung)
		}
		if got := r.LeadTime(); got != lead {
			t.Fatalf("%s: the lead is %s, want %s", what, got, lead)
		}
		if err := s.SendCQ("NARROW"); err != nil {
			t.Fatalf("%s: SendCQ: %v", what, err)
		}
		key.mu.Lock()
		n, got := len(key.spans), key.spans[len(key.spans)-1]
		key.mu.Unlock()
		t.Logf("%s: %s, lead %s, keyed %.2f s in transmission %d", what, rung, lead, got.Seconds(), n)
		// Never shorter than the figure, and longer only by what a loaded
		// machine adds to three sleeps.
		if got < want-10*time.Millisecond || got > want+time.Second {
			t.Errorf("%s: keyed for %.2f s; the waveform's samples make it %.2f s", what, got.Seconds(), want.Seconds())
		}
		if got := r.TxMode(); got != rung {
			t.Errorf("%s: the call moved the ladder to %s", what, got)
		}
	}
	ms := time.Millisecond
	call("a station that has held no session", "QAM16-3/4", 500*ms, 940*ms)
	r.StepDown()
	r.StepDown()
	call("a ladder left two rungs down", r.TxMode(), 500*ms, 1070*ms)
	for r.StepDown() {
	}
	call("a ladder left at the floor", "BPSK-1/2", 500*ms, 1600*ms)
	r.SetLeadTime(MaxLeadTime)
	call("the floor, at the longest lead", "BPSK-1/2", MaxLeadTime, 3100*ms)
	key.mu.Lock()
	n := len(key.spans)
	key.mu.Unlock()
	if n != 4 {
		t.Errorf("%d transmissions for four general calls; an identification and its call share one", n)
	}
}
