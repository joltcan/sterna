package link

import (
	"bytes"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// longFrames configures a station for the frames the bench actually moves:
// 32 blocks of QAM16-1/2, about 2.4 s on the air. Both the timing model and
// the acquisition stage behave differently at this length, and every clock
// failure this project has had was a long-frame failure.
func longFrames(_ *radio.Config, _ *arq.Config, w *ofdm.Waveform) {
	w.SetPayloadBlocks(32)
}

// T8a. The bench host's converter runs a steady 1000 ppm fast, and until
// 32d8965 that killed every long frame outright: the per-symbol timing
// measurements wrapped past the pilot alias and the closed loop had nothing
// true to follow. This runs the whole thing — long frame out, acknowledgement
// back — through two stacks whose crystals differ by that much.
func TestLongFrameSurvivesTheBenchClockOffset(t *testing.T) {
	requireRealtime(t, "QAM16-1/2", 32)
	c := benchCable(t, func(cfg *Config) { cfg.A.Clock = HostPacing })
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newStation(t, "TESTA", "QAM16-1/2", c.A(), longFrames, false)
	b := newStation(t, "TESTB", "QAM16-1/2", c.B(), longFrames, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect at +1000 ppm: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 30*time.Second)

	sent := payloadOf(a.modem.MaxPayload()-dataFrameOverhead(t), 'L')
	if err := a.sess.Send(sent); err != nil {
		t.Fatalf("a %d-byte frame at +1000 ppm: %v\n%s\n%s",
			len(sent), err, a.diagnose(), b.diagnose())
	}
	waitFor(t, 60*time.Second, "B to receive the long frame",
		func() bool { return len(b.events.received()) >= len(sent) },
		func() string { return a.diagnose() + "\n" + b.diagnose() })
	if got := b.events.received(); !bytes.Equal(got, sent) {
		t.Errorf("B received %d bytes, not the %d sent, byte-exact", len(got), len(sent))
	}
	requireQuiet(t, c)
}

// T8b. The same offset, both signs, sustained over a transfer long enough
// that the acknowledgement path is exercised repeatedly — the direction that
// died on the bench was the one whose acks had to survive the drift, not the
// one whose data did.
func TestSustainedTransferSurvivesTheClockOffset(t *testing.T) {
	if testing.Short() {
		t.Skip("two multi-frame transfers of real-time session audio")
	}
	requireRealtime(t, "QAM16-1/2", 32)

	for _, tc := range []struct {
		name string
		ppm  float64
	}{{"A fast", 1000}, {"A slow", -1000}} {
		t.Run(tc.name, func(t *testing.T) {
			c := benchCable(t, func(cfg *Config) {
				cfg.A.Clock = ClockSpec{OffsetPPM: tc.ppm}
			})
			evidenceOnFailure(t, c)
			ctx := testCtx(t)

			a := newStation(t, "TESTA", "QAM16-1/2", c.A(), longFrames, false)
			b := newStation(t, "TESTB", "QAM16-1/2", c.B(), longFrames, false)
			c.Start(ctx)
			a.waitClear(t, 10*time.Second)
			b.waitClear(t, 10*time.Second)

			b.sess.SetListen(true)
			if err := a.sess.Connect("TESTB"); err != nil {
				t.Fatalf("connect at %+.0f ppm: %v\n%s\n%s", tc.ppm, err, a.diagnose(), b.diagnose())
			}
			a.await(t, arq.EventConnected, 30*time.Second)

			sent := payloadOf(3*(a.modem.MaxPayload()-dataFrameOverhead(t)), 'S')
			start := time.Now()
			if err := a.sess.Send(sent); err != nil {
				t.Fatalf("%d bytes at %+.0f ppm: %v\n%s\n%s",
					len(sent), tc.ppm, err, a.diagnose(), b.diagnose())
			}
			waitFor(t, 90*time.Second, "B to receive the whole transfer",
				func() bool { return len(b.events.received()) >= len(sent) },
				func() string { return a.diagnose() + "\n" + b.diagnose() })
			if got := b.events.received(); !bytes.Equal(got, sent) {
				t.Errorf("B received %d bytes, not the %d sent, byte-exact", len(got), len(sent))
			}
			t.Logf("%d bytes in %v at %+.0f ppm", len(sent), time.Since(start).Round(time.Second), tc.ppm)
			requireQuiet(t, c)
		})
	}
}
