package link

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/wire"
)

// T9. The clock failure class at its worst shape. T8 pins the two static
// offsets the bench host produces; this pins the one the bench *pair*
// produces, which is not an offset at all but a slow sinusoid — the ±700 ppm,
// 45 s wander measured across two USB converters left running side by side.
//
// The two crystals are put in antiphase, so when A's is at its fastest B's
// is at its slowest and the relative error is twice the preset's amplitude:
// ±1400 ppm, through zero twice a period, reversing sign each time.
//
// What this adds over T8 is the time variation, and only that. A reviewer
// reverted the closed-loop pass-1 fix to check the claim originally written
// here — that a loop following the pilot alias comes apart at the sign
// change "while every static test stays green" — and it is false: T8a goes
// red on that mutation in 39 s, five times faster than this test does. The
// static cases are already well covered, by T8 here and by
// TestStaticClockOffsetBeyondTheAlias in phy/ofdm. What is genuinely
// uncovered is a session carrying frames *through* a sign reversal at an
// amplitude no static test reaches, and that is what this pins.
//
// The transfer is sized in airtime, not in bytes, and long enough that its
// frames alone outlast a full period: whichever phase the wander happens to
// be in when the first frame keys, the transfer covers every part of the
// cycle including both zero crossings.
//
// Not reachable by the repo's usual commands, and worth saying plainly:
// long frames are skipped under -race on a machine that cannot decode a
// 2.4 s burst inside the cable's buffer (see requireRealtime), and this
// test additionally needs LINK_SOAK=1. The combination that runs it is
//
//	LINK_SOAK=1 go test -run TestLongFramesSurviveClockWander ./internal/link/
//
// with no -race. On a host fast enough under the race detector, -race works
// too; this machine is not one.
func TestLongFramesSurviveClockWander(t *testing.T) {
	soakOnly(t, "a transfer long enough to sweep BenchWander's whole 45 s period")
	requireRealtime(t, "QAM16-1/2", 32)

	c := benchCable(t, func(cfg *Config) {
		cfg.A.Clock = BenchWander
		cfg.B.Clock = BenchWander
		cfg.B.Clock.WanderPhase = math.Pi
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
		t.Fatalf("connect under ±1400 ppm of relative wander: %v\n%s\n%s",
			err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 30*time.Second)

	// The handshake ends with B identifying, and that audio is still crossing
	// A's capture latency when A's Connected event fires — so A's busy latch
	// is up for a moment longer and its first transmission would otherwise
	// pay a deferral it did not earn. Measured at about 1.5 s in the
	// collision test, which is where this was learned.
	a.waitClear(t, 20*time.Second)
	b.waitClear(t, 20*time.Second)

	// Frames of pure airtime that cover the period; the inter-frame gaps, the
	// turnarounds and the acknowledgements are all margin on top of it.
	airtime := a.modem.FrameDuration(a.modem.MaxPayload())
	chunks := int(math.Ceil(BenchWander.WanderPeriod.Seconds() / airtime.Seconds()))
	sent := payloadOf(chunks*(a.modem.MaxPayload()-dataFrameOverhead(t)), 'W')

	// Send blocks until the far end has acknowledged everything, so it runs
	// on its own goroutine and the test watches progress rather than only
	// the deadline. Watching matters: under the mutation this test is meant
	// to catch, Send does not return an error at all — it grinds, and a
	// bare deadline turns a lost timing loop into three minutes of waiting
	// before anything is said. A transfer that has stopped delivering for
	// several frame airtimes has failed, whatever it is still doing.
	budget := 4 * airtime * time.Duration(chunks)
	// A stalled transfer is one that has gone quiet for longer than three
	// whole windows. Derived, because the natural rhythm here is bursty: the
	// window ships several frames under one key-up and the far end surfaces
	// them together, so the gaps between deliveries are a group's airtime
	// wide by design and a threshold that ignores that fires on a healthy
	// link. Measured: one group is about 10.6 s at these settings, and a
	// six-airtime threshold tripped a passing run.
	group := time.Duration(arq.DefaultConfig().Window) *
		(airtime + radio.DefaultConfig().InterFrameGap)
	stall := 3 * group
	errc := make(chan error, 1)
	begun := time.Now()
	go func() { errc <- a.sess.Send(sent) }()

	deadline := time.After(budget)
	lastN, lastMoved := 0, time.Now()
	running := true
	for running {
		select {
		case err := <-errc:
			if err != nil {
				requireQuiet(t, c)
				t.Fatalf("%d bytes in %d frames across the wander: %v\n%s\n%s",
					len(sent), chunks, err, a.diagnose(), b.diagnose())
			}
			running = false
		case <-deadline:
			requireQuiet(t, c)
			t.Fatalf("the wander transfer was still running after %v (%d frames of %v airtime)\n%s\n%s",
				budget, chunks, airtime, a.diagnose(), b.diagnose())
		case <-time.After(time.Second):
			if n := len(b.events.received()); n > lastN {
				lastN, lastMoved = n, time.Now()
				continue
			}
			if since := time.Since(lastMoved); since > stall {
				requireQuiet(t, c)
				t.Fatalf("the wander transfer delivered nothing for %v (%d of %d bytes, "+
					"%d frames of %v airtime)\n%s\n%s", since.Round(time.Second),
					lastN, len(sent), chunks, airtime, a.diagnose(), b.diagnose())
			}
		}
	}
	took := time.Since(begun)

	waitFor(t, 30*time.Second, "B to surface the whole wander transfer",
		func() bool { return len(b.events.received()) >= len(sent) },
		func() string { return a.diagnose() + "\n" + b.diagnose() })

	// Before the verdict, not after it: a dropped capture chunk is a hole in
	// the received audio, and a byte comparison against a run with holes in it
	// has measured this machine rather than the timing loop.
	requireQuiet(t, c)

	if got := b.events.received(); !bytes.Equal(got, sent) {
		t.Errorf("B received %d bytes, not the %d sent, byte-exact", len(got), len(sent))
	}

	// The number that moves first. A timing loop losing lock at the drift
	// extremes still delivers — that is what the retry budget is for — but it
	// pays for it in repeated frames, and the repeats cluster near the peaks
	// long before any transfer fails outright. Logged rather than bounded:
	// nobody has measured what this costs on real hardware yet, and inventing
	// a budget here would pin a guess.
	aired, story := dataRetries(c.Tap(AtoB).Frames())
	t.Logf("%d bytes in %d frames over %v; a monitor on the cable decoded %d data frames, %s",
		len(sent), chunks, took.Round(time.Second), aired, story)
}

// dataRetries counts the data frames a monitor receiver decoded on one
// direction and names every sequence number that had to be put on the air
// more than once.
//
// The tap hears exactly what the receiving station's card hears, so a total
// below the number of chunks sent is not a bookkeeping error: it is a frame
// the monitor could not follow either, and it belongs in the same log line as
// the retransmissions rather than being silently subtracted from them.
func dataRetries(frames []TapFrame) (total int, story string) {
	seen := map[uint16]int{}
	var order []uint16
	for _, f := range frames {
		if f.Frame.Type != wire.TypeData {
			continue
		}
		total++
		if seen[f.Frame.Seq] == 0 {
			order = append(order, f.Frame.Seq)
		}
		seen[f.Frame.Seq]++
	}
	var parts []string
	for _, seq := range order {
		if seen[seq] > 1 {
			parts = append(parts, fmt.Sprintf("seq %d aired %d times", seq, seen[seq]))
		}
	}
	if len(parts) == 0 {
		return total, "no frame was aired twice"
	}
	return total, strings.Join(parts, ", ")
}
