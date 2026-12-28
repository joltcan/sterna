//go:build linux

package audio

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The stream half of the ALSA backend, the one the deployed stations run on,
// had no test: what the capture loop does with an overrun, with a stream
// that will not restart and with one that fails outright, and what Play does
// with an underrun and with the drain it must wait for (audit 2026-12-27,
// radio-audio-05). The ioctls themselves need a sound card. What is driven
// here is everything around them, through the two interfaces a *pcmStream
// satisfies, with a script standing in for the card.

// alsaLog is a log two goroutines may use.
type alsaLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *alsaLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *alsaLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// scriptedCard answers each readPeriod with the next step of its script: an
// error, or a period filled with the step's sample. Past the end of the
// script it blocks, as a card with nothing to say blocks a read, until the
// test ends.
type scriptedCard struct {
	mu         sync.Mutex
	steps      []cardStep
	recovers   int
	recoverErr error
	idle       chan struct{}
}

type cardStep struct {
	err    error
	sample int16
	// right, on a stereo step, is what the second channel of each frame
	// carries; a step that is not stereo fills every sample alike.
	right  int16
	stereo bool
}

func (c *scriptedCard) readPeriod(buf []byte) error {
	c.mu.Lock()
	if len(c.steps) == 0 {
		c.mu.Unlock()
		<-c.idle
		return syscall.EBADF // the stream was closed under the read
	}
	step := c.steps[0]
	c.steps = c.steps[1:]
	c.mu.Unlock()
	if step.err != nil {
		return step.err
	}
	for i := 0; i+1 < len(buf); i += 2 {
		v := step.sample
		if step.stereo && i%4 == 2 {
			v = step.right
		}
		buf[i], buf[i+1] = byte(uint16(v)), byte(uint16(v)>>8)
	}
	return nil
}

func (c *scriptedCard) recover() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recovers++
	return c.recoverErr
}

// runCapture runs the capture loop over a scripted card as Capture runs it
// over a real one, and returns the stream of chunks.
func runCapture(t *testing.T, channels int, card *scriptedCard) (*alsaDevice, <-chan []int16, *alsaLog, context.CancelFunc) {
	t.Helper()
	log := &alsaLog{}
	d := &alsaDevice{log: slog.New(slog.NewTextHandler(log, nil))}
	// Room for one, so a test can release a read the loop may not have
	// reached yet without waiting for it.
	card.idle = make(chan struct{}, 1)
	t.Cleanup(func() { close(card.idle) })
	s := &pcmStream{fd: -1, path: "/dev/snd/pcmC9D0c", channels: channels, period: 4, buffer: 32}
	out := make(chan []int16, captureQueue)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer close(out)
		d.captureLoop(ctx, s, card, out)
	}()
	return d, out, log, cancel
}

func nextChunk(t *testing.T, stream <-chan []int16) ([]int16, bool) {
	t.Helper()
	select {
	case c, ok := <-stream:
		return c, ok
	case <-time.After(20 * time.Second):
		t.Fatal("the capture loop neither delivered a chunk nor ended")
		return nil, false
	}
}

// An overrun is said, counted, recovered from, and the capture goes on: the
// audio either side of the hole still arrives, and the log has the line that
// explains the frame that was lost. EPIPE is the overrun and ESTRPIPE the
// same after a suspend.
func TestACaptureOverrunIsLoggedAndTheStreamGoesOn(t *testing.T) {
	card := &scriptedCard{steps: []cardStep{
		{sample: 11}, {err: syscall.EPIPE}, {sample: 22}, {err: syscall.ESTRPIPE}, {sample: 33},
	}}
	_, stream, log, _ := runCapture(t, 1, card)
	for _, want := range []int16{11, 22, 33} {
		c, ok := nextChunk(t, stream)
		if !ok {
			t.Fatalf("the capture ended at an overrun; the log:\n%s", log)
		}
		if !slices.Equal(c, []int16{want, want, want, want}) {
			t.Fatalf("a period of %d arrived as %v", want, c)
		}
	}
	card.mu.Lock()
	recovers := card.recovers
	card.mu.Unlock()
	if recovers != 2 {
		t.Errorf("the stream was restarted %d times for two overruns", recovers)
	}
	got := log.String()
	if n := strings.Count(got, "capture overrun"); n != 2 {
		t.Errorf("%d overrun lines in the log for two overruns:\n%s", n, got)
	}
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, "overruns_this_run=2") {
		t.Errorf("the overruns are not warned of and counted:\n%s", got)
	}
	if strings.Contains(got, "level=ERROR") {
		t.Errorf("an overrun that was recovered from was logged as an error:\n%s", got)
	}
}

// A stream that cannot be restarted, and one that fails with anything other
// than an overrun, end the capture: the channel closes, which is what the
// radio and then the station act on, and the log says which it was. Going
// round again on a dead stream would be a station that looks alive and hears
// nothing.
func TestACaptureThatCannotGoOnEndsAndSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name string
		card *scriptedCard
		say  string
	}{
		{"an overrun the stream does not restart from",
			&scriptedCard{steps: []cardStep{{sample: 1}, {err: syscall.EPIPE}, {sample: 2}}, recoverErr: syscall.ENODEV},
			"capture could not be restarted"},
		{"the card gone", &scriptedCard{steps: []cardStep{{sample: 1}, {err: syscall.ENODEV}, {sample: 2}}},
			"capture stopped"},
		{"a read that returns nothing", &scriptedCard{steps: []cardStep{{sample: 1}, {err: syscall.EIO}, {sample: 2}}},
			"capture stopped"},
	} {
		_, stream, log, _ := runCapture(t, 1, tc.card)
		if c, ok := nextChunk(t, stream); !ok || c[0] != 1 {
			t.Fatalf("%s: the period before the failure: %v, open %v", tc.name, c, ok)
		}
		if c, ok := nextChunk(t, stream); ok {
			t.Errorf("%s: the capture went on and delivered %v", tc.name, c)
		}
		if got := log.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, tc.say) {
			t.Errorf("%s: the log does not say %q at error level:\n%s", tc.name, tc.say, got)
		}
	}
}

// A capture that is told to stop, by its context or by the device closing,
// ends without an error in the log: a read failing because the stream was
// shut under it is the stop itself, and an operator who stopped the station
// is not told its sound card failed.
func TestAStoppedCaptureEndsQuietly(t *testing.T) {
	for _, how := range []string{"the context is cancelled", "the device is closed"} {
		card := &scriptedCard{steps: []cardStep{{sample: 5}}}
		d, stream, log, cancel := runCapture(t, 1, card)
		if _, ok := nextChunk(t, stream); !ok {
			t.Fatalf("%s: no first period", how)
		}
		// The loop is in, or about to make, a read with nothing to return.
		// Stop it, then let that read fail as a closed stream's does.
		if how == "the context is cancelled" {
			cancel()
		} else {
			d.closed.Store(true)
		}
		card.idle <- struct{}{}
		if c, ok := nextChunk(t, stream); ok {
			t.Errorf("%s: the capture delivered %v after it was stopped", how, c)
		}
		if got := log.String(); got != "" {
			t.Errorf("%s: a capture that was stopped logged:\n%s", how, got)
		}
	}
}

// On a card that only captures in stereo the chunk is the left channel, at
// one sample a frame. The two channels carry different values here: with
// both alike, as they were, taking the right one passed this test.
func TestAStereoCaptureDeliversOneChannel(t *testing.T) {
	_, stream, _, _ := runCapture(t, 2, &scriptedCard{steps: []cardStep{{sample: -7, right: 900, stereo: true}}})
	if c, _ := nextChunk(t, stream); !slices.Equal(c, []int16{-7, -7, -7, -7}) {
		t.Errorf("a stereo period of four frames, -7 on the left and 900 on the right, arrived as %v", c)
	}
}

// A device that is closed stops its capture even when the card goes on
// delivering: the loop looks before each read and does not wait for a read
// to fail. TestAStoppedCaptureEndsQuietly always fails the read after
// closing, which ends the loop by itself, so the look could be removed
// (review 2026-12-28).
//
// The card has more periods ready than the queue holds. Nothing is taken
// until the device is marked closed, so the loop is at most one period past
// a full queue when it next looks: more chunks than that means it read on.
func TestAClosedDeviceStopsACaptureTheCardStillFeeds(t *testing.T) {
	card := &scriptedCard{}
	for i := 0; i < captureQueue+8; i++ {
		card.steps = append(card.steps, cardStep{sample: int16(i)})
	}
	d, stream, log, _ := runCapture(t, 1, card)
	d.closed.Store(true)
	for n := 1; ; n++ {
		if _, ok := nextChunk(t, stream); !ok {
			break
		}
		if n > captureQueue+1 {
			t.Fatalf("the capture went on reading a closed device: %d periods delivered, and the queue holds %d",
				n, captureQueue)
		}
	}
	if got := log.String(); got != "" {
		t.Errorf("a capture stopped by Close logged:\n%s", got)
	}
}

// scriptedOutput is a playback stream that records what it is given.
type scriptedOutput struct {
	wrote    []byte
	writeErr error
	drainErr error
	did      []string
}

func (o *scriptedOutput) writeAll(b []byte) error {
	o.did = append(o.did, "write")
	o.wrote = append(o.wrote, b...)
	return o.writeErr
}

func (o *scriptedOutput) drain() error {
	o.did = append(o.did, "drain")
	return o.drainErr
}

// Play returns when the audio has left the card, which is the drain, and the
// radio unkeys on that return: a Play that skipped the drain would unkey with
// up to a ring of audio still to be played. On a stereo-only card the
// transmission goes to both channels, since which one the interface cable
// takes is the cable's business.
func TestPlayWritesEveryChannelAndWaitsForTheDrain(t *testing.T) {
	samples := []int16{0x1234, -2}
	for _, tc := range []struct {
		channels int
		wire     []byte
	}{
		{1, []byte{0x34, 0x12, 0xfe, 0xff}},
		{2, []byte{0x34, 0x12, 0x34, 0x12, 0xfe, 0xff, 0xfe, 0xff}},
	} {
		o := &scriptedOutput{}
		if err := playOn(o, tc.channels, samples); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(o.wrote, tc.wire) {
			t.Errorf("%d channels: the card was given % x, want % x", tc.channels, o.wrote, tc.wire)
		}
		if !slices.Equal(o.did, []string{"write", "drain"}) {
			t.Errorf("%d channels: Play did %v; want the write, then the drain", tc.channels, o.did)
		}
	}
}

// A transmission the card did not play whole is an error, and each kind says
// what it was: an underrun is a frame sent with a hole in it, which the far
// end cannot decode, and reporting success for it hides a wasted keyup.
func TestAPlaybackTheCardDidNotFinishIsAnError(t *testing.T) {
	drainFailed := errors.New("draining: input/output error")
	for _, tc := range []struct {
		name string
		o    *scriptedOutput
		say  string
		did  []string
	}{
		{"an underrun", &scriptedOutput{writeErr: syscall.EPIPE}, "playback underran", []string{"write"}},
		{"the card gone mid-write", &scriptedOutput{writeErr: syscall.ENODEV}, "writing playback samples", []string{"write"}},
		{"a drain that fails", &scriptedOutput{drainErr: drainFailed}, "draining", []string{"write", "drain"}},
	} {
		err := playOn(tc.o, 1, []int16{1, 2, 3})
		if err == nil || !strings.Contains(err.Error(), tc.say) {
			t.Errorf("%s: Play returned %v; want an error saying %q", tc.name, err, tc.say)
		}
		if !slices.Equal(tc.o.did, tc.did) {
			t.Errorf("%s: Play did %v, want %v", tc.name, tc.o.did, tc.did)
		}
	}
}

// A closed device plays nothing and opens nothing, and a transmission of no
// samples does not open the card either. The device here names a card that
// does not exist, so an open would be an error of another kind.
func TestPlayOnAClosedALSADeviceOpensNothing(t *testing.T) {
	d := &alsaDevice{cfg: Config{ChunkSamples: 4800}, log: slog.New(slog.NewTextHandler(&alsaLog{}, nil)), outCard: 99}
	if err := d.Play(nil); err != nil {
		t.Errorf("playing nothing: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Play([]int16{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("Play on a closed device returned %v; want it refused as closed", err)
	}
}

// readPeriod fills its buffer from a descriptor that gives less than was
// asked, and a read that returns nothing is an error and not a period of
// whatever the buffer held: a pipe here, since the loop around the system
// call is the same.
//
// The period is four times what a pipe holds, so no single read can return
// it and the first is short for certain. It used to be eight bytes written
// in two parts, which arrived together more often than not: a readPeriod
// that returned after one read passed 300 runs of 300 (review 2026-12-28).
//
// writeAll's loop is not held here or anywhere. It is the writer below, but
// a blocking pipe takes a write whole however large, so a writeAll that
// stopped after its first write would pass; showing otherwise needs a
// descriptor that writes short, which is the sound card.
func TestAPeriodIsReadWhole(t *testing.T) {
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		t.Fatal(err)
	}
	rd, wr := &pcmStream{fd: fds[0]}, &pcmStream{fd: fds[1]}
	defer syscall.Close(fds[0])
	want := make([]byte, 256<<10)
	for i := range want {
		want[i] = byte(i*31 + i>>8)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- wr.writeAll(want) }()
	got := make([]byte, len(want))
	done := make(chan error, 1)
	go func() { done <- rd.readPeriod(got) }()
	select {
	case err := <-done:
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("a period larger than the pipe was read with error %v, the bytes as written: %v",
				err, bytes.Equal(got, want))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a period larger than the pipe was never read whole")
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	// The writer goes away: a read of nothing is not a period.
	_ = syscall.Close(fds[1])
	go func() { done <- rd.readPeriod(got) }()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.EIO) {
			t.Errorf("a read that returned nothing gave %v; want an error", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a read that returns nothing was retried for ever")
	}
}
