package link

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Where does the 1.48 s go?
//
// A bench measurement on 2026-08-19 (the maintainer's out-of-tree notes) found
// a median 1.48 s between the end of a burst and the receiver deciding to key,
// of which only 0.22 s is decoding, and attributed the rest to the burst gate
// BY ELIMINATION. On 2026-08-27 the gate was measured directly on a synthetic
// reproduction at 34-107 ms, so the attribution does not hold and ~1.26 s is
// unaccounted for. The eliminated list never included the capture path itself.
//
// This measures the same quantity the journals did — end of one station's
// transmission to the other station's key-up — over the simulated cable,
// at the bench's own settings, sweeping the one knob the on-air work could
// not vary: CaptureLatency, which delays delivery of recorded audio the way
// an ALSA period does.
//
// Key() is called before TXDelay is slept (radio.go:777-780), so a key-up
// timestamp is the decision instant, exactly as the on-air figure was.
//
//	STERNA_WHERE=1 go test ./internal/link/ -run TestWhereTheTurnaroundGoes -v -timeout 30m
func TestWhereTheTurnaroundGoes(t *testing.T) {
	if os.Getenv("STERNA_WHERE") == "" {
		t.Skip("set STERNA_WHERE=1; this is a measurement, not a contract")
	}
	const mode = "QAM16-3/4"
	requireRealtime(t, mode, 0)

	for _, lat := range []time.Duration{
		20 * time.Millisecond,
		100 * time.Millisecond, // the cable's default, one ALSA period
		250 * time.Millisecond,
		500 * time.Millisecond,
		800 * time.Millisecond, // alsaPeriods(8) x one 100 ms period: a full ring
		1200 * time.Millisecond,
	} {
		t.Run(lat.String(), func(t *testing.T) {
			c := benchCable(t, func(cfg *Config) {
				cfg.A.CaptureLatency, cfg.B.CaptureLatency = lat, lat
			})
			ctx := testCtx(t)
			// The bench's own settings, not the test defaults: TXDelay 500 ms
			// at both ends and a four-frame window, which is what -window 4
			// runs and what the 7.9 s cycle was measured with.
			bench := func(r *radio.Config, l *arq.Config, _ *ofdm.Waveform) {
				r.TXDelay = 500 * time.Millisecond
				l.Window = 4
			}
			a := newStation(t, "TESTA", mode, c.A(), bench, false)
			b := newStation(t, "TESTB", mode, c.B(), bench, false)
			c.Start(ctx)
			a.waitClear(t, 10*time.Second)
			b.waitClear(t, 10*time.Second)

			b.sess.SetListen(true)
			if err := a.sess.Connect("TESTB"); err != nil {
				t.Fatalf("connect: %v\n%s", err, a.diagnose())
			}
			a.await(t, arq.EventConnected, 30*time.Second)

			// Enough exchanges for a median to mean something, and small
			// enough that four cells of real-time audio fit in a coffee.
			const exchanges = 6
			handshake := len(a.keyer.spans())
			for i := 0; i < exchanges; i++ {
				if err := a.sess.Send(payloadOf(1200, byte('a'+i))); err != nil {
					t.Fatalf("exchange %d: %v\n%s\n%s", i+1, err, a.diagnose(), b.diagnose())
				}
			}

			// Turnaround: A stops transmitting, B decides to key. Only
			// exchanges after the handshake count.
			as, bs := a.keyer.spans(), b.keyer.spans()
			var gaps []float64
			for i, s := range as {
				if i < handshake {
					continue
				}
				for _, r := range bs {
					if r.start.After(s.end) {
						gaps = append(gaps, r.start.Sub(s.end).Seconds())
						break
					}
				}
			}
			if len(gaps) == 0 {
				t.Fatalf("no turnarounds observed\n%s\n%s", a.diagnose(), b.diagnose())
			}
			sort.Float64s(gaps)
			med := gaps[len(gaps)/2]
			fmt.Printf("WHERE\tcaptureLatency=%v\tturnarounds=%d\tmedian=%.3f\tmin=%.3f\tmax=%.3f\n",
				lat, len(gaps), med, gaps[0], gaps[len(gaps)-1])
		})
	}
}
