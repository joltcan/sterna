package radio

import (
	"context"
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/hum"
	"github.com/joltcan/sterna/phy/ofdm"
)

// humKeyUp is what an open-squelch receiver hears when the far station keys:
// a second of hiss, secs seconds of quieted carrier carrying a 50.01 Hz comb
// when comb is set, and a second of hiss.
func humKeyUp(rng *rand.Rand, secs float64, comb bool) []int16 {
	f0 := 0.0
	if comb {
		f0 = 50.01
	}
	return humKeyUpAt(rng, secs, f0)
}

// humKeyUpAt is humKeyUp with the comb at f0, or none for 0.
func humKeyUpAt(rng *rand.Rand, secs, f0 float64) []int16 {
	n := int(secs * audio.SampleRate)
	out := make([]int16, 0, n+2*audio.SampleRate)
	for i := 0; i < n+2*audio.SampleRate; i++ {
		v := rng.NormFloat64() * 2000
		if j := i - audio.SampleRate; j >= 0 && j < n {
			v = rng.NormFloat64() * 60
			if f0 > 0 {
				t := float64(j) / audio.SampleRate
				for k := 1; float64(k)*f0 < 3000; k++ {
					v += 15 * math.Sin(2*math.Pi*f0*float64(k)*t+float64(k))
				}
			}
		}
		out = append(out, int16(math.Round(v)))
	}
	return out
}

// humWatch drives watchHum directly, a chunk at a time, with the busy flag
// the squelch would give it, and returns what it logged. The channel is
// unbuffered, so every chunk handed over has been taken before the next is
// sent, and the last one is finished when the watcher stops.
type humWatch struct {
	r      *Radio
	ch     chan humChunk
	m      *hum.Meter
	cancel context.CancelFunc
	done   sync.WaitGroup
	log    syncBuffer
}

func newHumWatch() *humWatch {
	w := &humWatch{ch: make(chan humChunk), m: hum.New()}
	r := &Radio{}
	w.r = r
	r.SetLogger(slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelInfo})))
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.done.Add(1)
	go func() { defer w.done.Done(); r.watchHum(ctx, w.ch, w.m) }()
	return w
}

func (w *humWatch) feed(x []int16, busy bool) {
	for off := 0; off < len(x); off += 4800 {
		w.ch <- humChunk{samples: x[off:min(off+4800, len(x))], busy: busy}
	}
}

func (w *humWatch) stop() string {
	w.cancel()
	w.done.Wait()
	return w.log.String()
}

func silence(s float64) []int16 { return make([]int16, int(s*audio.SampleRate)) }

const (
	warnLine = "carries mains hum"
	goneLine = "no hum comb under the far carrier"
)

// A station says so when its received audio carries mains hum, and says the
// hum has gone only on evidence: a minute that held a far carrier and no comb.
// An idle channel is no evidence either way, because hum shows only under a
// carrier: judged on comb windows alone, a ground loop that never changed was
// reported gone, and warned of again, for every session separated by an idle
// minute. Here: two minutes of keyups with the comb warn once; four and a half
// idle minutes say nothing; the comb back again within half an hour of the
// warning is not warned of twice; and a minute of keyups without it says it
// has gone. Keyups without a comb say nothing at all.
func TestTheRadioReportsMainsHumOnEvidence(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	w := newHumWatch()
	session := func(n int, comb bool) {
		for i := 0; i < n; i++ {
			w.feed(humKeyUp(rng, 3, comb), true)
			w.feed(silence(7), false)
		}
	}
	session(10, true)           // two minutes of the comb
	w.feed(silence(270), false) // an idle channel
	// One more chunk: the watcher takes it only once it has finished with the
	// last, so the log is complete up to here.
	w.feed(silence(0.1), false)
	if out := w.log.String(); strings.Contains(out, goneLine) {
		t.Errorf("said the hum had gone after idle minutes that held no far carrier\n%s", out)
	}
	session(6, true)  // the comb again, under 30 min of audio on
	session(8, false) // the loop is fixed: keyups without it
	if held := w.m.Held(); held > hum.WindowsIn(humSpan+humCheckEvery) {
		t.Errorf("the meter holds %d scored windows after 7 minutes, want at most the last minute's %d",
			held, hum.WindowsIn(humSpan+humCheckEvery))
	}
	out := w.stop()
	if n := strings.Count(out, warnLine); n != 1 {
		t.Errorf("warned of the hum %d times, want 1\n%s", n, out)
	}
	if n := strings.Count(out, goneLine); n != 1 {
		t.Errorf("said the hum had gone %d times, want 1: once, after the keyups without it, "+
			"and not after the idle minutes\n%s", n, out)
	}
	if !strings.Contains(out, "grid_hz=50") {
		t.Errorf("the warning does not name the 50 Hz grid\n%s", out)
	}

	w = newHumWatch()
	for i := 0; i < 6; i++ {
		w.feed(humKeyUp(rng, 3, false), true)
		w.feed(silence(7), false)
	}
	if out := w.stop(); strings.Contains(out, "hum") {
		t.Errorf("a minute of keyups without a comb reported hum\n%s", out)
	}
}

// The comb a host reads with PATH stands on the same evidence as the log's
// warning and its answer, without the warning's throttle: from the minute that
// shows it, through idle minutes that cannot see it, until a minute of far
// carrier shows none. A generator's comb, on neither grid, is named as one in
// the warning and in what the host reads.
func TestTheRadioHoldsTheStandingCombForThePathReport(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	w := newHumWatch()
	settle := func() { w.feed(silence(0.1), false) } // the last chunk is done when this is taken
	session := func(n int, f0 float64) {
		for i := 0; i < n; i++ {
			w.feed(humKeyUpAt(rng, 3, f0), true)
			w.feed(silence(7), false)
		}
		settle()
	}
	if _, _, ok := w.r.Hum(); ok {
		t.Fatal("a comb stands before anything was heard")
	}
	session(6, 50.01)
	rep, at, ok := w.r.Hum()
	if !ok || rep.Grid != 50 || rep.OffGrid || math.Abs(rep.F0-50.01) > 0.03 || time.Since(at) > time.Minute {
		t.Fatalf("after a minute of keyups with a 50.01 Hz comb: %+v at %v, ok %v", rep, at, ok)
	}
	w.feed(silence(270), false)
	settle()
	if _, _, ok := w.r.Hum(); !ok {
		t.Error("idle minutes, which cannot see hum, cleared the standing comb")
	}
	session(8, 0)
	if rep, _, ok := w.r.Hum(); ok {
		t.Errorf("a minute of keyups without the comb left it standing: %+v", rep)
	}
	w.stop()

	// A fresh station, since the warning above holds the next one off for
	// humWarnAgain.
	w = newHumWatch()
	session(6, 61.84)
	if rep, _, ok := w.r.Hum(); !ok || !rep.OffGrid || rep.Grid != 60 || math.Abs(rep.F0-61.84) > 0.05 {
		t.Errorf("after a minute of keyups with a 61.84 Hz generator comb: %+v, ok %v", rep, ok)
	}
	out := w.stop()
	if !strings.Contains(out, "on neither mains grid") || !strings.Contains(out, "off_grid=true") {
		t.Errorf("the generator's comb was not named as one in the warning\n%s", out)
	}
}

// A comb that never goes away is mentioned again after humWarnAgain of audio,
// and not before: 32 minutes of keyups with it make exactly two warnings.
func TestTheRadioWarnsOfLastingHumEveryHalfHour(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	w := newHumWatch()
	for i := 0; i < 192; i++ { // 192 x 10 s
		w.feed(humKeyUp(rng, 1, true), true)
		w.feed(silence(7), false)
	}
	out := w.stop()
	if n := strings.Count(out, warnLine); n != 2 {
		t.Errorf("32 minutes of lasting hum warned %d times, want 2\n%s", n, out)
	}
	if strings.Contains(out, goneLine) {
		t.Errorf("lasting hum was reported gone\n%s", out)
	}
}

// Audio captured while we are keyed is not the path: a comb in our own keyed
// capture, followed by enough audio for a check, makes no warning.
func TestOurOwnKeyupsAreNotCountedAsHum(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	dev := &handDevice{ch: make(chan []int16)}
	var buf syncBuffer
	listener, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, dev, &recordingKeyer{}, listener, nil)
	r.SetLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); close(dev.ch); _ = r.Close() }()
	hand := func(x []int16) {
		for off := 0; off < len(x); off += 4800 {
			dev.ch <- x[off:min(off+4800, len(x))]
		}
	}
	keyed := func(on bool) {
		r.mu.Lock()
		r.transmitting = on
		r.mu.Unlock()
	}
	keyed(true)
	hand(humKeyUp(rng, 3, true))
	hand(silence(0.5)) // the comb's last chunk is through the tx check before we unkey
	keyed(false)
	hand(silence(12)) // enough audio for a check to run
	time.Sleep(200 * time.Millisecond)
	if out := buf.String(); strings.Contains(out, warnLine) {
		t.Errorf("a comb in our own keyed capture was reported as hum on the received audio\n%s", out)
	}
}

// The radio feeds the watcher from its capture loop: a comb under a far
// carrier, heard through a running Radio, reaches its log.
func TestARunningRadioReportsMainsHum(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	air := humKeyUp(rng, 3, true)

	var buf syncBuffer
	listener, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, playbackDevice{audio: air}, &recordingKeyer{}, listener, nil)
	r.SetLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The playback device follows the recording with silence, which is audio
	// to the watcher's clock, so its first check comes 10 s of audio in.
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(buf.String(), "carries mains hum") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	_ = r.Close()
	if out := buf.String(); !strings.Contains(out, "carries mains hum") {
		t.Fatalf("a running radio heard a 50 Hz comb under the far carrier and said nothing\nlog: %s", out)
	}
}
