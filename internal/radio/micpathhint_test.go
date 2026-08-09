package radio

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sterna/phy"
)

// deafRx decodes headers and never a payload — the exact signature of a
// microphone path dispersing the band past the cyclic prefix.
type deafRx struct{ dead atomic.Int64 }

func (r *deafRx) Process([]int16) [][]byte { r.dead.Add(1); return nil }
func (r *deafRx) Level() float64           { return 0.001 }
func (r *deafRx) Reset()                   {}
func (r *deafRx) Undecoded() int           { return int(r.dead.Load()) }

// feedingDevice delivers audio until it is stopped, so the capture loop
// actually runs. recordingDevice never emits a chunk.
type feedingDevice struct{}

func (feedingDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case ch <- make([]int16, 480):
			}
		}
	}()
	return ch, nil
}
func (feedingDevice) Play([]int16) error { return nil }
func (feedingDevice) Close() error       { return nil }
func (feedingDevice) String() string     { return "feeding" }

type namedModem struct {
	name string
	rx   *deafRx
}

func (m *namedModem) Name() string                     { return m.name }
func (m *namedModem) SampleRate() int                  { return 48000 }
func (m *namedModem) MaxPayload() int                  { return 128 }
func (m *namedModem) Modulate([]byte) ([]int16, error) { return nil, nil }
func (m *namedModem) FrameDuration(int) time.Duration  { return time.Second }
func (m *namedModem) NewReceiver() phy.Receiver        { return m.rx }

// A run of frames whose header decoded and whose payload did not is a
// diagnosis, not just a count. Reporting it without one cost a day on the air:
// it reads as a weak signal, and it is not — the band is arriving, and a
// microphone path's corner is dispersing it past the cyclic prefix.
func TestRepeatedPayloadDeathsSuggestTheMicProfile(t *testing.T) {
	for _, tc := range []struct {
		waveform string
		wantHint bool
		why      string
	}{
		{"sterna-ofdm/QAM16-3/4", true, "narrow reaches below a mic path's corner"},
		{"sterna-ofdm-wide/QAM16-3/4", true, "wide reaches lower still"},
		{"sterna-ofdm-mic/QAM16-3/4", false, "a station already on mic has taken the advice"},
	} {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		m := &namedModem{name: tc.waveform, rx: &deafRx{}}
		cfg := DefaultConfig()
		cfg.BusyThreshold = 1
		r := New(cfg, feedingDevice{}, &recordingKeyer{}, m, nil)
		r.SetLogger(log)

		ctx, cancel := context.WithCancel(context.Background())
		if err := r.Start(ctx); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for m.rx.Undecoded() < payloadDeathsBeforeHint+2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		_ = r.Close()

		got := strings.Contains(buf.String(), "-profile mic")
		if got != tc.wantHint {
			t.Errorf("%s: hint=%v, want %v (%s)\nlog: %s",
				tc.waveform, got, tc.wantHint, tc.why, buf.String())
		}
		if tc.wantHint && strings.Count(buf.String(), "-profile mic") != 1 {
			t.Errorf("%s: advice repeated %d times; once per session is enough",
				tc.waveform, strings.Count(buf.String(), "-profile mic"))
		}
	}
}
