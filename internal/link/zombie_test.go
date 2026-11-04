package link

import (
	"os"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// soakOnly gates the tests whose wall time is set by something no test can
// shorten. The two below wait out timers built for a real channel — 30 s of
// carrier sense, a 30 s identification tick — and both drop to a handful of
// seconds if those two constants ever become configuration. The clock-wander
// test waits out a measured physical period instead, which no constant
// promotion can touch. Until then they run on request, and docs/TESTING.md
// says to run them before tagging a release.
func soakOnly(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("LINK_SOAK") != "1" {
		t.Skipf("set LINK_SOAK=1 to run: %s", why)
	}
}

// The zombie, reproduced at a desk.
//
// On 2026-08-06 a bench transfer stalled at exactly 4096 bytes: a 30 s
// carrier-sense give-up failed one Send *after its sequence numbers were
// reserved*, the session stayed connected, the next chunk went out under
// fresh numbers, and the far end waited forever for a gap nobody would ever
// send — while both stations beaconed identification into the dead link every
// nine minutes for two hours. On a radio that keys a transmitter indefinitely.
//
// The teardown fix landed in c80d0ef with unit tests that fake the Send
// failure. This is the first test that produces the real one: loud
// interference at A's receiver wedges its own carrier sense, so
// waitForClearChannel genuinely exhausts and the failure arrives through the
// path it arrived through on the bench.
func TestCarrierSenseGiveUpTearsTheSessionDown(t *testing.T) {
	soakOnly(t, "waits out the radio's real 30 s carrier-sense deadline")
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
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

	// A healthy exchange first, so the failure below is a link that broke
	// rather than one that never worked.
	if err := a.sess.Send(payloadOf(200, 'A')); err != nil {
		t.Fatalf("the healthy send failed: %v\n%s", err, a.diagnose())
	}

	// Now wedge A's own receiver. Its squelch hears a channel that is never
	// clear, so it refuses to key — which is correct behaviour, and the
	// trigger.
	c.SetInterference(EndA, 0.3)
	waitFor(t, 20*time.Second, "A's carrier sense to see the interference",
		a.radio.Busy, a.diagnose)

	start := time.Now()
	err := a.sess.Send(payloadOf(200, 'C'))
	if err == nil {
		t.Fatalf("A's send succeeded through a channel it could never key on\n%s", a.diagnose())
	}
	t.Logf("send failed after %v: %v", time.Since(start).Round(time.Second), err)

	// The whole point: the session must not survive its own failed send.
	waitFor(t, 15*time.Second, "A to tear the session down",
		func() bool { return a.sess.State() != arq.StateConnected },
		a.diagnose)

	// And it must go quiet. The zombie's signature was identification frames
	// into a dead link; a station that has torn down has nothing to say.
	c.Tap(AtoB).Frames() // drain what has been heard so far
	before := len(c.Tap(AtoB).Frames())
	time.Sleep(4 * time.Second)
	if after := c.Tap(AtoB).Frames(); len(after) != before {
		t.Errorf("A transmitted %d frames after tearing down: %s",
			len(after)-before, frameStory(after[before:]))
	}

	// Clearing the interference must leave A able to work again: the busy
	// latch has to recover, or a station is deaf for the rest of its life
	// after one noisy neighbour.
	c.SetInterference(EndA, 0)
	waitFor(t, 20*time.Second, "A's channel to go clear again",
		func() bool { return !a.radio.Busy() }, a.diagnose)

	// And A must be able to get back in, which is the zombie's surviving
	// half and used to be impossible.
	//
	// A tore down; B never learned, because A's teardown DISC could not go
	// out — A's own carrier sense was jammed, which is what started all
	// this. B therefore still believes it is CONNECTED to a station that has
	// gone. It used to drop an incoming CONNECT carrying a *new* session id
	// without a reply, so A called, B said nothing, A burned its retry
	// budget, and the two were locked out of each other permanently. A
	// connected station now recognises its own peer calling again as the
	// restart it is, releases the old session and answers.
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("A could not reconnect after the interference cleared: %v\n%s\n%s",
			err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 20*time.Second)

	requireQuiet(t, c)
}

// The other half of the zombie: after a session is gone, both stations must
// stop beaconing. Identification is mandatory *within* a session and while
// listening, but the bench wedge had two stations announcing themselves into
// a link neither could use, for two hours.
//
// Leg one is a counter-example guard. Asserting "no ID frames appeared" is
// worthless if this configuration never produces ID frames at all, so the
// test first proves a healthy connected pair does beacon.
func TestTornDownSessionStopsBeaconing(t *testing.T) {
	soakOnly(t, "waits out the session's real 30 s identification tick, twice")
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	shortID := func(_ *radio.Config, l *arq.Config, _ *ofdm.Waveform) { l.IDInterval = 3 * time.Second }
	a := newStation(t, "TESTA", sessionMode, c.A(), shortID, false)
	b := newStation(t, "TESTB", sessionMode, c.B(), shortID, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 20*time.Second)

	// Leg 1: a healthy idle pair identifies. The ID check runs on a 30 s
	// tick regardless of IDInterval, so this is what sets the test's length.
	waitFor(t, 150*time.Second, "a healthy connected pair to beacon at least twice",
		func() bool { return c.Tap(AtoB).Count(wire.TypeID) >= 2 },
		func() string {
			return a.diagnose() + "\n  heard from A: " + frameStory(c.Tap(AtoB).Frames())
		})

	// Leg 2: tear it down, then listen for the silence.
	if err := a.sess.Disconnect(); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	a.await(t, arq.EventDisconnected, 30*time.Second)
	b.await(t, arq.EventDisconnected, 30*time.Second)
	// Neither station listens any more, so neither has anything to announce.
	b.sess.SetListen(false)

	// Count by the cable's own timeline, not by a snapshot taken now: audio
	// transmitted just before the disconnect is still in flight through the
	// channel, the capture latency and the delivery buffer, so a frame that
	// belongs to the live session would otherwise be charged to the dead
	// one. Half a second clears every stage of that pipeline.
	quietFrom := c.Elapsed() + 500*time.Millisecond
	time.Sleep(70 * time.Second) // two full identification ticks

	for _, side := range []struct {
		who string
		dir Dir
	}{{"A", AtoB}, {"B", BtoA}} {
		late := 0
		for _, f := range c.Tap(side.dir).Frames() {
			if f.Frame.Type == wire.TypeID && f.At > quietFrom {
				late++
			}
		}
		if late != 0 {
			t.Errorf("%s beaconed %d times into a torn-down link", side.who, late)
		}
	}
	requireQuiet(t, c)
}
