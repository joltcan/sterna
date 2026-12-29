package radio

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// testClock is the radio's clock in a test that needs a reading to grow old:
// it moves only when the test moves it.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock { return &testClock{t: time.Unix(1_800_000_000, 0)} }

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fedDevice is a capture that delivers exactly the chunks a test feeds it,
// and nothing in between: a device whose stream stays open and goes quiet
// whenever the test stops feeding.
type fedDevice struct {
	recordingDevice
	chunks chan []int16
	// playing, if set, is called from Play: the moment this station is keyed.
	playing func()
}

func newFedDevice() *fedDevice { return &fedDevice{chunks: make(chan []int16)} }

func (d *fedDevice) Capture(context.Context) (<-chan []int16, error) { return d.chunks, nil }

func (d *fedDevice) Play(s []int16) error {
	if d.playing != nil {
		d.playing()
	}
	return d.recordingDevice.Play(s)
}

// fedRadio is a started radio on a fedDevice and a testClock, with its
// carrier sense measured (no BusyThreshold) and nothing left to chance in
// the persistence draw.
type fedRadio struct {
	t   *testing.T
	r   *Radio
	dev *fedDevice
	key *recordingKeyer
	clk *testClock
	log *syncBuffer
}

func newFedRadio(t *testing.T) *fedRadio {
	t.Helper()
	return newFedRadioWith(t, newFedDevice(), fsk.New())
}

func newFedRadioWith(t *testing.T, dev *fedDevice, modem phy.Modem) *fedRadio {
	t.Helper()
	f := &fedRadio{t: t, dev: dev, key: &recordingKeyer{}, clk: newTestClock(), log: &syncBuffer{}}
	cfg := DefaultConfig()
	cfg.SlotTime = 2 * time.Millisecond
	cfg.Persistence = 1.0
	cfg.TXDelay, cfg.TXTail = 0, 0
	f.r = New(cfg, f.dev, f.key, modem, nil)
	f.r.now = f.clk.now
	f.r.giveUp = 40 * time.Millisecond
	f.r.stallTick = time.Millisecond
	f.r.SetLogger(slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := f.r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

// feed delivers n chunks of 100 ms at the given amplitude, a chunk period
// apart on the radio's clock, and returns once the capture loop has judged
// the last and gone back to wait for the device.
func (f *fedRadio) feed(n, amp int) {
	f.t.Helper()
	for i := 0; i < n; i++ {
		c := make([]int16, fsk.SampleRate/10)
		for j := range c {
			c[j] = int16((j%7 - 3) * amp)
		}
		f.clk.advance(100 * time.Millisecond)
		f.dev.chunks <- c
		// The loop notes when it began waiting for the next chunk, on the
		// clock just moved: until that note carries the new time, the chunk
		// is still in hand.
		at := f.clk.now()
		waitFor(f.t, "the capture loop to finish a chunk", func() bool {
			f.r.mu.Lock()
			defer f.r.mu.Unlock()
			return f.r.waitingSince.Equal(at)
		})
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Microsecond)
	}
}

const (
	quietAmp = 10
	loudAmp  = 3000
	// settleChunks is afterKeyupSettle in the chunks feed delivers.
	settleChunks = int(afterKeyupSettle / (100 * time.Millisecond))
)

// A capture device that stops delivering without closing its stream left the
// last busy reading standing, and "clear" then read clear for as long as the
// stall lasted: the station keyed on a channel it was no longer listening to.
// Shown by the security review of 2026-12-28 (M-4) with forty quiet chunks
// and two seconds of nothing: Busy() false, Send keyed.
func TestCarrierSenseReadsBusyOnceItsReadingIsOld(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	if f.r.Busy() {
		t.Fatal("a quiet channel, heard for four seconds, reads busy")
	}

	// The reading is trusted for its own chunk and busyReadingSlack more.
	f.clk.advance(100*time.Millisecond + busyReadingSlack)
	if f.r.Busy() {
		t.Fatalf("a reading %s old reads busy; it is trusted that long",
			100*time.Millisecond+busyReadingSlack)
	}
	f.clk.advance(time.Millisecond)
	if busy, deaf := f.r.carrierSense(); !busy || !deaf {
		t.Fatalf("a reading past its age: busy=%v deaf=%v, want busy because deaf", busy, deaf)
	}

	// Two seconds with no audio, as the review ran it.
	f.clk.advance(2 * time.Second)
	err := f.r.Send(context.Background(), []byte("keyed on a channel nobody is listening to"))
	if err == nil || !strings.Contains(err.Error(), "no current reading of the channel") {
		t.Fatalf("a send with the capture stalled returned %v; want the refusal that says "+
			"the station cannot hear", err)
	}
	if strings.Contains(err.Error(), "channel busy") {
		t.Errorf("the refusal blames the channel: %v", err)
	}
	if k, p := f.key.keys.Load(), f.dev.plays.Load(); k != 0 || p != 0 {
		t.Fatalf("the transmitter was keyed %d times and %d transmissions played with the "+
			"capture stalled; want none", k, p)
	}

	// Audio back: the next chunk judged is a reading again.
	f.feed(1, quietAmp)
	if err := f.r.Send(context.Background(), []byte("heard the channel first")); err != nil {
		t.Fatalf("a send after the capture came back: %v", err)
	}
	if k := f.key.keys.Load(); k != 1 {
		t.Fatalf("keyed %d times after the capture came back, want 1", k)
	}
}

// A second transmission asked for straight after the station's own was judged
// on the reading from before the first: chunks captured while keyed are not
// judged, so nothing had been heard since. A station that came up during the
// first keyup was keyed over (security review 2026-12-28, L-13).
func TestASecondKeyupWaitsForAReadingTakenAfterTheFirst(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	if f.r.Busy() {
		t.Fatal("a quiet channel reads busy")
	}
	if err := f.r.Send(context.Background(), []byte("one")); err != nil {
		t.Fatal(err)
	}

	// Nothing has been heard since the unkey, whatever the clock says.
	if busy, deaf := f.r.carrierSense(); !busy || !deaf {
		t.Fatalf("straight after our own keyup: busy=%v deaf=%v, want busy for want of a reading", busy, deaf)
	}
	if err := f.r.Send(context.Background(), []byte("two")); err == nil {
		t.Fatal("a second send keyed on the reading from before the first")
	}
	if k := f.key.keys.Load(); k != 1 {
		t.Fatalf("keyed %d times, want only the first", k)
	}

	// The other station came up while we were keyed and is still there.
	f.feed(settleChunks, loudAmp)
	if busy, deaf := f.r.carrierSense(); !busy || deaf {
		t.Fatalf("with another station on the channel: busy=%v deaf=%v, want busy on a reading", busy, deaf)
	}
	if err := f.r.Send(context.Background(), []byte("two")); err == nil ||
		!strings.Contains(err.Error(), "channel busy") {
		t.Fatalf("a send over the other station returned %v, want channel busy", err)
	}

	// It stops, and once the level has fallen back the transmission goes.
	// The receiver's level is smoothed, so that is a few readings.
	for n := 0; f.r.Busy(); n++ {
		if n == 50 {
			t.Fatal("the channel never read clear again after the other station stopped")
		}
		f.feed(1, quietAmp)
	}
	if err := f.r.Send(context.Background(), []byte("two")); err != nil {
		t.Fatalf("a send on the channel once it cleared: %v", err)
	}
	if k := f.key.keys.Load(); k != 2 {
		t.Fatalf("keyed %d times in all, want 2", k)
	}
}

// Audio captured while this station is keyed is not a reading of the channel
// either: it is skipped, as it always was, and must not renew the reading.
func TestAudioCapturedWhileKeyedIsNotAReading(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	fed := make(chan struct{})
	f.dev.playing = func() {
		// From inside Play, so the radio is keyed. The capture loop takes
		// the chunk at once and skips it.
		f.dev.playing = nil
		f.clk.advance(100 * time.Millisecond)
		f.dev.chunks <- make([]int16, fsk.SampleRate/10)
		close(fed)
	}
	if err := f.r.Send(context.Background(), []byte("one")); err != nil {
		t.Fatal(err)
	}
	<-fed
	if busy, deaf := f.r.carrierSense(); !busy || !deaf {
		t.Fatalf("after a keyup during which a chunk arrived: busy=%v deaf=%v, want no reading", busy, deaf)
	}
}

// A station whose capture has stalled is deaf and does not transmit; left at
// that it would look like a station on a quiet channel. The operator is told
// once per stall, and once when the audio is back.
func TestTheOperatorIsToldOnceWhenTheCaptureStops(t *testing.T) {
	f := newFedRadio(t)
	f.feed(30, quietAmp)
	said := func(what string) int { return strings.Count(f.log.String(), what) }
	const stopped, back = "has stopped delivering audio", "delivering audio again"

	// looked waits until the watcher has looked at the capture twice more:
	// once could have begun before the clock was last moved.
	looked := func() {
		t.Helper()
		from := f.r.stallLooks.Load()
		waitFor(t, "the watcher to have looked", func() bool { return f.r.stallLooks.Load() >= from+2 })
	}

	// Under the deadline nothing is said.
	f.clk.advance(captureDeadline)
	looked()
	if n := said(stopped); n != 0 {
		t.Fatalf("told of a stall %d times at exactly the deadline, want none:\n%s", n, f.log.String())
	}

	f.clk.advance(time.Second)
	waitFor(t, "the operator to be told the capture stopped", func() bool { return said(stopped) == 1 })
	f.clk.advance(time.Minute)
	looked()
	if n := said(stopped); n != 1 {
		t.Fatalf("told of one stall %d times:\n%s", n, f.log.String())
	}
	if !strings.Contains(f.log.String(), "will not transmit") {
		t.Errorf("the line does not say the station will not transmit:\n%s", f.log.String())
	}

	f.feed(1, quietAmp)
	waitFor(t, "the operator to be told the audio is back", func() bool { return said(back) == 1 })

	f.clk.advance(captureDeadline + time.Second)
	waitFor(t, "a second stall to be told", func() bool { return said(stopped) == 2 })

	// A stall that lasts is not waited out for ever: at captureGiveUp the
	// radio says the device is gone, once, for whoever runs the station to
	// stop it. Not a moment before.
	select {
	case <-f.r.CaptureStalled():
		t.Fatal("the capture was given up while it was only stalled")
	default:
	}
	f.clk.advance(captureGiveUp)
	select {
	case <-f.r.CaptureStalled():
	case <-time.After(10 * time.Second):
		t.Fatal("a capture silent for longer than captureGiveUp was never given up")
	}
	if n := said("is taken to be gone"); n != 1 {
		t.Errorf("giving the capture up was said %d times, want once:\n%s", n, f.log.String())
	}
}

// The stamp on a reading is never ahead of the latch it dates. After this
// station's own keyup the latch is still the one from before it; stamped
// first, that old "clear" stood for a moment with a fresh date on it, and a
// transmission waiting for exactly that keyed over the station the chunk had
// just heard.
//
// The host is told of the edge as the latch is written, so what carrier sense
// says there is what it says in that moment.
func TestARisingEdgeIsInTheLatchBeforeItsReadingIsDated(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	if err := f.r.Send(context.Background(), []byte("one")); err != nil {
		t.Fatal(err)
	}
	type sense struct{ on, busy, deaf bool }
	var mu sync.Mutex
	var seen []sense
	f.r.SetBusyHandler(func(on bool) {
		busy, deaf := f.r.carrierSense()
		mu.Lock()
		seen = append(seen, sense{on, busy, deaf})
		mu.Unlock()
	})
	// Quiet until the chunk whose reading is the first to count again.
	f.feed(settleChunks-1, quietAmp)
	f.feed(1, loudAmp)
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !seen[0].on {
		t.Fatalf("the other station's keyup gave the edges %+v, want one, rising", seen)
	}
	if !seen[0].busy || !seen[0].deaf {
		t.Fatalf("at the edge carrier sense says %+v: the reading was dated before the latch was written", seen[0])
	}
	if busy, deaf := f.r.carrierSense(); !busy || deaf {
		t.Fatalf("after the chunk: busy=%v deaf=%v, want busy on a reading", busy, deaf)
	}
}

// A capture that never delivered anything is given up as one that stopped is.
// The null device is not, since it hears nothing by design, and for the same
// reason does not transmit, even with a fixed threshold that needs no floor.
func TestACaptureThatNeverStartedIsGivenUp(t *testing.T) {
	f := newFedRadio(t)
	waitFor(t, "the capture loop to be waiting for its first chunk", func() bool {
		f.r.mu.Lock()
		defer f.r.mu.Unlock()
		return !f.r.waitingSince.IsZero()
	})
	f.clk.advance(captureGiveUp)
	from := f.r.stallLooks.Load()
	waitFor(t, "the watcher to have looked", func() bool { return f.r.stallLooks.Load() >= from+2 })
	select {
	case <-f.r.CaptureStalled():
		t.Fatal("given up at exactly the limit, want only past it")
	default:
	}
	f.clk.advance(time.Second)
	select {
	case <-f.r.CaptureStalled():
	case <-time.After(10 * time.Second):
		t.Fatal("a capture that never delivered a chunk was never given up")
	}
	null, err := audio.Open(audio.Config{Backend: "null"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.05
	key := &recordingKeyer{}
	r := New(cfg, null, key, fsk.New(), nil)
	clk := newTestClock()
	r.now, r.stallTick, r.giveUp = clk.now, time.Millisecond, 40*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the null device's capture loop to be waiting", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return !r.waitingSince.IsZero()
	})
	clk.advance(2 * captureGiveUp)
	// The send waits out forty of the watcher's ticks, were there a watcher.
	if err := r.Send(ctx, []byte("on a channel nobody hears")); err == nil || key.keys.Load() != 0 {
		t.Errorf("a station on the null device sent: err=%v, keyed %d times", err, key.keys.Load())
	}
	if n := r.stallLooks.Load(); n != 0 {
		t.Errorf("the null device's capture was looked at %d times for a stall", n)
	}
}
