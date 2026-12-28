package audio

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// NewRecorder wraps dev so that every captured sample is also kept and
// written to a WAV file when the device closes. It exists for bring-up: when
// a frame is lost on the air, a recording turns "it vanished" into evidence —
// the exact samples the demodulator saw can be replayed offline with the wav
// backend and examined, on any machine.
//
// The recording is held in memory, which keeps the hot path to an append and
// is fine for the test runs this is meant for. It is not free on a long run:
// 96 kB a second is about 5.5 MiB a minute and 330 MiB an hour, which a small
// Raspberry Pi runs out of within hours. At the most a WAV file can describe,
// 12 h 25 min, recording stops with a warning rather than writing a file whose
// size fields have wrapped; the modem carries on regardless.
func NewRecorder(dev Device, path string) Device {
	return &recorder{Device: dev, path: path, limit: maxWAVSamples, log: loggerOf(dev)}
}

type recorder struct {
	Device
	path  string
	limit int // samples kept before recording stops; maxWAVSamples outside tests
	log   *slog.Logger

	mu      sync.Mutex
	samples []int16
	full    bool

	// chunk is the longest chunk that has passed through, in samples: what
	// one slot of this stage can hold. See CaptureBacklog.
	chunk atomic.Int64
}

// CaptureBacklog is what the wrapped device reports plus this stage: the
// recorder's own channel and the chunk it has in hand. Unknown when the
// wrapped device does not know, and until a chunk has passed, because the
// recorder is not told how long a chunk is and learns it from the first.
func (r *recorder) CaptureBacklog() (time.Duration, bool) {
	inner, known := CaptureBacklog(r.Device)
	chunk := int(r.chunk.Load())
	if !known || chunk == 0 {
		return 0, false
	}
	return inner + samplesAsDuration(queuedChunks*chunk), true
}

// Unclocked is the wrapped device's answer: recording a capture does not
// change what paces it.
func (r *recorder) Unclocked() bool { return IsUnclocked(r.Device) }

// HearsNothing is the wrapped device's answer too.
func (r *recorder) HearsNothing() bool { return IsDeafByDesign(r.Device) }

func (r *recorder) Capture(ctx context.Context) (<-chan []int16, error) {
	in, err := r.Device.Capture(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan []int16, captureQueue)
	go func() {
		defer close(out)
		// Both waits end on the context. The wrapped device is expected to
		// close its stream when the capture is cancelled, and a reader to
		// keep reading, but this goroutine used to rely on both: with either
		// gone it stayed for the life of the process, holding the device's
		// own capture goroutine blocked behind it.
		for {
			var chunk []int16
			select {
			case c, open := <-in:
				if !open {
					return
				}
				chunk = c
			case <-ctx.Done():
				return
			}
			if n := int64(len(chunk)); n > r.chunk.Load() {
				r.chunk.Store(n)
			}
			r.mu.Lock()
			take := min(len(chunk), r.limit-len(r.samples))
			r.samples = append(r.samples, chunk[:take]...)
			stopped := take < len(chunk) && !r.full
			r.full = r.full || take < len(chunk)
			r.mu.Unlock()
			if stopped {
				r.log.Warn("audio: recording stopped — a WAV file cannot describe any more; "+
					"the file will hold the start of the run, and the modem carries on",
					"path", r.path,
					"recorded", (time.Duration(r.limit) * time.Second / SampleRate).Round(time.Second))
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (r *recorder) Close() error {
	err := r.Device.Close()
	r.mu.Lock()
	s := r.samples
	r.samples = nil
	r.mu.Unlock()
	if len(s) > 0 {
		if werr := WriteWAV(r.path, s); werr != nil && err == nil {
			err = werr
		}
	}
	return err
}

func (r *recorder) String() string {
	return r.Device.String() + " recording to " + r.path
}

// loggerOf finds the Logger a device was opened with, so a wrapper such as the
// recorder reports into the same log without every caller passing it twice.
// A device that has none gets a discard logger, as Open gives a Config
// without one.
func loggerOf(dev Device) *slog.Logger {
	if d, ok := dev.(interface{ logger() *slog.Logger }); ok {
		if l := d.logger(); l != nil {
			return l
		}
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
