package radio

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/ofdm"
)

// syncBuffer is a log sink a test may read while the radio is still writing to
// it. The capture goroutine logs from its own goroutine, so polling a bare
// bytes.Buffer for a line to appear is a data race — found by -race, and it is
// the harness rather than the modem.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// playbackDevice feeds a fixed recording and then silence, so a capture loop
// sees one busy period with a definite end.
type playbackDevice struct{ audio []int16 }

func (d playbackDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		send := func(b []int16) bool {
			select {
			case <-ctx.Done():
				return false
			case ch <- b:
				return true
			}
		}
		for off := 0; off < len(d.audio); off += 4800 {
			end := off + 4800
			if end > len(d.audio) {
				end = len(d.audio)
			}
			if !send(d.audio[off:end]) {
				return
			}
		}
		for {
			if !send(make([]int16, 4800)) {
				return
			}
		}
	}()
	return ch, nil
}
func (playbackDevice) Play([]int16) error { return nil }
func (playbackDevice) Close() error       { return nil }
func (playbackDevice) String() string     { return "playback" }

// A station on the wrong profile hears carrier and decodes nothing, and until
// now was told nothing — the profile is not negotiated, and a foreign frame's
// header cannot even be reached, so no bit the sender might set would help.
// What can be done is asking whether some *other* profile's receiver can read
// what this one could not.
func TestAProfileMismatchIsNamedRatherThanSilent(t *testing.T) {
	// Two frames on the dataport profile, so the busy period comfortably
	// exceeds the length at which the question becomes worth asking.
	sender, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.DataPort)
	if err != nil {
		t.Fatal(err)
	}
	var air []int16
	air = append(air, make([]int16, 4800)...)
	for i := 0; i < 2; i++ {
		pcm, err := sender.Modulate(bytes.Repeat([]byte{byte(i + 1)}, sender.MaxPayload()))
		if err != nil {
			t.Fatal(err)
		}
		air = append(air, pcm...)
	}
	if len(air) < probeAfterSilentBusy {
		t.Fatalf("test signal is %d samples, under the %d the probe needs",
			len(air), probeAfterSilentBusy)
	}

	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// ...heard by a station on the default profile, which cannot read it.
	listener, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, playbackDevice{audio: air}, &recordingKeyer{}, listener, nil)
	r.SetLogger(log)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(buf.String(), "different profiles") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	_ = r.Close()

	out := buf.String()
	if !strings.Contains(out, "different profiles") {
		t.Fatalf("a dataport station went unremarked by an anyradio receiver; "+
			"a mismatch is a dead link and the operator gets no other clue\nlog: %s", out)
	}
	if !strings.Contains(out, "dataport") {
		t.Errorf("the warning does not name the profile actually heard, which is "+
			"the whole point of probing rather than guessing\nlog: %s", out)
	}
}
