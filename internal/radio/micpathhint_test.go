package radio

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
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
	// The waveform names are the ones the modem reports, taken from the
	// modem. This table used to spell them by hand, as "sterna-ofdm-wide/"
	// and "sterna-ofdm-mic/", and went on passing after the profiles were
	// renamed dataport-wide and anyradio: the code under test matched the
	// same stale prefix, so the two agreed with each other and with no
	// waveform that exists.
	name := func(p *ofdm.Profile) string {
		w, err := ofdm.NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		return w.Name()
	}
	// The advice names a profile, and it has to be one -profile accepts.
	advice := regexp.MustCompile(`try -profile ([a-z-]+)`)

	for _, tc := range []struct {
		waveform string
		wantHint bool
		why      string
	}{
		{name(ofdm.DataPort), true, "dataport reaches below a mic path's corner"},
		{name(ofdm.DataPortWide), true, "dataport-wide starts at the same carrier"},
		{name(ofdm.AnyRadio), false, "a station already on anyradio has taken the advice"},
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

		named := advice.FindAllStringSubmatch(buf.String(), -1)
		if got := len(named) > 0; got != tc.wantHint {
			t.Errorf("%s: hint=%v, want %v (%s)\nlog: %s",
				tc.waveform, got, tc.wantHint, tc.why, buf.String())
		}
		if len(named) > 1 {
			t.Errorf("%s: advice repeated %d times; once per session is enough",
				tc.waveform, len(named))
		}
		for _, n := range named {
			if p, ok := ofdm.ProfileByName(n[1]); !ok || p != ofdm.AnyRadio {
				t.Errorf("%s: the advice is to try -profile %s; the profile for a microphone path is %s, and -profile takes one of %v",
					tc.waveform, n[1], ofdm.AnyRadio.Name(), ofdm.ProfileNames())
			}
		}
	}
}

// A device that starts but never delivers a chunk is a wedged interface, not a
// quiet channel, and the read loop cannot tell them apart — it blocks forever.
// The watchdog turns that silence into a message an operator can act on. Seen
// on the bench when a hard-killed process left an AIOC stuck until it was
// physically re-plugged; without this the station sat at "radio ready" with no
// further output and no clue why.
func TestSilentCaptureIsReportedNotHungForever(t *testing.T) {
	// A synchronised sink: the watchdog logs from its own goroutine and this
	// test polls for its line, so a bare bytes.Buffer is a data race between
	// the harness and the code under test.
	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))

	m := &namedModem{name: "sterna-ofdm-anyradio/QPSK-1/2", rx: &deafRx{}}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 1
	// silentDevice never sends a chunk, which is exactly the wedged case.
	r := New(cfg, silentDevice{}, &recordingKeyer{}, m, nil)
	r.SetLogger(log)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(captureDeadline + 3*time.Second)
	for !strings.Contains(buf.String(), "not delivering samples") &&
		!strings.Contains(buf.String(), "no audio from the capture device") &&
		time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	_ = r.Close()

	if !strings.Contains(buf.String(), "no audio from the capture device") {
		t.Errorf("a capture that delivered nothing was not reported within %v; "+
			"the station would sit silent forever\nlog: %s",
			captureDeadline+3*time.Second, buf.String())
	}
}

// silentDevice opens cleanly and then delivers nothing, ever.
type silentDevice struct{}

func (silentDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}
func (silentDevice) Play([]int16) error { return nil }
func (silentDevice) Close() error       { return nil }
func (silentDevice) String() string     { return "silent" }
