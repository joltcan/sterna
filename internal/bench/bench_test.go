package bench

import (
	"testing"

	"github.com/joltcan/sterna/phy/fsk"
)

func TestMeasureProducesUsableFigures(t *testing.T) {
	m := fsk.New()
	results := Measure(m, []int{32, 128}, 2)
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	for _, r := range results {
		if !r.Decoded {
			t.Errorf("payload %d did not decode, so its timings are meaningless", r.PayloadBytes)
		}
		if r.Airtime <= 0 || r.Demodulate <= 0 {
			t.Errorf("payload %d has non-positive timings: airtime=%v demod=%v",
				r.PayloadBytes, r.Airtime, r.Demodulate)
		}
		if r.RealTimeFactor <= 0 {
			t.Errorf("payload %d has a non-positive real-time factor", r.PayloadBytes)
		}
		if r.Waveform != m.Name() {
			t.Errorf("waveform = %q, want %q", r.Waveform, m.Name())
		}
	}
}

// A payload the waveform cannot carry must be skipped rather than reported as a
// failure: it says nothing about the machine.
func TestMeasureSkipsOversizedPayloads(t *testing.T) {
	m := fsk.New()
	results := Measure(m, []int{32, m.MaxPayload() + 1}, 1)
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1 (the oversized size should be skipped)", len(results))
	}
}

// The worst case must govern the capability figure, or a machine that handles
// small frames advertises modes it cannot sustain on large ones.
func TestSummariseKeepsTheWorstCase(t *testing.T) {
	c := Summarise([]Result{
		{Waveform: "w", PayloadBytes: 32, RealTimeFactor: 50, Decoded: true},
		{Waveform: "w", PayloadBytes: 1024, RealTimeFactor: 4, Decoded: true},
		{Waveform: "w", PayloadBytes: 512, RealTimeFactor: 20, Decoded: true},
	})
	if got := c.Waveforms["w"]; got != 4 {
		t.Fatalf("capability = %.1f, want the worst case 4.0", got)
	}
	if len(c.Sustainable) != 1 || c.Sustainable[0] != "w" {
		t.Fatalf("4x exceeds the %.0fx minimum, so it should be sustainable; got %v",
			MinRealTimeFactor, c.Sustainable)
	}
}

func TestSummariseExcludesTooSlowWaveforms(t *testing.T) {
	c := Summarise([]Result{
		{Waveform: "slow", PayloadBytes: 128, RealTimeFactor: 1.2, Decoded: true},
		{Waveform: "fast", PayloadBytes: 128, RealTimeFactor: 40, Decoded: true},
	})
	if len(c.Sustainable) != 1 || c.Sustainable[0] != "fast" {
		t.Fatalf("only the fast waveform should be sustainable, got %v", c.Sustainable)
	}
}

// A frame that failed to decode must never count as sustainable, however fast
// the failure was.
func TestFailedDecodeIsNotSustainable(t *testing.T) {
	r := Result{Waveform: "w", RealTimeFactor: 1000, Decoded: false}
	if r.Sustainable() {
		t.Fatal("a failed decode must not be reported as sustainable")
	}
}
