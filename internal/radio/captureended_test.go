package radio

import (
	"context"
	"errors"
	"testing"

	"github.com/joltcan/sterna/phy/ofdm"
)

// A closed Frames channel has two causes, and only one of them was asked for.
//
// The capture loop closes Frames when the device's stream ends. That happens
// when the caller cancels the context, and it happens when the device stops
// delivering by itself: a sound card unplugged, arecord killed, or a
// recording replayed to its end. A caller that reads the closed channel as
// "stopped" cannot tell a station that was told to stop from one whose
// interface died — `sterna rx` exited with status 0 on both.
func TestCaptureEndingByItselfIsToldFromBeingStopped(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("the device stops delivering", func(t *testing.T) {
		dev := closingDevice{chunks: [][]int16{make([]int16, 4800), make([]int16, 4800)}}
		r := New(DefaultConfig(), dev, &recordingKeyer{}, w, nil)
		if err := r.CaptureErr(); err != nil {
			t.Fatalf("before Start: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := r.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for range r.Frames() {
		}
		// Set before the channel closes, so a reader woken by the close
		// already sees it.
		if err := r.CaptureErr(); !errors.Is(err, ErrCaptureEnded) {
			t.Errorf("the capture ended with the context still live, and CaptureErr = %v", err)
		}
	})

	t.Run("the caller stops it", func(t *testing.T) {
		r := New(DefaultConfig(), silentDevice{}, &recordingKeyer{}, w, nil)
		ctx, cancel := context.WithCancel(context.Background())
		if err := r.Start(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		for range r.Frames() {
		}
		if err := r.CaptureErr(); err != nil {
			t.Errorf("the context was cancelled, which is a stop that was asked for, and CaptureErr = %v", err)
		}
	})
}
