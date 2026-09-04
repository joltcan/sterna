package link

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// Cable unit tests run at real time, so they use 10 ms chunks where the
// mechanism under test allows it and the full 100 ms ALSA chunk where tick
// granularity itself is what is being measured.

func newTestCable(t *testing.T, mut func(*Config)) *Cable {
	t.Helper()
	cfg := Config{ChunkSamples: 480, Seed: 42}
	if mut != nil {
		mut(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// dcBlock is a constant-level block: the one waveform whose exact placement
// and exact value survive a perfect wire, which is what makes sample-exact
// assertions possible at all.
func dcBlock(n int, v int16) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// floorBound is the largest sample the default -60 dBFS floor can produce:
// 0.001 * 32767 * lcgMaxDeviate, rounded up. Deterministic noise with a hard
// bound is what lets these tests assert exact ranges.
const floorBound = 114

func onsetAbove(buf []int16, thr int16) int {
	for i, v := range buf {
		if v > thr {
			return i
		}
	}
	return -1
}

func onsetBelow(buf []int16, thr int16) int {
	for i, v := range buf {
		if v < thr {
			return i
		}
	}
	return -1
}

// collect drains ch until done reports true. It refuses to return a
// truncated buffer: on deadline it fails with the cable's stats, because a
// partial capture is indistinguishable from loss — the xfer-link lesson.
func collect(t *testing.T, c *Cable, ch <-chan []int16, within time.Duration, done func([]int16) bool) []int16 {
	t.Helper()
	var buf []int16
	deadline := time.After(within)
	for {
		if done(buf) {
			return buf
		}
		select {
		case chunk, ok := <-ch:
			if !ok {
				t.Fatalf("capture closed after %d samples; stats %+v", len(buf), c.Stats())
			}
			buf = append(buf, chunk...)
		case <-deadline:
			t.Fatalf("timed out after %v with %d samples; stats %+v", within, len(buf), c.Stats())
		}
	}
}

// A channel-level clock knob would let the two directions disagree about
// which crystal is fast — a physically impossible bench — so New must refuse
// it loudly rather than run it.
func TestNewRejectsChannelClockPPM(t *testing.T) {
	for _, mut := range []func(*Config){
		func(c *Config) { c.AtoB.ClockPPM = 120 },
		func(c *Config) { c.BtoA.ClockPPM = -120 },
	} {
		cfg := Config{}
		mut(&cfg)
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "clocks live on stations") {
			t.Errorf("New accepted a channel ClockPPM; err = %v", err)
		}
	}
}

// A half-specified wander or a negative latency is a configuration mistake;
// a plausible number from a broken setup costs more than an error message.
func TestNewRejectsHalfSpecifiedEndpoints(t *testing.T) {
	if _, err := New(Config{A: EndpointSpec{Clock: ClockSpec{WanderPPM: 700}}}); err == nil {
		t.Error("New accepted WanderPPM without a WanderPeriod")
	}
	if _, err := New(Config{B: EndpointSpec{CaptureLatency: -time.Second}}); err == nil {
		t.Error("New accepted a negative CaptureLatency")
	}
	if _, err := New(Config{}); err != nil {
		t.Errorf("New rejected the zero config: %v", err)
	}
}

// Every played sample must come out the far end exactly once, at its exact
// level: the mixer neither drops, duplicates, nor invents audio. On a
// perfect wire the only difference between the play timeline and the far
// capture is the bounded endpoint floor.
func TestMixerConservesPlayedSamples(t *testing.T) {
	c := newTestCable(t, nil)
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	const blockLen = 1200
	if err := c.A().Play(dcBlock(blockLen, 16000)); err != nil {
		t.Fatal(err)
	}

	buf := collect(t, c, capB, 5*time.Second, func(buf []int16) bool {
		p := onsetAbove(buf, 8000)
		return p >= 0 && len(buf) >= p+blockLen+960
	})

	st := c.Stats()
	if st.Overruns != [2]int{} {
		t.Fatalf("overruns %v; refusing to judge conservation over a lossy capture", st.Overruns)
	}
	if st.Plays[EndA] != 1 || st.TxSamples[EndA] != blockLen {
		t.Fatalf("stats %+v, want 1 play of %d samples", st, blockLen)
	}

	p := onsetAbove(buf, 8000)
	loud := 0
	for _, v := range buf {
		if v > 8000 {
			loud++
		}
	}
	if loud != blockLen {
		t.Errorf("%d loud samples delivered, want exactly %d", loud, blockLen)
	}
	for i, v := range buf {
		inBlock := i >= p && i < p+blockLen
		if inBlock && (v < 16000-floorBound || v > 16000+floorBound) {
			t.Fatalf("sample %d inside the block is %d, want 16000 within the floor bound", i, v)
		}
		if !inBlock && (v > floorBound || v < -floorBound) {
			t.Fatalf("sample %d outside the block is %d, want only the floor", i, v)
		}
	}
}

// Play must block for the airtime of the samples — radio's whole PTT
// teardown leans on that contract — and not a tick longer: quantising Play
// to the 100 ms mixer grid would skew every turnaround measurement built on
// top of it.
func TestPlayBlocksForTheAirtime(t *testing.T) {
	c := newTestCable(t, func(cfg *Config) { cfg.ChunkSamples = 4800 })
	c.Start(testCtx(t))
	time.Sleep(250 * time.Millisecond)

	const n = 24000 // 500 ms
	w := time.Now()
	if err := c.A().Play(dcBlock(n, 1000)); err != nil {
		t.Fatal(err)
	}
	dur := time.Since(w)
	want := 500 * time.Millisecond
	if dur < want-20*time.Millisecond || dur > want+20*time.Millisecond {
		t.Errorf("Play of %d samples blocked %v, want %v +-20ms", n, dur, want)
	}
}

// Playout start is sample-exact, not tick-quantised, and sequential plays
// queue back-to-back with no gap: turnaround tests need placement far better
// than the 100 ms chunk.
func TestPlayoutStartIsSampleExact(t *testing.T) {
	c := newTestCable(t, func(cfg *Config) { cfg.ChunkSamples = 4800 })
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tStart := time.Now()
	c.Start(ctx)
	time.Sleep(137 * time.Millisecond) // deliberately mid-tick

	const blockLen = 2400
	started := make(chan time.Time, 1)
	errc := make(chan error, 1)
	go func() {
		started <- time.Now()
		errc <- c.A().Play(dcBlock(blockLen, 16000))
	}()
	time.Sleep(10 * time.Millisecond) // second Play lands while the first is playing
	if err := c.A().Play(dcBlock(blockLen, -16000)); err != nil {
		t.Fatal(err)
	}
	w := <-started
	if err := <-errc; err != nil {
		t.Fatal(err)
	}

	buf := collect(t, c, capB, 5*time.Second, func(buf []int16) bool {
		p := onsetBelow(buf, -8000)
		return p >= 0 && len(buf) >= p+blockLen
	})
	if ov := c.Stats().Overruns; ov != [2]int{} {
		t.Fatalf("overruns %v; positions in a lossy stream mean nothing", ov)
	}

	p1 := onsetAbove(buf, 8000)
	p2 := onsetBelow(buf, -8000)
	if p1 < 0 || p2 < 0 {
		t.Fatalf("onsets not found (p1=%d p2=%d)", p1, p2)
	}
	// Back-to-back queueing is exact by construction, so the second block
	// must begin exactly one block after the first — to the sample.
	if p2-p1 != blockLen {
		t.Errorf("queued play starts %d samples after the first, want exactly %d", p2-p1, blockLen)
	}
	// The first start is placed from the wall clock, sub-tick: the mixer
	// playhead leads the wall by one chunk, so the expected position is
	// wall-elapsed plus one chunk. 20 ms of margin is a fifth of a tick —
	// tight enough to prove the start is not tick-quantised.
	predicted := int(w.Sub(tStart).Seconds()*audio.SampleRate) + 4800
	if diff := p1 - predicted; diff < -960 || diff > 960 {
		t.Errorf("first onset at sample %d, predicted %d (off by %d samples, %v)",
			p1, predicted, diff, sampleDuration(int64(diff)))
	}
}

// CaptureLatency must place delivery behind recording by the configured
// latency (within one chunk of quantisation): audio recorded during a Play
// arrives after that Play returned. This is failure class 1's mechanism —
// TX-era audio delivered post-unkey into a freshly reset demodulator.
func TestCaptureLatencyPlacesDeliveryBehindRecording(t *testing.T) {
	const lat = 400 * time.Millisecond
	c := newTestCable(t, func(cfg *Config) {
		cfg.ChunkSamples = 4800
		cfg.B.CaptureLatency = lat
	})
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var buf []int16
	var starts []int
	var stamps []time.Time
	go func() {
		for chunk := range capB {
			now := time.Now()
			mu.Lock()
			starts = append(starts, len(buf))
			stamps = append(stamps, now)
			buf = append(buf, chunk...)
			mu.Unlock()
		}
	}()

	tStart := time.Now()
	c.Start(ctx)
	time.Sleep(230 * time.Millisecond)
	if err := c.A().Play(dcBlock(11520, 16000)); err != nil { // 240 ms
		t.Fatal(err)
	}
	returned := time.Now()

	var p int
	var arrived time.Time
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		p = onsetAbove(buf, 8000)
		if p >= 0 {
			for i, s := range starts {
				if p >= s && p < s+4800 {
					arrived = stamps[i]
				}
			}
		}
		mu.Unlock()
		if p >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("onset never delivered; stats %+v", c.Stats())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ov := c.Stats().Overruns; ov != [2]int{} {
		t.Fatalf("overruns %v; a lossy stream cannot place a latency window", ov)
	}

	// Content is not shifted — the onset sits at its recorded position —
	// only its arrival is. Delivery is tick-quantised, so the window is
	// (lat - chunk, lat] plus scheduling margin.
	offset := arrived.Sub(tStart) - sampleDuration(int64(p))
	if offset < lat-100*time.Millisecond-40*time.Millisecond || offset > lat+40*time.Millisecond {
		t.Errorf("onset recorded at +%v was delivered %v later, want within (%v, %v]",
			sampleDuration(int64(p)), offset, lat-100*time.Millisecond, lat)
	}
	if !arrived.After(returned) {
		t.Errorf("audio recorded during Play arrived at %v, before Play returned at %v — "+
			"the post-unkey delivery mechanism is missing",
			arrived.Sub(tStart), returned.Sub(tStart))
	}
}

// Colliding audio plus TX leak must saturate like an ADC: a hard, exact
// clamp at full scale, never a wraparound. Real converters clip; integer
// overflow would manufacture broadband noise that does not exist.
func TestSaturatingMixClampsLikeAConverter(t *testing.T) {
	c := newTestCable(t, func(cfg *Config) { cfg.B.TXLeak = 1.0 })
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	const n = 4800
	errc := make(chan error, 1)
	go func() { errc <- c.A().Play(dcBlock(n, 30000)) }()
	if err := c.B().Play(dcBlock(n, 30000)); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}

	buf := collect(t, c, capB, 5*time.Second, func(buf []int16) bool {
		run := 0
		for _, v := range buf {
			if v == 32767 {
				run++
				if run >= 1000 {
					return true
				}
			} else {
				run = 0
			}
		}
		return false
	})
	if ov := c.Stats().Overruns; ov != [2]int{} {
		t.Fatalf("overruns %v", ov)
	}
	for i, v := range buf {
		if v == -32768 {
			t.Fatalf("sample %d wrapped to -32768: the mix overflowed instead of clamping", i)
		}
	}
}

// A stalled consumer must cost counted, logged chunks — never a wedged
// mixer, never silence. And the stream must keep flowing once the consumer
// recovers, because a card does not stop for a slow program.
func TestOverrunsAreCountedNeverSilent(t *testing.T) {
	c := newTestCable(t, func(cfg *Config) { cfg.ChunkSamples = 960 })
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	time.Sleep(500 * time.Millisecond) // capture open, nobody reading
	st := c.Stats()
	if st.Overruns[EndB] < 5 {
		t.Fatalf("overruns %v after a 500ms stall, want at least 5 counted drops", st.Overruns)
	}
	if st.Overruns[EndA] != 0 {
		t.Errorf("end A counted %d overruns with no capture running; "+
			"an unread card must discard silently", st.Overruns[EndA])
	}

	// Recover: drain the ring, then fresh chunks must still arrive.
	drained := 0
	for {
		select {
		case <-capB:
			drained++
			continue
		default:
		}
		break
	}
	if drained == 0 {
		t.Error("ring held no chunks after the stall")
	}
	for i := 0; i < 2; i++ {
		select {
		case _, ok := <-capB:
			if !ok {
				t.Fatal("capture closed after an overrun; drops must not kill the stream")
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no delivery resumed after draining; stats %+v", c.Stats())
		}
	}
}

// Same config and seed, same delivered audio, to the sample — the property
// that lets a failing session run be re-run. A different seed must give a
// different floor, or the two ends of every cable would be correlated.
func TestDeliveredAudioIsDeterministicFromTheSeed(t *testing.T) {
	const want = 12000
	run := func(seed int64) []int16 {
		c := newTestCable(t, func(cfg *Config) { cfg.Seed = seed })
		// Cancelled before returning, not at test cleanup: a finished cable
		// left running drops chunks nobody reads and buries the log.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		capB, err := c.B().Capture(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c.Start(ctx)
		buf := collect(t, c, capB, 5*time.Second, func(buf []int16) bool {
			return len(buf) >= want
		})
		if ov := c.Stats().Overruns; ov != [2]int{} {
			t.Fatalf("overruns %v", ov)
		}
		return buf[:want]
	}

	a, b := run(7), run(7)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("same seed diverged at sample %d: %d vs %d", i, a[i], b[i])
		}
	}
	other := run(8)
	same := true
	for i := range a {
		if a[i] != other[i] {
			same = false
			break
		}
	}
	if same {
		t.Fatal("seeds 7 and 8 delivered identical audio")
	}
}

// An idle cable must deliver the endpoint floor, not digital silence:
// channel.Apply adds no noise to silence, and without this floor an idle
// cable teaches the squelch the clamp instead of a card.
func TestFloorNoiseIsAlwaysOn(t *testing.T) {
	c := newTestCable(t, nil)
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	buf := collect(t, c, capB, 5*time.Second, func(buf []int16) bool {
		return len(buf) >= 9600
	})
	var sumSq float64
	for _, v := range buf {
		if v > floorBound || v < -floorBound {
			t.Fatalf("floor sample %d beyond the deterministic bound %d", v, floorBound)
		}
		sumSq += float64(v) * float64(v)
	}
	rms := sumSq / float64(len(buf))
	// Default floor is 0.001 of full scale: RMS about 32.8 counts.
	if rms < 22*22 || rms > 46*46 {
		t.Errorf("idle floor RMS^2 = %.1f, want a -60 dBFS floor (about 33 counts RMS)", rms)
	}
}

// Closing one end is device death for that end alone: idempotent, Play
// waiters errored out, its capture stream closed by the mixer — while the
// other end keeps being served, exactly as with real backends.
func TestCloseKillsOneEndOnly(t *testing.T) {
	c := newTestCable(t, nil)
	ctx := testCtx(t)
	capA, err := c.A().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	errc := make(chan error, 1)
	go func() { errc <- c.A().Play(dcBlock(48000, 1000)) }() // a full second, mid-flight
	time.Sleep(150 * time.Millisecond)

	if err := c.A().Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Error("Play returned nil after its device was closed under it")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Play still blocked 2s after Close; waiters must be errored out")
	}
	if err := c.A().Play(dcBlock(10, 0)); err == nil {
		t.Error("Play succeeded on a closed end")
	}
	if err := c.A().Close(); err != nil {
		t.Errorf("second Close returned %v, want nil: Close is idempotent", err)
	}
	if _, err := c.A().Capture(ctx); err == nil {
		t.Error("Capture succeeded on a closed end")
	}
	if _, err := c.B().Capture(ctx); err == nil {
		t.Error("second Capture succeeded; the cable is one card per end, not two")
	}

	// A's stream must end — device death — within a couple of ticks.
	deadline := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, ok := <-capA:
			open = ok
		case <-deadline:
			t.Fatal("A's capture stream still open 2s after Close")
		}
	}

	// B must not notice: still delivering, still able to play.
	for i := 0; i < 3; i++ {
		select {
		case _, ok := <-capB:
			if !ok {
				t.Fatal("B's capture closed when A was closed")
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("B stopped receiving after A closed; stats %+v", c.Stats())
		}
	}
	if err := c.B().Play(dcBlock(480, 1000)); err != nil {
		t.Errorf("B.Play failed after A closed: %v", err)
	}
}

// The tap must decode what the receiving end was actually delivered — wire
// frames, levels, cable-time stamps — with no capture consumer at all, since
// it monitors the cable, not the consumer.
func TestTapDecodesWhatTheReceiverWasDelivered(t *testing.T) {
	c := newTestCable(t, func(cfg *Config) { cfg.ChunkSamples = 4800 })
	c.Start(testCtx(t))

	w, err := ofdm.NewWaveform("QPSK-3/4")
	if err != nil {
		t.Fatal(err)
	}
	frame := &wire.Frame{Type: wire.TypeData, Session: 0xC0FFEE, Seq: 7,
		Payload: []byte("the quick brown fox")}
	raw, err := frame.Encode()
	if err != nil {
		t.Fatal(err)
	}
	samples, err := w.Modulate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.A().Play(samples); err != nil {
		t.Fatal(err)
	}

	tap := c.Tap(AtoB)
	deadline := time.Now().Add(5 * time.Second)
	for tap.Count(wire.TypeData) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("tap never decoded the frame; MaxLevel %.3f, stats %+v",
				tap.MaxLevel(), c.Stats())
		}
		time.Sleep(50 * time.Millisecond)
	}

	frames := tap.Frames()
	if len(frames) != 1 {
		t.Fatalf("tap heard %d frames, want 1", len(frames))
	}
	got := frames[0]
	if got.Frame.Type != wire.TypeData || got.Frame.Session != 0xC0FFEE || got.Frame.Seq != 7 ||
		string(got.Frame.Payload) != "the quick brown fox" {
		t.Errorf("decoded frame %+v does not match what was sent", got.Frame)
	}
	if got.At <= 0 || got.At > c.Elapsed() {
		t.Errorf("frame stamped at %v, outside the cable timeline (elapsed %v)", got.At, c.Elapsed())
	}

	if lvl := tap.MaxLevel(); lvl < 0.1 {
		t.Errorf("A->B MaxLevel %.3f during a transmission, want a level well off the floor", lvl)
	}
	if n := c.Tap(BtoA).Count(wire.TypeData); n != 0 {
		t.Errorf("B->A tap heard %d data frames on a direction nobody fed", n)
	}
	if lvl := c.Tap(BtoA).MaxLevel(); lvl > 0.05 {
		t.Errorf("B->A MaxLevel %.3f on an idle direction, want the floor", lvl)
	}

	// Peak-hold resets to the floor, not to zero: the floor never stops.
	tap.ResetMaxLevel()
	time.Sleep(250 * time.Millisecond)
	if lvl := tap.MaxLevel(); lvl > 0.05 {
		t.Errorf("A->B MaxLevel %.3f after reset on a quiet cable, want the floor", lvl)
	}
}

// The four evidence WAVs must round-trip: parseable by the same reader the
// wav backend uses, time-aligned across streams, TX recorded before the
// channel and capture recorded as the card heard it.
func TestEvidenceWAVsRoundTrip(t *testing.T) {
	c := newTestCable(t, nil)
	c.Start(testCtx(t))
	time.Sleep(50 * time.Millisecond)

	const blockLen = 960
	if err := c.A().Play(dcBlock(blockLen, 16000)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	dir := t.TempDir()
	if err := c.SaveEvidence(dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []int16 {
		s, err := audio.ReadWAV(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s did not round-trip: %v", name, err)
		}
		return s
	}
	aTx, bTx := read("a_tx.wav"), read("b_tx.wav")
	aCap, bCap := read("a_capture.wav"), read("b_capture.wav")

	if len(aTx) == 0 || len(aTx) != len(bTx) {
		t.Fatalf("TX streams misaligned: a=%d b=%d samples", len(aTx), len(bTx))
	}
	if d := len(aTx) - len(bCap); d < -2 || d > 2 {
		t.Errorf("b_capture %d samples for %d of a_tx; static clocks may skew by "+
			"at most the resampler's startup sample", len(bCap), len(aTx))
	}

	for i, v := range bTx {
		if v != 0 {
			t.Fatalf("b_tx sample %d is %d; B never played, its TX evidence must be silence", i, v)
		}
	}
	p := onsetAbove(aTx, 8000)
	if p < 0 {
		t.Fatal("a_tx does not contain the played block")
	}
	for i := p; i < p+blockLen; i++ {
		if aTx[i] != 16000 {
			t.Fatalf("a_tx sample %d is %d, want the exact source value: TX evidence "+
				"is recorded before the channel", i, aTx[i])
		}
	}
	q := onsetAbove(bCap, 8000)
	if q < 0 {
		t.Fatal("b_capture does not contain the received block")
	}
	if d := q - p; d < -2 || d > 2 {
		t.Errorf("block at %d in a_tx but %d in b_capture; the streams are not time-aligned", p, q)
	}
	for i := q; i < q+blockLen-2; i++ {
		if bCap[i] < 16000-floorBound || bCap[i] > 16000+floorBound {
			t.Fatalf("b_capture sample %d is %d, want 16000 within the floor bound", i, bCap[i])
		}
	}
	for i, v := range aCap {
		if v > floorBound || v < -floorBound {
			t.Fatalf("a_capture sample %d is %d on a direction nobody fed, want only the floor", i, v)
		}
	}
}

// Close immediately after a successful Play must not cost the peer the tail
// of the transmission: Play already reported those samples played, and a
// card cannot un-play what it reported out. Before the fix, Close nilled the
// play queue and a lagging mixer lost up to one chunk of credited audio.
//
// The reader drains B from before the Play, as every real consumer does —
// the first version of this test read only after Play returned, starved the
// depth-8 delivery channel for the whole airtime, and blamed the resulting
// (correctly counted) overruns on Close. Hence the Overruns == 0 assertion:
// no verdict from a run whose preconditions failed.
func TestCloseKeepsTheTailAPlayWasCreditedFor(t *testing.T) {
	c := newTestCable(t, nil)
	ctx := testCtx(t)
	capB, err := c.B().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Start(ctx)

	var mu sync.Mutex
	heard := 0
	go func() {
		for chunk := range capB {
			n := 0
			for _, v := range chunk {
				if v > 2000 || v < -2000 {
					n++
				}
			}
			mu.Lock()
			heard += n
			mu.Unlock()
		}
	}()

	const n = 12000 // 250 ms
	tone := make([]int16, n)
	for i := range tone {
		tone[i] = int16(8000 * math.Sin(2*math.Pi*1000*float64(i)/48000))
	}
	if err := c.A().Play(tone); err != nil {
		t.Fatal(err)
	}
	if err := c.A().Close(); err != nil {
		t.Fatal(err)
	}

	// A 1 kHz tone at 8000 spends ~84% of its samples above the threshold;
	// losing one 10 ms chunk of tail costs ~400 of these, well below the bar.
	const want = 9800
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		got := heard
		mu.Unlock()
		if got >= want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("heard %d loud samples, want >= %d; Close dropped the tail", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ov := c.Stats().Overruns; ov[EndB] != 0 {
		t.Fatalf("%d overruns on the receiving end; the verdict above is void", ov[EndB])
	}
}

// A cable nobody started must fail loudly, not strand its callers: Play
// errors instead of waiting for a mixer that will never run, and Close
// still closes the capture channel even though the usual closer — the
// mixer's tick — does not exist.
func TestUnstartedCableFailsLoudly(t *testing.T) {
	c := newTestCable(t, nil)
	ctx := testCtx(t)
	capA, err := c.A().Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.A().Play(dcBlock(10, 100)); err == nil {
		t.Fatal("Play on a never-started cable returned nil; it must error, not block")
	}
	if err := c.A().Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-capA:
		if ok {
			t.Fatal("capture delivered audio on a never-started cable")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("capture channel still open 2 s after Close on a never-started cable")
	}
}
