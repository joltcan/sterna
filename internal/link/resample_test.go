package link

import (
	"math"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/audio"
)

// tone generates a test signal.
func tone(n int, hz, amp float64) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(amp * 32767 * math.Sin(2*math.Pi*hz*float64(i)/audio.SampleRate))
	}
	return out
}

// The resampler is a copy of channel.resampler, and this is the test that
// makes the copy safe: if either implementation changes by one sample, the
// two streams diverge and the copy stops being credited arithmetic and
// starts being a fork. Static ClockPPM through channel.Apply exercises
// exactly the copied code path and nothing else.
func TestResamplerMatchesChannelApplyExactly(t *testing.T) {
	const total, chunk = 48000, 4800
	for _, ppm := range []float64{120, -120, 200, -200, 1000, -1500} {
		in := tone(total, 1500, 0.5)
		ch := channel.New(channel.Config{ClockPPM: ppm, NoNoise: true}, audio.SampleRate)
		var want []int16
		for i := 0; i < total; i += chunk {
			want = append(want, ch.Apply(in[i:i+chunk])...)
		}

		var r resampler
		step := 1 + ppm/1e6
		var got []int16
		for i := 0; i < total; i += chunk {
			work := make([]float64, chunk)
			for j, s := range in[i : i+chunk] {
				work[j] = float64(s)
			}
			for _, v := range r.process(work, step) {
				got = append(got, clamp16(v))
			}
		}

		if len(got) != len(want) {
			t.Errorf("%+.0f ppm: copy produced %d samples, channel.Apply %d",
				ppm, len(got), len(want))
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%+.0f ppm: diverges from channel.Apply at sample %d (%d vs %d)",
					ppm, i, got[i], want[i])
				break
			}
		}
	}
}

// The clock offset must be exactly the offset that was asked for, however
// the audio is chunked. This duplicates channel's own regression for the
// documented chunk-boundary bug: dropping the fractional read position at
// each boundary cost about 400 ppm of extra slip at 2400-sample chunks,
// invisible because it looked like the impairment being requested.
func TestResamplerSlipIsIndependentOfChunkSize(t *testing.T) {
	const total, ppm = 48000, 200.0
	want := float64(total) / (1 + ppm/1e6)
	in := tone(total, 1500, 0.5)
	for _, chunk := range []int{240, 2400, 48000} {
		var r resampler
		got := 0
		for i := 0; i < total; i += chunk {
			end := min(i+chunk, total)
			work := make([]float64, end-i)
			for j, s := range in[i:end] {
				work[j] = float64(s)
			}
			got += len(r.process(work, 1+ppm/1e6))
		}
		// One sample of slack for where the final read position lands; the
		// bug this guards against costs one sample per chunk, which at
		// 240-sample chunks is 200 samples.
		if math.Abs(float64(got)-want) > 2 {
			t.Errorf("chunk %d: %d samples out, want %.0f — the slip depends on "+
				"chunk size, so it is not modelling a clock", chunk, got, want)
		}
	}
}
