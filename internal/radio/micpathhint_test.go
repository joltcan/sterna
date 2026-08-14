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

// A reply must transmit into the gap its own trigger created, not wait for
// carrier sense to agree the gap exists.
//
// The busy channel is constructed from the squelch's own safety rule: before
// the floor has been measured, Busy() is true — the deliberate fail-closed
// direction — and a device that never delivers audio keeps it that way for
// the whole test. Send must refuse to transmit into it; SendReply must go
// anyway, because the frame it answers is itself proof the channel just went
// quiet.
func TestSendReplySkipsCarrierSenseAndSendWaits(t *testing.T) {
	// The exemption is opt-in until the interleaved on-air rerun settles
	// whether it helps; this test covers the mechanism, so opt in.
	t.Setenv("STERNA_REPLY_CS", "go")
	m := &namedModem{name: "sterna-ofdm-anyradio/QPSK-1/2", rx: &deafRx{}}
	dev := &recordingDevice{}
	r := New(DefaultConfig(), dev, &recordingKeyer{}, m, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.Close() //nolint:errcheck

	if !r.Busy() {
		t.Fatal("an unmeasured channel must read busy; the interlock fails open")
	}

	sctx, scancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer scancel()
	if err := r.Send(sctx, []byte("data")); err == nil {
		t.Fatal("Send transmitted into a busy channel; carrier sense is the interlock")
	}
	if got := dev.plays.Load(); got != 0 {
		t.Fatalf("Send played %d transmissions while busy", got)
	}
	if err := r.SendReply(ctx, []byte("ack")); err != nil {
		t.Fatalf("SendReply on a busy channel: %v — a reply answers a transmission "+
			"that just ended and must not wait", err)
	}
	if got := dev.plays.Load(); got != 1 {
		t.Fatalf("SendReply produced %d transmissions, want exactly 1", got)
	}
}
