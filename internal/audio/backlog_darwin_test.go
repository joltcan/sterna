//go:build darwin && cgo

package audio

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// CoreAudio is the deepest capture path there is: a 16-chunk ring, 4 queue
// buffers, the channel and the chunk in hand. The count comes from the C
// file, so this fails if someone resizes the ring and the figure the radio
// relies on does not follow.
func TestCoreAudioBacklogCountsTheRingTheQueueAndTheTail(t *testing.T) {
	d := &coreAudioDevice{cfg: Config{ChunkSamples: 4800}}
	got, known := CaptureBacklog(d)
	if want := 2900 * time.Millisecond; !known || got != want {
		t.Errorf("at the 100 ms chunk CoreAudio reports %v (known %v), want %v: 16 + 4 + 8 + 1 chunks", got, known, want)
	}
	// A device built with no chunk size captures at the C side's default, and
	// reports for that rather than for a chunk of nothing.
	if got, _ := CaptureBacklog(&coreAudioDevice{}); got != 2900*time.Millisecond {
		t.Errorf("with no chunk size CoreAudio reports %v, want the default chunk's 2.9s", got)
	}
}

// The measurement behind the figure, on a real device: capture, leave the
// channel unread long enough to fill every stage, then count what comes out
// at once. That burst is the audio that was held, and it must not exceed what
// the device reports. Audio arriving after the burst comes at the pace it is
// captured, a chunk every chunk's length, which is how the two are told apart.
//
// Needs a capture device, so it runs only when one is named:
//
//	STERNA_CAPTURE_DEPTH_DEVICE="BlackHole 2ch" go test -run TestCoreAudioHoldsNoMoreThanItReports -v ./internal/audio/
//
// STERNA_CAPTURE_DEPTH_OUT names the playback device the backend opens beside
// it, and STERNA_CAPTURE_DEPTH_RECORD=1 puts the recorder in the path.
//
// The samples are counted and discarded. A virtual loopback device is enough;
// what is measured is the buffering, not the sound.
//
// Measured on 2026-12-27 on a virtual loopback device: 2.5 to 2.6 s held (25
// or 26 chunks) against 2.9 s reported, and with the recorder 3.4 to 3.5 s
// (34 or 35 chunks) against 3.8 s. The count is not constant from run to run.
// It also cannot tell a held queue buffer from one fresh chunk, since the gap
// rule below lets through a chunk that happened to be ready, so it supports
// the ceiling and nothing about which stage held the last chunk.
func TestCoreAudioHoldsNoMoreThanItReports(t *testing.T) {
	name := os.Getenv("STERNA_CAPTURE_DEPTH_DEVICE")
	if name == "" {
		t.Skip("set STERNA_CAPTURE_DEPTH_DEVICE to a capture device's name to measure")
	}
	const chunk = SampleRate / 10
	dev, err := Open(Config{Backend: "coreaudio", Capture: name, Playback: os.Getenv("STERNA_CAPTURE_DEPTH_OUT"), ChunkSamples: chunk})
	if err != nil {
		t.Fatal(err)
	}
	// The recorder is one more stage, and a station run with -record has it.
	if os.Getenv("STERNA_CAPTURE_DEPTH_RECORD") != "" {
		dev = NewRecorder(dev, filepath.Join(t.TempDir(), "depth.wav"))
	}
	defer dev.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := dev.Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Longer than any depth here: every stage full, and the ring dropping.
	time.Sleep(8 * time.Second)
	// Asked after the stall and not before: the recorder cannot say until a
	// chunk has passed through it.
	reported, known := CaptureBacklog(dev)
	if !known {
		t.Fatal("the device does not report a depth")
	}

	held := 0
	last := time.Now()
	for c := range stream {
		// A held chunk follows the one before it at once; a fresh one takes
		// a chunk's length to exist. Half of that separates them.
		if gap := time.Since(last); held > 0 && gap > samplesAsDuration(chunk)/2 {
			break
		}
		held += len(c)
		last = time.Now()
	}
	got := samplesAsDuration(held)
	t.Logf("held %v of audio (%d chunks); the device reports at most %v", got, held/chunk, reported)
	if got > reported {
		t.Errorf("the capture path held %v, more than the %v it reports", got, reported)
	}
	// Under the channel and the ring alone, the stall did not fill it and
	// the run measured nothing.
	if floor := samplesAsDuration((16 + captureQueue) * chunk); got < floor {
		t.Errorf("the capture path held only %v; a stalled reader should find at least the ring and the channel, %v", got, floor)
	}
}
