package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// deliveryTicks drives the mixer by hand, one tick per call and no wall clock
// anywhere, and reports how many ticks after its assembly end B's capture
// chunks were delivered: for the first chunk and for the last one delivered
// in 300 ticks, which is where the figure has settled.
//
// Tick k assembles the audio of [k, k+1) chunks, so chunk number k delivered
// during tick k+d was delivered d chunk-times after its own tick: 0 is the
// tick that assembled it, the earliest there is. Counting chunks against
// ticks is exact only while the two clocks have not drifted a chunk apart,
// which at the 200 ppm used here and 300 ticks they have not, by a factor of
// sixteen.
func deliveryTicks(t *testing.T, cfg Config) (first, settled int) {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	capB, err := c.B().Capture(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	first, got := -1, 0
	for n := 0; n < 300; n++ {
		c.tick(false)
		for len(capB) > 0 {
			<-capB
			settled = n - got
			if first < 0 {
				first = settled
			}
			got++
		}
	}
	if first < 0 {
		t.Fatalf("nothing delivered in 300 ticks at CaptureLatency %v", cfg.B.CaptureLatency)
	}
	return first, settled
}

// Whether CaptureLatency needs a way to say "none". Its zero value means the
// 100 ms default, so a literal zero cannot be written, and that stood as an
// open question from the harness's first slice.
//
// It does not need a field, because the least there is can already be asked
// for: any positive value under half a sample, 1 ns for one, rounds to no
// samples of latency, and deliver then hands a chunk over as soon as a whole
// one stands. These rows are what that gives, and what one chunk of latency
// gives, which is not the same thing:
//
//   - Equal clocks: both deliver one tick after the tick that assembled the
//     chunk. Not the same tick even at 1 ns, because the resampler's first
//     chunk is one sample short (see deliver) and the standing buffer stays
//     that one sample under a whole chunk.
//   - The receiving end's clock fast against the far end's: 1 ns delivers in
//     the assembling tick itself, every chunk. One chunk of latency delivers
//     one tick after.
//   - The receiving end's clock slow: 1 ns delivers one tick after. One
//     chunk of latency slips to two ticks after, from the first chunk at
//     100 ms chunks and within the first ten at 10 ms chunks.
//
// So at the 100 ms chunk every session test uses, the default latency is the
// least only while the clocks are equal, and a test that wants the least
// whatever the clocks writes 1 ns.
//
// An earlier version of this test ran the equal-clock rows only and
// concluded that one chunk was a floor no setting could go under and that
// every value up to a chunk was the same setting. Both were wrong, and the
// rows with a clock offset are what show it.
//
// Ticks rather than wall time, so the figures are exact and do not depend on
// the machine.
func TestLeastCaptureLatency(t *testing.T) {
	const fine = 480 // 10 ms
	fineChunk := sampleDuration(fine)
	coarse := audio.SampleRate / 10
	coarseChunk := sampleDuration(int64(coarse))
	const (
		equal = 0.0
		fast  = 200.0 // the receiving end's clock, ppm against the far end's
		slow  = -200.0
	)

	for _, tc := range []struct {
		name           string
		chunk          int
		ppm            float64
		lat            time.Duration
		first, settled int
	}{
		// 100 ms chunks, as every session test runs.
		{"100 ms chunk, equal clocks, default", coarse, equal, 0, 1, 1},
		{"100 ms chunk, equal clocks, 1 ns", coarse, equal, time.Nanosecond, 1, 1},
		{"100 ms chunk, equal clocks, half a chunk", coarse, equal, coarseChunk / 2, 1, 1},
		{"100 ms chunk, equal clocks, one chunk", coarse, equal, coarseChunk, 1, 1},
		{"100 ms chunk, equal clocks, two chunks", coarse, equal, 2 * coarseChunk, 2, 2},
		{"100 ms chunk, receiver fast, 1 ns", coarse, fast, time.Nanosecond, 0, 0},
		{"100 ms chunk, receiver fast, one chunk", coarse, fast, coarseChunk, 1, 1},
		{"100 ms chunk, receiver fast, two chunks", coarse, fast, 2 * coarseChunk, 2, 2},
		{"100 ms chunk, receiver slow, 1 ns", coarse, slow, time.Nanosecond, 1, 1},
		{"100 ms chunk, receiver slow, one chunk", coarse, slow, coarseChunk, 2, 2},
		{"100 ms chunk, receiver slow, two chunks", coarse, slow, 2 * coarseChunk, 3, 3},
		// 10 ms chunks, where the default is ten chunks.
		{"10 ms chunk, equal clocks, default", fine, equal, 0, 10, 10},
		{"10 ms chunk, equal clocks, 1 ns", fine, equal, time.Nanosecond, 1, 1},
		{"10 ms chunk, equal clocks, half a chunk", fine, equal, fineChunk / 2, 1, 1},
		{"10 ms chunk, equal clocks, one chunk", fine, equal, fineChunk, 1, 1},
		{"10 ms chunk, equal clocks, two chunks", fine, equal, 2 * fineChunk, 2, 2},
		{"10 ms chunk, receiver fast, 1 ns", fine, fast, time.Nanosecond, 0, 0},
		{"10 ms chunk, receiver fast, one chunk", fine, fast, fineChunk, 1, 1},
		{"10 ms chunk, receiver fast, two chunks", fine, fast, 2 * fineChunk, 2, 2},
		{"10 ms chunk, receiver slow, 1 ns", fine, slow, time.Nanosecond, 1, 1},
		{"10 ms chunk, receiver slow, one chunk", fine, slow, fineChunk, 1, 2},
		{"10 ms chunk, receiver slow, two chunks", fine, slow, 2 * fineChunk, 2, 3},
	} {
		cfg := Config{ChunkSamples: tc.chunk, B: EndpointSpec{
			CaptureLatency: tc.lat,
			Clock:          ClockSpec{OffsetPPM: tc.ppm},
		}}
		first, settled := deliveryTicks(t, cfg)
		if first != tc.first || settled != tc.settled {
			t.Errorf("%s: first chunk delivered %d ticks after its own and later ones %d, want %d and %d",
				tc.name, first, settled, tc.first, tc.settled)
		} else {
			t.Logf("%-42s first chunk %d ticks after its own, later ones %d", tc.name, first, settled)
		}
	}
}
