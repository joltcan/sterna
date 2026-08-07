package link

import (
	"bytes"
	"testing"
	"time"

	"sterna/internal/arq"
	"sterna/wire"
)

// T4. A transmitting station is deaf to its own channel: it discards
// everything its card captures while keyed, because on most interfaces its
// own signal leaks back in. So a station that latched "busy" just before it
// keyed hears nothing of the channel going quiet underneath it, and the
// question is what it believes afterwards.
//
// The failure this guards against is a station left believing a channel is
// occupied by a transmission that ended while it was not listening, and then
// waiting out the full carrier-sense deadline before it will speak again —
// half a minute of dead air after every burst of local noise.
func TestBusyLatchClearsAfterOwnTransmission(t *testing.T) {
	if testing.Short() {
		t.Skip("a long frame's worth of real-time audio, twice")
	}
	requireRealtime(t, "QAM16-1/2", 32)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newStation(t, "TESTA", "QAM16-1/2", c.A(), longFrames, false)
	b := newStation(t, "TESTB", "QAM16-1/2", c.B(), longFrames, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 30*time.Second)

	// Send a long frame, and make the channel noisy and then quiet again
	// entirely inside the window where A is keyed and deaf. A sees neither
	// edge: not the noise arriving, not the noise leaving.
	sent := payloadOf(a.modem.MaxPayload()-dataFrameOverhead(t), 'T')
	errc := make(chan error, 1)
	go func() { errc <- a.sess.Send(sent) }()

	waitFor(t, 20*time.Second, "A to key up", func() bool {
		keys, unkeys := a.keyer.counts()
		return keys > unkeys
	}, a.diagnose)
	c.SetInterference(EndA, 0.3)
	time.Sleep(400 * time.Millisecond)
	c.SetInterference(EndA, 0)

	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("the long frame failed: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("the long frame never completed\n%s\n%s", a.diagnose(), b.diagnose())
	}

	// The channel is genuinely clear now. A must agree within a chunk or two
	// of resuming capture — not after the carrier-sense deadline.
	start := time.Now()
	if err := a.sess.Send(payloadOf(200, 'U')); err != nil {
		t.Fatalf("the follow-up send failed: %v\n%s", err, a.diagnose())
	}
	if waited := time.Since(start); waited > 20*time.Second {
		t.Errorf("the next transmission took %v: A was still holding a busy latch "+
			"for noise that stopped while it was deaf", waited)
	} else {
		t.Logf("next transmission started after %v", waited.Round(time.Millisecond))
	}
	requireQuiet(t, c)
}

// T5. Failure class 1, and the one the bench keeps hinting at: rapid
// turnaround. Each station transmits, stops, and must decode the other's
// reply within an acknowledgement timeout — while audio its card recorded
// during its own transmission is still queued behind it, arriving after the
// unkey, into a demodulator that was just reset.
//
// Both mechanisms are knobs here. CaptureLatency puts TX-era audio into the
// chunks delivered after unkey; TXLeak mixes the station's own playout into
// its own capture, which is what a real interface does. The cell with both
// off is the control: if the loaded cell fails and the control passes, that
// is the bench's acknowledgement loss reproduced at a desk, which is the
// good outcome.
func TestAcksSurviveRapidTurnaround(t *testing.T) {
	if testing.Short() {
		t.Skip("several stop-and-wait exchanges of real-time audio, twice")
	}
	requireRealtime(t, sessionMode, 0)

	for _, tc := range []struct {
		name    string
		latency time.Duration
		leak    float64
	}{
		{"clean", 100 * time.Millisecond, 0},
		{"latency and leak", 250 * time.Millisecond, 0.3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := benchCable(t, func(cfg *Config) {
				cfg.A.CaptureLatency, cfg.B.CaptureLatency = tc.latency, tc.latency
				cfg.A.TXLeak, cfg.B.TXLeak = tc.leak, tc.leak
			})
			evidenceOnFailure(t, c)
			ctx := testCtx(t)

			a := newStation(t, "TESTA", sessionMode, c.A(), nil, false)
			b := newStation(t, "TESTB", sessionMode, c.B(), nil, false)
			c.Start(ctx)
			a.waitClear(t, 10*time.Second)
			b.waitClear(t, 10*time.Second)

			b.sess.SetListen(true)
			if err := a.sess.Connect("TESTB"); err != nil {
				t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
			}
			a.await(t, arq.EventConnected, 20*time.Second)

			// Four exchanges, each a full turnaround: A speaks, B answers,
			// and only then does A speak again.
			const exchanges = 4
			var want []byte
			for i := 0; i < exchanges; i++ {
				chunk := payloadOf(150, byte('a'+i))
				if err := a.sess.Send(chunk); err != nil {
					t.Fatalf("exchange %d failed: %v\n%s\n%s",
						i+1, err, a.diagnose(), b.diagnose())
				}
				want = append(want, chunk...)
			}
			waitFor(t, 60*time.Second, "B to receive every exchange",
				func() bool { return len(b.events.received()) >= len(want) },
				func() string { return a.diagnose() + "\n" + b.diagnose() })
			if got := b.events.received(); !bytes.Equal(got, want) {
				t.Errorf("B received %d bytes, not the %d sent, byte-exact", len(got), len(want))
			}

			// One frame per exchange is what a healthy turnaround costs, and
			// what both cells measure today. The budget allows half of them
			// to need one retry before the test complains — enough slack for
			// a loaded machine, tight enough that the acknowledgement loss
			// this test exists for cannot hide inside it.
			data := c.Tap(AtoB).Count(wire.TypeData)
			t.Logf("%d data frames on the air for %d exchanges", data, exchanges)
			if budget := exchanges + exchanges/2; data > budget {
				t.Errorf("%d data frames for %d exchanges, budget %d: turnarounds "+
					"are costing retransmissions", data, exchanges, budget)
			}
			requireQuiet(t, c)
		})
	}
}
