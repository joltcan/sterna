package audio

import (
	"context"
	"sync"
)

// NewRecorder wraps dev so that every captured sample is also kept and
// written to a WAV file when the device closes. It exists for bring-up: when
// a frame is lost on the air, a recording turns "it vanished" into evidence —
// the exact samples the demodulator saw can be replayed offline with the wav
// backend and examined, on any machine.
//
// The recording is held in memory (5.5 MB per minute), which is fine for the
// test runs this is meant for and keeps the hot path to an append.
func NewRecorder(dev Device, path string) Device {
	return &recorder{Device: dev, path: path}
}

type recorder struct {
	Device
	path string

	mu      sync.Mutex
	samples []int16
}

func (r *recorder) Capture(ctx context.Context) (<-chan []int16, error) {
	in, err := r.Device.Capture(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan []int16, 8)
	go func() {
		defer close(out)
		for chunk := range in {
			r.mu.Lock()
			r.samples = append(r.samples, chunk...)
			r.mu.Unlock()
			out <- chunk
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
