package link

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/wire"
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

// A collision, provoked on purpose because nothing else here will produce one.
//
// Carrier sense exists to make this improbable and is good at it: a station
// that hears anything above its threshold will not key, and the p-persistent
// draw scatters the ones that start together. Two stations working a channel
// normally will not transmit over each other often enough for a test to wait
// for it, so this one is built: both connected, each handed a Send from its
// own goroutine at the same instant, at a moment when neither has anything to
// hear and both carrier-sense checks therefore pass.
//
// Two details are what make it a collision rather than two polite transfers,
// and both were learned by getting them wrong here.
//
// The channel has to be genuinely clear at both ends first, which both ends
// reporting Connected does not mean. The handshake ends with the answering
// station identifying, and that audio is still crossing the caller's capture
// latency when the caller's event arrives, so the caller's busy latch is still
// up. A barrier released there does not produce a collision; it produces one
// station deferring behind the other, measured here at a second and a half.
//
// And the two payloads have to be the same length. Modulation is not free and
// it sits between Send and the keyer: a station with two frames to build took
// 800 ms to get from its Send to its key-up on this machine, against the
// ~200 ms its peer's audio needs to cross the capture latency and raise the
// busy latch. So unequal payloads make the later station defer, which is
// carrier sense working, not a collision.
//
// What follows is not RF collision. The bench is two cards joined by cables —
// one transmitter per direction, nothing summed — so neither signal damages
// the other. The damage is deafness: a keyed station discards everything its
// card captures, because on most interfaces its own signal leaks back in, so
// each end simply misses the frame the other sent underneath its own. What
// does reach it is the tail of that frame, arriving after unkey into a
// demodulator that was just reset, which is not a decodable frame at all.
// That is the physics the cable already has, and nothing special-cases it.
//
// So the assertion is recovery, not detection: nothing in the stack is
// supposed to notice a collision, and the acknowledgement machinery is
// supposed to carry both stations out of it.
//
// Both stations run the identical configuration, newStation's with nothing
// changed, and that is the finding this test carries rather than a
// convenience. There was once no randomised backoff after a failed ARQ
// attempt — only p-persistent carrier sense, whose 20 ms slot here (100 ms in
// the shipping default) cannot separate two stations by a frame's airtime. Two
// stations with the same retry clock therefore collided, waited the same
// timeout, and collided again: measured on this cable at five attempts,
// 40-70 ms apart every time, both sessions torn down with not one byte
// delivered. An earlier version of this test gave B a longer acknowledgement
// timeout than A and passed, which showed only that differing timers break
// the tie: the first station to retry does so while the other is still
// listening. The protocol breaks it itself now: before every retransmission
// of a data group arq waits a random time that the two ends of a session
// draw from opposite ends of half an acknowledgement timeout, listens while
// it waits, and sends the retransmission with the acknowledgement as it then
// stands (retryBackoff, hearOut and sendChunks' encode; SPEC §30.5.7). So the
// pair recovers without two operators' configurations having to differ.
//
// It did not always, and for three months the failure this test showed now
// and then was filed as a load flake. The stations' own logs, kept with a
// failing run's recordings since 2026-12-27, said otherwise. Until that day
// both ends drew one uniform backoff over the whole span, the retransmission
// repeated the acknowledgement of its first attempt, and the backoff was
// slept through. Two things followed, both measured:
//
// A retry collided again when the two draws put the stations within about
// 0.15 to 0.2 s of each other here, which is how long one station's key-up
// takes to raise the other's busy latch through 100 ms of capture latency
// and a chunk of quantisation, with this harness's 20 ms TXDelay. And the
// first round that did not collide never finished the job for both: the two
// acknowledgements are the same bytes, since each station has received
// exactly one frame, and the radio's own-echo ledger discards the one that
// arrives just after its twin was sent (radio.echoWindowSeconds).
//
// Before and after, on this test as it stands (Retries 4, 20 ms TXDelay and
// slot), 150 runs of each taken in turn one at a time on 2026-12-28, 00:24
// to 01:49 UTC, load average 3.4 to 15.4, the "before" build being this
// tree at 52c9459:
//
//	before  148 passed, 0 failed, 2 skipped (no collision). Retries that
//	        collided again: 48 of 196. Both transfers done in 11.3 s
//	        (median), 20.3 s at most; 2 to 5 data frames per station.
//	after   149 passed, 0 failed, 1 skipped. Retries that collided again:
//	        0 of 149. Done in 7.1 s (median), 7.4 s at most; 2 data frames
//	        per station in every run, the collided one and one more.
//
// "After" there drew late at the same end for a whole session. The end now
// changes from one retransmission to the next (see retryBackoff for why,
// and backoffRound for what it is counted by), and 60 more runs of
// that build, 03:15 to 03:29 UTC with the load average at 3.1 to 5.5, gave the
// same: 60 passed, no retry collided again, 7.1 s, 2 data frames per station.
// So did 40 of the build that also moves the late quarter with the lead,
// which at this harness's 20 ms it does not: 40 passed, 7.2 s. And 40 of
// the build that counts the end from the last frame heard and waits after
// its own selective reject, neither of which one frame each way reaches
// (2026-12-28, 08:29 to 10:18 UTC, load average 2.6 to 7.7): 40 passed, one
// collision in each, 7.2 s (6.9 to 7.4), 2 data frames per station.
//
// Neither build failed in 150, so those runs do not show a failure rate for
// either: none in 148 leaves anything up to about 2 % open, which is where
// the earlier estimate of one run in sixty to seventy sat (seen before that:
// 4 of 70 under added load, 1 of 34 and 2 of 34 in the October runs). What
// they show is the mechanism gone. A failure needed the first four attempts
// to collide and the fifth to have its acknowledgement discarded; before, 6
// of the 148 runs got as far as three collisions one after another, and
// after, none had a second.
//
// This harness flatters the old behaviour. At what `sterna run` ships, a
// station is deaf to the other's key-up for the 500 ms carrier it holds
// before modulating as well, about 0.7 s in all, and the same collision lost
// the session in 49 of 51 runs before and in none of 20 after:
// TestCollisionAtShippedDefaults, and docs/RELEASE-NOTES.md for every arm.
//
// The test still fails on a session that does not recover, deliberately. A
// retry-until-green would hide the lockstep it was written to catch. The
// failure message counts the collisions the exchange began with: a second
// one is now itself the thing to explain.
func TestSimultaneousTransmitBothRecover(t *testing.T) {
	if testing.Short() {
		t.Skip("a collision and both stations' recovery from it, in real-time audio")
	}
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	// Both stations on the identical default configuration, which is the
	// case that mattered and the case that used to fail. An earlier version
	// of this test gave B a longer acknowledgement timer, and it passed —
	// but the tie-break was then a configuration difference rather than
	// anything the protocol supplied, so two stations out of the box still
	// could not recover from calling each other at once.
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
	b.await(t, arq.EventConnected, 20*time.Second)
	a.waitClear(t, 20*time.Second)
	b.waitClear(t, 20*time.Second)

	chunk := a.modem.MaxPayload() - dataFrameOverhead(t)
	toB := payloadOf(chunk, 'X')
	toA := payloadOf(chunk, 'Y')

	type outcome struct {
		who string
		err error
	}
	done := make(chan outcome, 2)
	release := make(chan struct{})
	send := func(s *station, data []byte) {
		go func() {
			<-release
			done <- outcome{s.call, s.sess.Send(data)}
		}()
	}
	send(a, toB)
	send(b, toA)

	// Both sessions are parked at their select, so each request is taken the
	// moment it is posted and the two stacks walk down to their keyers
	// together.
	began := time.Now()
	close(release)

	// A stall detector, not a performance bound. The two stations carry the
	// same retry budget: four times what a frame's first attempt cost (Retries
	// is 4 here), which is about three frame airtimes, one on the air and an
	// acknowledgement timeout of two more, and then one last attempt. That
	// fits inside this with room to spare, so the deadline can only fire on a
	// wedge; where the link genuinely gives up, the session's own error is the
	// better failure message and it has to arrive first.
	budget := 60 * a.modem.FrameDuration(a.modem.MaxPayload())
	for i := 0; i < 2; i++ {
		select {
		case got := <-done:
			if got.err != nil {
				requireQuiet(t, c)
				t.Fatalf("%s did not recover from the collision: %v\n%s\n%s\n%s",
					got.who, got.err, collisionStory(began, a, b), a.diagnose(), b.diagnose())
			}
		case <-time.After(budget):
			requireQuiet(t, c)
			t.Fatalf("only %d of the two transfers finished within %v\n%s\n%s\n%s",
				i, budget, collisionStory(began, a, b), a.diagnose(), b.diagnose())
		}
	}

	// The counter-example guard, and it skips rather than fails.
	//
	// Whether the two stations actually collide is a race between their
	// independent p-persistent draws and the ~220 ms an audio front needs to
	// cross the capture latency and raise the peer's busy latch. On a busy
	// machine — or on the Raspberry Pi this project targets — the skew
	// widens past that and the later station defers instead, which is
	// carrier sense working exactly as designed. Measured: at GOMAXPROCS=2
	// under -race that happens about one run in eleven, and the transfers
	// still complete byte-exact. A run that never collided has nothing to
	// say about recovery from a collision; it is not a failure.
	//
	// The threshold is most of a frame's airtime rather than a flat margin.
	// A designed collision here overlaps for essentially the whole
	// transmission; a couple of hundred milliseconds is also what two
	// *deferring* stations can show when their payload lengths differ, so a
	// low bar would wave through the very case the guard exists to exclude.
	ov := overlap(began, a.keyer.spans(), b.keyer.spans())
	if want := 3 * a.modem.FrameDuration(a.modem.MaxPayload()) / 4; ov < want {
		t.Skipf("the two transmitters were keyed together for only %v of a wanted "+
			"%v: this machine deferred instead of colliding, so the run proves "+
			"nothing about recovery", ov.Round(time.Millisecond), want.Round(time.Millisecond))
	}

	requireQuiet(t, c)

	if got := b.events.received(); !bytes.Equal(got, toB) {
		t.Errorf("B received %d bytes, not A's %d, byte-exact", len(got), len(toB))
	}
	if got := a.events.received(); !bytes.Equal(got, toA) {
		t.Errorf("A received %d bytes, not B's %d, byte-exact", len(got), len(toA))
	}

	// A collision must cost airtime, never the link. The zombie was a session
	// left standing after a send failed; this is the opposite requirement, and
	// both ends have to meet it.
	for _, s := range []*station{a, b} {
		if st := s.sess.State(); st != arq.StateConnected {
			t.Errorf("%s came out of the collision in state %s: it survived the "+
				"physics but not the recovery", s.call, st)
		}
	}

	t.Logf("transmitters keyed together for %v, collisions before the first clear round: %d; both transfers recovered in %v, "+
		"costing %d data frames from A and %d from B",
		ov.Round(time.Millisecond), collisions(began, a, b),
		time.Since(began).Round(time.Millisecond),
		c.Tap(AtoB).Count(wire.TypeData), c.Tap(BtoA).Count(wire.TypeData))
}

// collisions counts the collisions the exchange began with: a's data
// transmissions since a moment, in order, up to the first that was not keyed
// together with one of b's. A clear round ends the count, so a later
// collision is not added to it; collisionStory classifies on an unbroken
// run and would be wrong about a sum.
func collisions(since time.Time, a, b *station) int {
	need := a.modem.FrameDuration(a.modem.MaxPayload()) / 2
	return leadingCollisions(since, need, a.keyer.spans(), b.keyer.spans())
}

// leadingCollisions is collisions on bare spans. need is half a data frame's
// airtime and does two jobs. A transmission shorter than it is not a data
// frame (an acknowledgement, an identification) and is passed over, neither
// counted nor ending the run. A data transmission counts as a collision when
// it was keyed together with one of y's for at least that long: half, not
// the three quarters the guard in the test wants of the designed collision,
// because a retry that collides again can have its start up to about 0.2 s
// from the other's and so overlap for as little as 0.8 of a frame.
func leadingCollisions(since time.Time, need time.Duration, x, y []txSpan) int {
	n := 0
	for _, p := range x {
		if !p.end.After(since) || p.end.Sub(p.start) < need {
			continue
		}
		if overlap(since, []txSpan{p}, y) < need {
			break
		}
		n++
	}
	return n
}

// collisionStory says how many times the two stations transmitted over each
// other before their first clear round, and what that count means, for a
// failure message.
//
// A failed recovery is one of two very different things and the count is
// what separates them. The two ends of a session draw their backoff from
// opposite ends of the span, at least a quarter of the acknowledgement
// timeout apart, so the retransmissions after the designed collision should
// not collide: over 149 runs on 2026-12-28 none did. Two or more collisions
// from the start means they did, and the two "no acknowledgement;
// retransmitting" lines in stations.log say what each drew and when. One
// means the stations got clear of each other and the link was lost anyway,
// which the backoff does not explain and somebody should look at.
func collisionStory(since time.Time, a, b *station) string {
	n := collisions(since, a, b)
	what := "the designed one alone, so the stations got clear of each other " +
		"and the link was lost anyway: read stations.log"
	if n >= 2 {
		what = "more than the designed one: the retransmissions collided again, " +
			"although the two ends of a session draw their backoff from opposite " +
			"ends of the span (arq retryBackoff). The backoff each drew is in the " +
			"\"no acknowledgement; retransmitting\" lines of stations.log"
	}
	return fmt.Sprintf("  collisions before the first clear round, the two stations "+
		"transmitting over each other: %d. That is %s", n, what)
}

// overlap is the longest stretch during which a span from each list was live
// at once, ignoring anything that finished before since. Overlapping key-ups
// are the machine-checkable form of "both stations transmitted at the same
// time", which no counter and no event can show.
func overlap(since time.Time, x, y []txSpan) time.Duration {
	var worst time.Duration
	for _, p := range x {
		if !p.end.After(since) {
			continue
		}
		for _, q := range y {
			if !q.end.After(since) {
				continue
			}
			lo, hi := p.start, p.end
			if q.start.After(lo) {
				lo = q.start
			}
			if q.end.Before(hi) {
				hi = q.end
			}
			if d := hi.Sub(lo); d > worst {
				worst = d
			}
		}
	}
	return worst
}

// The count the failure message classifies on is the run of collisions the
// exchange began with and not every collision in it. Hand-built spans, since
// which of the two a live run produces is up to the backoff's dice: a data
// frame of 1 s, so half is 500 ms, and acknowledgements of 200 ms.
func TestLeadingCollisionsStopAtTheFirstClearRound(t *testing.T) {
	t0 := time.Now()
	const need = 500 * time.Millisecond
	at := func(startMS, lengthMS int) txSpan {
		start := t0.Add(time.Duration(startMS) * time.Millisecond)
		return txSpan{start: start, end: start.Add(time.Duration(lengthMS) * time.Millisecond)}
	}
	for _, tc := range []struct {
		name string
		x, y []txSpan
		want int
	}{
		{"nothing sent", nil, nil, 0},
		{"deferred, never collided",
			[]txSpan{at(0, 1000)}, []txSpan{at(1100, 1000)}, 0},
		{"one collision, then clear",
			[]txSpan{at(0, 1000), at(3000, 1000)},
			[]txSpan{at(50, 1000), at(4500, 1000)}, 1},
		{"four one after another",
			[]txSpan{at(0, 1000), at(3000, 1000), at(6000, 1000), at(9000, 1000)},
			[]txSpan{at(50, 1000), at(3100, 1000), at(6200, 1000), at(8900, 1000)}, 4},
		{"a clear round between two collisions ends the count at one",
			[]txSpan{at(0, 1000), at(3000, 1000), at(6000, 1000)},
			[]txSpan{at(50, 1000), at(4500, 1000), at(6100, 1000)}, 1},
		{"a clear first round is none, whatever follows",
			[]txSpan{at(0, 1000), at(3000, 1000)},
			[]txSpan{at(1500, 1000), at(3100, 1000)}, 0},
		{"an acknowledgement between two collisions neither counts nor ends them",
			[]txSpan{at(0, 1000), at(1500, 200), at(3000, 1000)},
			[]txSpan{at(50, 1000), at(3100, 1000)}, 2},
		{"an acknowledgement sent over a data frame is not a collision",
			[]txSpan{at(0, 200), at(3000, 1000)},
			[]txSpan{at(0, 1000), at(4500, 1000)}, 0},
		{"an overlap of under half a frame is a clear round",
			[]txSpan{at(0, 1000), at(3000, 1000)},
			[]txSpan{at(50, 1000), at(3600, 1000)}, 1},
		{"what finished before the moment is not looked at",
			[]txSpan{at(-2000, 1000), at(0, 1000)},
			[]txSpan{at(-1950, 1000), at(1500, 1000)}, 0},
	} {
		if got := leadingCollisions(t0, need, tc.x, tc.y); got != tc.want {
			t.Errorf("%s: counted %d, want %d", tc.name, got, tc.want)
		}
	}
}
