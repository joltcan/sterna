package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// firstDeliveryTick drives the mixer by hand, one tick per call and no wall
// clock anywhere, and reports the tick during which end B's first capture
// chunk was delivered. Tick k assembles the audio of [k, k+1) chunks, so a
// chunk delivered during tick n was delivered n chunk-times after its first
// sample and n-1 after its last.
func firstDeliveryTick(t *testing.T, chunk int, lat time.Duration) int {
	t.Helper()
	c, err := New(Config{ChunkSamples: chunk, B: EndpointSpec{CaptureLatency: lat}})
	if err != nil {
		t.Fatal(err)
	}
	capB, err := c.B().Capture(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 200; n++ {
		c.tick(false)
		if len(capB) > 0 {
			return n
		}
	}
	t.Fatalf("nothing delivered in 200 ticks at CaptureLatency %v", lat)
	return -1
}

// Whether CaptureLatency needs a way to say "none". Its zero value means the
// 100 ms default, so a literal zero cannot be asked for, and that stood as an
// open question from the harness's first slice.
//
// It does not need one, and this is the measurement. Delivery is in whole
// chunks, and a chunk cannot be handed over before its last sample exists, so
// the least latency a cable has is one chunk: the chunk assembled in tick 0
// is delivered in tick 1. Every latency from the smallest positive Duration
// up to one chunk gives exactly that, and with the default 100 ms chunk the
// default latency is already it. A test that wants the least on a finer
// cable writes any positive value no larger than its chunk. Anything "less"
// would be audio delivered before it was recorded, which is not a card.
//
// Ticks rather than wall time, so the figures are exact and do not depend on
// the machine.
func TestCaptureLatencyFloorIsOneChunk(t *testing.T) {
	const fine = 480 // 10 ms
	fineChunk := sampleDuration(fine)
	coarse := audio.SampleRate / 10
	coarseChunk := sampleDuration(int64(coarse))

	for _, tc := range []struct {
		name  string
		chunk int
		lat   time.Duration
		want  int
	}{
		// 100 ms chunks, as every session test runs.
		{"100 ms chunk, default", coarse, 0, 1},
		{"100 ms chunk, 1 ns", coarse, time.Nanosecond, 1},
		{"100 ms chunk, one chunk", coarse, coarseChunk, 1},
		{"100 ms chunk, two chunks", coarse, 2 * coarseChunk, 2},
		// 10 ms chunks, where the default is ten chunks and the floor has to
		// be asked for.
		{"10 ms chunk, default", fine, 0, 10},
		{"10 ms chunk, 1 ns", fine, time.Nanosecond, 1},
		{"10 ms chunk, half a chunk", fine, fineChunk / 2, 1},
		{"10 ms chunk, one chunk", fine, fineChunk, 1},
		{"10 ms chunk, two chunks", fine, 2 * fineChunk, 2},
	} {
		if got := firstDeliveryTick(t, tc.chunk, tc.lat); got != tc.want {
			t.Errorf("%s: first chunk delivered in tick %d, want tick %d",
				tc.name, got, tc.want)
		} else {
			t.Logf("%-26s first chunk delivered in tick %d", tc.name, got)
		}
	}
}
