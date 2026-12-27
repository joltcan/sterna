package arq

import (
	"math"
	"testing"

	"github.com/joltcan/sterna/internal/probe"
)

// levelStation is a probe station whose measurements state a converter level,
// as the radio's do: the peak its input held, normalised to full scale.
type levelStation struct {
	*probeStation
	peak float64
}

func (l *levelStation) ProbeMeasurement() (probe.Measurement, bool) {
	m, ok := l.probeStation.ProbeMeasurement()
	m.InputPeak = l.peak
	return m, ok
}

// An answer that arrived without its level curve still gives the caller both
// converter levels.
//
// The responder sheds the curve when its answer does not fit its frame, and
// the caller then has nothing to analyse: Rep is empty. The return peak lived
// only on Rep, so it went with the curve, although it is this station's own
// reading and was never in the answer at all, and the far station's rides in
// the scalars that are never shed. The comparison between the two is what a
// probe is for (path.LevelGapDB), and it was lost to a small frame.
//
// A limit of 60 octets is one this test found by running the exchange at
// every limit from 70 down, between these two callsigns: the block map is
// shed from 63, the level curve from 61, and nothing fits under 56.
func TestAnAnswerWithoutItsCurveStillCarriesBothLevels(t *testing.T) {
	farPeak, nearPeak := math.Pow(10, -6.5/20), math.Pow(10, -16.0/20)
	for _, tc := range []struct {
		name  string
		limit int
		shape bool
	}{
		{"the curve was shed", 60, false},
		{"the answer came whole", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			near := &levelStation{probeStation: newProbeStation(ea), peak: nearPeak}
			far := &levelStation{probeStation: newProbeStation(eb), peak: farPeak}
			far.mu.Lock()
			far.maxFrame = tc.limit
			far.snd = shapedSoundingAt(22, 57, func(int) (float64, float64) { return 22, 0 })
			far.mu.Unlock()
			caller := newStation(t, "SM0ABC", near, false)
			_ = newProbeStation2(t, "W1AW", far, true)

			out, err := caller.sess.Probe("W1AW")
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if got := out.Rep.Frames > 0; got != tc.shape {
				t.Fatalf("the answer was analysed: %v, want %v (pilot levels present: %v)",
					got, tc.shape, out.M.PilotLevelDB != nil)
			}
			if out.ReturnPeak != nearPeak {
				t.Errorf("the outcome's return peak is %v, want this station's own reading %v",
					out.ReturnPeak, nearPeak)
			}
			// The far figure crosses the air in half-decibel steps.
			if got := -20 * math.Log10(out.M.InputPeak); math.Abs(got-6.5) > 0.26 {
				t.Errorf("the far station's headroom came back as %.2f dB, want 6.5", got)
			}
			if tc.shape && out.Rep.ReturnPeak != out.ReturnPeak {
				t.Errorf("the report's return peak %v differs from the outcome's %v",
					out.Rep.ReturnPeak, out.ReturnPeak)
			}
		})
	}
}
