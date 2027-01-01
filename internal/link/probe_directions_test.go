package link

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A probe between two whole stations whose two directions are set 10 dB
// apart, which is the fault of 2026-09-03 in one knob: one station's
// converter peaked 6.5 dB under full scale and the other's 16.0, each printed
// its own figure, and nobody held both. The asking station does: the far
// station's headroom comes back in the answer and its own is read as the
// answer arrives. This holds that both reach the report, that they differ by
// what the cable was set to, and that the operator is told in words.
func TestAProbeSeesALevelDifferenceBetweenTheDirections(t *testing.T) {
	requireRealtime(t, "BPSK-1/2", 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	// B hears A at full level; A hears B 10 dB down.
	const setDB = 10.0
	c.SetGain(BtoA, 0.316)

	answer := func(_ *radio.Config, l *arq.Config, _ *ofdm.Waveform) { l.AnswerProbes = true }
	a := newStation(t, "TESTA", "BPSK-1/2", c.A(), nil, false)
	b := newStation(t, "TESTB", "BPSK-1/2", c.B(), answer, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	out, err := a.sess.Probe("TESTB")
	if err != nil {
		t.Fatalf("probe: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	far, near := out.Rep.HeadroomDB(), out.Rep.ReturnHeadroomDB()
	t.Logf("TESTB heard the probe with %.1f dB of headroom; TESTA heard the answer with %.1f dB", far, near)
	if far <= 0 {
		t.Fatalf("the answer carried no headroom figure: %+v", out.M)
	}
	if near <= 0 {
		t.Fatal("the asking station did not record its own level while the answer arrived, " +
			"so the report has one direction and the difference cannot be seen")
	}
	// The far figure crosses the air in half-decibel steps, and the two
	// frames are different frames, so their peaks differ a little before
	// the cable's gain is applied.
	if gap := near - far; gap < setDB-2 || gap > setDB+2 {
		t.Errorf("the directions differ by %.1f dB in the report; the cable was set %.0f dB apart", gap, setDB)
	}
	text := path.Render(out.Rep, "TESTB", 0)
	if !strings.Contains(text, "LEVELS DIFFER") || !strings.Contains(text, "TESTB's input ran") {
		t.Errorf("the operator is not told that the two directions differ, or which input ran hot:\n%s", text)
	}
	t.Logf("\n%s", text)
}
