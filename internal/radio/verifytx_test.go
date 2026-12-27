package radio

import (
	"context"
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"sync/atomic"

	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"

	"github.com/joltcan/sterna/phy"
)

// A station that is not getting on the air should say so.
//
// This is the gap that cost the bench three days. A radio that does not key
// leaves sterna reporting an entirely ordinary transmission — "transmitting
// frames=1 bytes=23 airtime=508ms", no warning — while no RF is produced at
// all, the peer says nothing, and the ARQ blames the link and walks its mode
// ladder down. Measured 2026-08-17 against a captured recording of the far
// end: through the whole keyup the channel sat within 1.4 dB of its idle
// noise floor, which is what an unkeyed radio sounds like and nothing else
// does.
//
// The check is advisory by design. Interfaces differ in what they do to the
// capture side while keyed, so it cannot prove a transmission happened; what
// it can do is notice the one case that is otherwise completely silent.
func TestAStationThatNeverGetsOnTheAirSaysSo(t *testing.T) {
	const floor = 0.002 // an ordinary learned noise floor

	for _, c := range []struct {
		name  string
		heard float64
		warn  bool
	}{
		{"a transmission leaking back loudly is healthy", floor * 100, false},
		{"a carrier quieting our own receiver is healthy", floor / 10, false},
		{"the channel sounding exactly as idle is not", floor, true},
		{"and nor is it within 3 dB of idle", floor * 1.3, true},
		{"just over 3 dB above idle is allowed", floor * 1.6, false},
		{"just over 3 dB below idle is allowed", floor / 1.6, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, log := radioWithFloor(t, floor)
			for i := 0; i < silentKeyupsBeforeWarning; i++ {
				heardDuring(r, c.heard)
				r.verifyTransmission(time.Second)
			}
			got := strings.Contains(log.String(), "may not be getting on the air")
			if got != c.warn {
				t.Errorf("heard %.5f against a floor of %.5f (%.1f dB): warned=%v, want %v\n%s",
					c.heard, floor, 20*math.Log10(c.heard/floor), got, c.warn, log.String())
			}
		})
	}
}

// One quiet keyup is a coincidence. A station on a quiet bench must not be
// told its radio is broken the first time a level lands near the floor.
func TestOneSilentKeyupIsNotAnAccusation(t *testing.T) {
	const floor = 0.002
	r, log := radioWithFloor(t, floor)

	for i := 0; i < silentKeyupsBeforeWarning-1; i++ {
		heardDuring(r, floor)
		r.verifyTransmission(time.Second)
	}
	if strings.Contains(log.String(), "may not be getting on the air") {
		t.Fatalf("warned after %d keyups, before the run was long enough:\n%s",
			silentKeyupsBeforeWarning-1, log.String())
	}

	// A healthy transmission in the middle clears the run, so an intermittent
	// fault does not accumulate into a warning over an hour of good working.
	heardDuring(r, floor*100)
	r.verifyTransmission(time.Second)
	for i := 0; i < silentKeyupsBeforeWarning-1; i++ {
		heardDuring(r, floor)
		r.verifyTransmission(time.Second)
	}
	if strings.Contains(log.String(), "may not be getting on the air") {
		t.Errorf("a healthy transmission did not clear the run:\n%s", log.String())
	}
}

// With no idle average there is nothing to compare against, and a station
// that has just started must not accuse its own hardware.
func TestNoWarningBeforeTheIdleLevelIsKnown(t *testing.T) {
	r, log := radioWithFloor(t, 0)
	for i := 0; i < 3*silentKeyupsBeforeWarning; i++ {
		heardDuring(r, 0.002)
		r.verifyTransmission(time.Second)
	}
	if log.String() != "" {
		t.Errorf("warned with no idle average learned yet:\n%s", log.String())
	}
}

// radioWithFloor builds the minimum a verifyTransmission test needs: a logger
// it can read and a squelch holding a chosen floor. Passing zero leaves the
// floor unlearned. It leaves captureBacklog at zero, so the duration the
// tests pass to verifyTransmission never reaches the gate: these tests
// exercise the level comparison, and the gate is tested on its own below.
// heardDuring stands in for a keyup that heard a given mean level.
func heardDuring(r *Radio, level float64) {
	r.mu.Lock()
	r.ownSum, r.ownN = level, 1
	r.mu.Unlock()
}

func radioWithFloor(t *testing.T, floor float64) (*Radio, *syncBuffer) {
	t.Helper()
	buf := &syncBuffer{}
	r := &Radio{
		log: slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn})),
		sq:  newSquelch(),
	}
	if floor > 0 {
		r.sq.mu.Lock()
		r.sq.floor, r.sq.threshold, r.sq.ready = floor, floor*2, true
		r.sq.mu.Unlock()
		r.idleMean = floor // the idle average the keyup is compared against
	}
	return r, buf
}

// idleDevice delivers a constant hiss whatever the radio is doing: exactly
// what a station hears when its own transmitter never keys, because the
// channel simply carries on sounding like an idle channel.
type idleDevice struct{ level int16 }

func (d idleDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		rng := rand.New(rand.NewSource(1))
		for {
			buf := make([]int16, 480)
			for i := range buf {
				buf[i] = int16(rng.NormFloat64() * float64(d.level))
			}
			select {
			case <-ctx.Done():
				return
			case ch <- buf:
			}
		}
	}()
	return ch, nil
}
func (idleDevice) Play([]int16) error { return nil }
func (idleDevice) Close() error       { return nil }
func (idleDevice) String() string     { return "idle" }

// levelRx reports the level the real receiver would: the chunk's peak,
// normalised. deafRx returns a constant 0.001, which makes the squelch learn
// an artificial floor and leaves the comparison meaningless — the same
// unit mismatch this check is guarding against on the air.
type levelRx struct{ lvl atomic.Uint64 }

func (r *levelRx) Process(chunk []int16) [][]byte {
	var pk float64
	for _, s := range chunk {
		if a := math.Abs(float64(s)); a > pk {
			pk = a
		}
	}
	r.lvl.Store(math.Float64bits(pk / 32768))
	return nil
}
func (r *levelRx) Level() float64 { return math.Float64frombits(r.lvl.Load()) }
func (r *levelRx) Reset()         {}

// levelModem is namedModem with a receiver that reports the level a real one
// would. namedModem's is hardwired to a constant 0.001, which makes the idle
// average meaningless and the comparison vacuous.
type levelModem struct{ rx *levelRx }

func (m *levelModem) Name() string                     { return "sterna-ofdm/QPSK-1/2" }
func (m *levelModem) SampleRate() int                  { return 48000 }
func (m *levelModem) MaxPayload() int                  { return 128 }
func (m *levelModem) Modulate([]byte) ([]int16, error) { return make([]int16, 4800), nil }
func (m *levelModem) FrameDuration(int) time.Duration  { return 100 * time.Millisecond }
func (m *levelModem) NewReceiver() phy.Receiver        { return m.rx }

// The wiring, end to end, through a real transmit.
//
// The unit tests above set the measured level directly, so they pass whether
// or not the capture loop ever records it — and a mutation removing that one
// line from the loop left them all green. This drives actual transmissions on
// a radio whose capture never changes, which is the signature of a
// transmitter that is not keying, and requires the warning to come out.
func TestTheWarningSurvivesTheWiring(t *testing.T) {
	log := &syncBuffer{}
	m := &levelModem{rx: &levelRx{}}
	cfg := DefaultConfig()
	// Long enough that capture chunks actually land inside the keyup. A real
	// transmission is hundreds of milliseconds against 100 ms chunks; the fake
	// device's Play returns instantly, so TXDelay is what holds the window
	// open here.
	cfg.TXDelay = 120 * time.Millisecond
	cfg.TXTail = 10 * time.Millisecond
	// No BusyThreshold override: that replaces the measured squelch, and the
	// hiss sits well under the learned threshold anyway, so carrier sense
	// passes on its own.
	r := New(cfg, idleDevice{level: 300}, &recordingKeyer{}, m, nil)
	// This device makes chunks on the way out: nothing delivered during a
	// keyup was captured before it, so the gate does not apply. New sets
	// captureBacklog to the deepest any backend can reach, which would call
	// these 230 ms keyups inconclusive and the warning would never fire.
	r.mu.Lock()
	r.captureBacklog = 0
	r.mu.Unlock()
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Let the squelch learn a floor from the hiss before transmitting; with no
	// floor there is nothing to compare against and the check stays quiet.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := r.Squelch(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the squelch never learned a floor from the hiss")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for i := 0; i < silentKeyupsBeforeWarning; i++ {
		if err := r.Send(ctx, []byte("does this reach the air?")); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if !strings.Contains(log.String(), "may not be getting on the air") {
		t.Errorf("three transmissions left the channel sounding idle and nothing "+
			"was said about it; the capture loop is not recording what it hears "+
			"while keyed:\n%s", log.String())
	}
}

// A keyup shorter than the capture's backlog is inconclusive, and must not
// be counted.
//
// This is the false-accusation direction of the check. A healthy station
// whose keyups fit inside the backlog would otherwise read "the channel
// sounds exactly as idle" — because it does: the pipeline is still
// delivering audio captured before the keydown — and a few such keyups
// would tell a working rig its radio may not be getting on the air. The
// gate must not mute the check while it is there: the same station with a
// capture path that has no depth at all must warn on exactly the same
// keyups.
func TestAKeyupShorterThanTheBacklogIsInconclusive(t *testing.T) {
	log := &syncBuffer{}
	m := &levelModem{rx: &levelRx{}}
	cfg := DefaultConfig()
	// 100 ms of frame, 120 ms of TXDelay, 10 ms of TXTail: a 230 ms keyup,
	// inside every reachable backlog.
	cfg.TXDelay = 120 * time.Millisecond
	cfg.TXTail = 10 * time.Millisecond
	r := New(cfg, idleDevice{level: 300}, &recordingKeyer{}, m, nil)
	// New must gate on the worst case the echoWindowSeconds arithmetic
	// reaches, not on anything friendlier to a short keyup.
	if want := echoWindowSeconds * time.Second; r.captureBacklog != want {
		t.Fatalf("New gates on a %v keyup, want the deepest reachable backlog %v",
			r.captureBacklog, want)
	}
	r.SetLogger(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := r.Squelch(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the squelch never learned a floor from the hiss")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Short keyups inside the backlog: none is conclusive, so a full run of
	// them must not raise the warning.
	for i := 0; i < silentKeyupsBeforeWarning; i++ {
		if err := r.Send(ctx, []byte("shorter than the backlog")); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if strings.Contains(log.String(), "may not be getting on the air") {
		t.Fatalf("short keyups were counted as silent, though the capture backlog "+
			"was still draining at the end of each keyup:\n%s", log.String())
	}

	// The same station, the same keyup, with a capture path that knows it has
	// no depth (this device makes chunks on the way out). The very same
	// keyups are conclusive now, and the same run must warn: the gate
	// decides, it does not silence.
	r.mu.Lock()
	r.captureBacklog = 0
	r.mu.Unlock()
	for i := 0; i < silentKeyupsBeforeWarning; i++ {
		if err := r.Send(ctx, []byte("the same, now conclusive")); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if !strings.Contains(log.String(), "may not be getting on the air") {
		t.Errorf("the same short keyups, with the backlog out of the way, should "+
			"have warned:\n%s", log.String())
	}
}

// depthDevice is an audio device that says how much captured audio its own
// pipeline can hold, as the ALSA, CoreAudio and winmm backends do, or that it
// does not know yet, as ALSA does before its stream is open.
type depthDevice struct {
	idleDevice
	depth time.Duration
	known bool
}

func (d depthDevice) CaptureBacklog() (time.Duration, bool) { return d.depth, d.known }

// The gate is the device's own depth where the device knows it.
//
// internal/audio has reported its depth since 23ce2d7 and nothing read it:
// every station gated on the three-second worst case, so a transmission of
// two seconds on ALSA, whose pipeline cannot hold more than 1.7 s, was thrown
// away as inconclusive, and one of 3.5 s through a recorder on CoreAudio,
// which can hold 3.8 s, was judged although it may have been measured on
// audio from before the keydown.
//
// The depths are the ceilings internal/audio's own report gives at the
// default 100 ms chunk (open-task pass 2026-12-27, T116): ALSA and winmm
// 1.7 s, CoreAudio 2.9 s, and the recorder 0.9 s on top of whichever it
// wraps. They are inputs here, not measurements made by this test.
func TestTheGateIsTheDevicesOwnDepth(t *testing.T) {
	fallback := echoWindowSeconds * time.Second
	for _, tc := range []struct {
		name string
		dev  audio.Device
		gate time.Duration
	}{
		{"a device that cannot say (arecord, sox, a file)", idleDevice{}, fallback},
		{"a device that does not know yet", depthDevice{depth: 1700 * time.Millisecond}, fallback},
		{"ALSA or winmm", depthDevice{depth: 1700 * time.Millisecond, known: true}, 1700 * time.Millisecond},
		{"CoreAudio", depthDevice{depth: 2900 * time.Millisecond, known: true}, 2900 * time.Millisecond},
		{"CoreAudio behind the recorder", depthDevice{depth: 3800 * time.Millisecond, known: true}, 3800 * time.Millisecond},
		{"a device with no depth at all", depthDevice{known: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One short of the depth: every keyup may have been measured on
			// audio from before it, so a whole run of silent ones says
			// nothing.
			if tc.gate > 0 {
				r, log := radioWithFloor(t, 0.01)
				r.dev, r.captureBacklog = tc.dev, fallback
				for i := 0; i < 2*silentKeyupsBeforeWarning; i++ {
					heardDuring(r, 0.01)
					r.verifyTransmission(tc.gate - time.Millisecond)
				}
				if strings.Contains(log.String(), "may not be getting on the air") {
					t.Errorf("keyups of %v were judged on a pipeline that holds %v:\n%s",
						tc.gate-time.Millisecond, tc.gate, log.String())
				}
				r.mu.Lock()
				run := r.silentKeyups
				r.mu.Unlock()
				if run != 0 {
					t.Errorf("inconclusive keyups grew the silent run to %d; they must leave it alone", run)
				}
			}
			// As long as the depth: the pipeline has drained what it held at
			// the keydown, so the same silence is evidence and the run warns.
			r, log := radioWithFloor(t, 0.01)
			r.dev, r.captureBacklog = tc.dev, fallback
			for i := 0; i < silentKeyupsBeforeWarning; i++ {
				heardDuring(r, 0.01)
				r.verifyTransmission(tc.gate)
			}
			if !strings.Contains(log.String(), "may not be getting on the air") {
				t.Errorf("%d silent keyups of %v, as long as the pipeline is deep, raised no warning:\n%s",
					silentKeyupsBeforeWarning, tc.gate, log.String())
			}
		})
	}
}
