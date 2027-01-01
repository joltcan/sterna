package audio

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// depthDevice is a capture path that knows its depth, or says it does not.
type depthDevice struct {
	Device
	depth time.Duration
	known bool
	feed  chan []int16
}

func (d *depthDevice) CaptureBacklog() (time.Duration, bool) { return d.depth, d.known }
func (d *depthDevice) Capture(context.Context) (<-chan []int16, error) {
	return d.feed, nil
}
func (d *depthDevice) Close() error { return nil }

// A backend that cannot know its depth must say so and not report a number:
// the consumer skips its transmit check for a keyup shorter than the depth,
// and a depth that is too small makes it accuse a healthy station. arecord
// and sox buffer inside another process, and a file has no clock at all.
func TestABackendThatCannotKnowItsDepthSaysSo(t *testing.T) {
	wav, err := Open(Config{Backend: "wav", Capture: filepath.Join(t.TempDir(), "none.wav")})
	if err != nil {
		t.Fatal(err)
	}
	for _, dev := range []Device{
		wav,
		openNull(Config{}),
		&execDevice{cfg: Config{ChunkSamples: 4800}, cmds: soxCommands},
		&execDevice{cfg: Config{ChunkSamples: 4800}, cmds: alsaCommands},
	} {
		if d, known := CaptureBacklog(dev); known {
			t.Errorf("%s reports a capture backlog of %v; it cannot know one", dev, d)
		}
	}
}

// winmm holds what its ring of buffers holds, what the channel behind it
// holds, and the chunk the reader has in hand: 8 + 8 + 1 chunks.
func TestWinMMBacklogIsItsRingItsChannelAndTheChunkInHand(t *testing.T) {
	if got, want := winmmCaptureBacklog(4800), 1700*time.Millisecond; got != want {
		t.Errorf("at the 100 ms chunk winmm reports %v, want %v", got, want)
	}
	// It follows the chunk the station was configured with, not 100 ms.
	if got, want := winmmCaptureBacklog(2400), 850*time.Millisecond; got != want {
		t.Errorf("at a 50 ms chunk winmm reports %v, want %v", got, want)
	}
}

// The recorder is one more stage: its own channel and the chunk it has in
// hand sit behind whatever it wraps. A station run with -record has a deeper
// pipeline than the same station without, and has to report it.
func TestTheRecorderAddsItsOwnStageToTheDepth(t *testing.T) {
	inner := &depthDevice{depth: 1700 * time.Millisecond, known: true, feed: make(chan []int16)}
	rec := NewRecorder(inner, filepath.Join(t.TempDir(), "rec.wav"))

	// Before a chunk has passed it does not know how long a chunk is, so it
	// cannot say how much nine of them hold.
	if d, known := CaptureBacklog(rec); known {
		t.Fatalf("the recorder reports %v before it has seen a chunk", d)
	}
	out, err := rec.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	inner.feed <- make([]int16, 4800)
	<-out
	// A short chunk after a full one does not shrink the answer.
	inner.feed <- make([]int16, 100)
	<-out
	close(inner.feed)
	for range out {
	}
	d, known := CaptureBacklog(rec)
	if want := 1700*time.Millisecond + 900*time.Millisecond; !known || d != want {
		t.Errorf("the recorder reports %v (known %v), want %v: what it wraps plus 9 chunks of its own", d, known, want)
	}

	// What it wraps not knowing is not something the recorder can repair.
	blind := NewRecorder(&depthDevice{feed: make(chan []int16)}, filepath.Join(t.TempDir(), "rec2.wav"))
	if d, known := CaptureBacklog(blind); known {
		t.Errorf("the recorder reports %v over a device that does not know its own depth", d)
	}
	if d, known := CaptureBacklog(NewRecorder(openNull(Config{}), filepath.Join(t.TempDir(), "rec3.wav"))); known {
		t.Errorf("the recorder reports %v over a device with no depth to report", d)
	}
}
