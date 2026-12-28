package link

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// shippedStation is the mut that undoes what newStation shortens for speed, so
// the two stations run what `sterna run` runs with no flags: the radio
// package's own TXDelay, TXTail and slot, arq's Retries and AckTimeout, rate
// control on, and (the caller's mode argument) the QAM16-3/4 ceiling. What is
// still the harness's: the fixed busy threshold of an unmeasured station, and
// the cable's 100 ms capture latency.
func shippedStation(r *radio.Config, a *arq.Config, _ *ofdm.Waveform) {
	d := radio.DefaultConfig()
	r.TXDelay, r.TXTail, r.SlotTime = d.TXDelay, d.TXTail, d.SlotTime
	a.Retries = arq.DefaultConfig().Retries
	a.Adapt = true
	// newStation derives a timeout from the frame when it finds the default
	// here, which is the one thing this must not let it do. A nanosecond over
	// is the shipped four seconds to everything that reads it.
	a.AckTimeout = arq.DefaultConfig().AckTimeout + time.Nanosecond
}

// shippedMode is the ceiling `sterna run` ships (-mode's default).
const shippedMode = "QAM16-3/4"

// TestCollisionAtShippedDefaults is TestSimultaneousTransmitBothRecover's
// collision with nothing shortened, as a measurement and not a gate: it runs
// only when LINK_COLLISION_MEASURE is set, never fails on what the protocol
// did, and prints one line per run for a loop to collect. That line is where
// the collision figures in docs/RELEASE-NOTES.md come from.
//
//	LINK_COLLISION_MEASURE=1 go test -count=1 -v -run TestCollisionAtShippedDefaults ./internal/link
//
// The fields: outcome (ok, lost when a transfer gave up, stall, nocollision
// when the machine made one station defer, overrun when the machine fell
// behind and the run measured that); collisions, the run the exchange began
// with including the designed one, so collisions-1 retries collided again;
// dataA and dataB, each station's data transmissions (attempts); swallowed,
// how many stations discarded a frame of the PEER's as their own echo (the
// cable carries no path from a station's transmitter to its own receiver, so
// every such discard here is a peer's frame); and recovered, from the release
// of the two Sends to both having returned. LINK_COLLISION_LOGDIR, if set,
// receives each run's stations.log, LINK_COLLISION_TXDELAY (a duration)
// replaces the shipped TXDelay at both stations, and LINK_COLLISION_STAGGER
// (a duration) releases B's send that much after A's.
//
// Two more make the stations unlike each other, which is what the rule that
// keeps their retransmissions apart (arq's retryBackoff) cannot see:
// LINK_COLLISION_TXDELAY_B (a duration) is B's TXDelay alone, and
// LINK_COLLISION_CHUNKS_A (a count) makes A's send that many frames to B's
// one, so that B hears the end of A's group, asks for the rest with a SREJ,
// and the two stations' timeouts no longer run out together.
func TestCollisionAtShippedDefaults(t *testing.T) {
	if os.Getenv("LINK_COLLISION_MEASURE") == "" {
		t.Skip("a measurement, not a gate: set LINK_COLLISION_MEASURE=1")
	}
	requireRealtime(t, shippedMode, 0)
	c := benchCable(t, nil)
	ctx := testCtx(t)
	said := stationLogFor(t)

	// The one thing that may differ from the shipped defaults, and only when
	// asked: the carrier held before modulation, which the session lengthens
	// by itself for a peer that misses replies (arq.LeadStretcher), and which
	// is most of how long a station is deaf to the other's key-up.
	tune := shippedStation
	if v := os.Getenv("LINK_COLLISION_TXDELAY"); v != "" {
		lead, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("LINK_COLLISION_TXDELAY: %v", err)
		}
		tune = func(r *radio.Config, a *arq.Config, w *ofdm.Waveform) {
			shippedStation(r, a, w)
			r.TXDelay = lead
		}
	}
	tuneB := tune
	if v := os.Getenv("LINK_COLLISION_TXDELAY_B"); v != "" {
		lead, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("LINK_COLLISION_TXDELAY_B: %v", err)
		}
		tuneB = func(r *radio.Config, a *arq.Config, w *ofdm.Waveform) {
			shippedStation(r, a, w)
			r.TXDelay = lead
		}
	}
	a := newStation(t, "TESTA", shippedMode, c.A(), tune, false)
	b := newStation(t, "TESTB", shippedMode, c.B(), tuneB, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	a.await(t, arq.EventConnected, 60*time.Second)
	b.await(t, arq.EventConnected, 60*time.Second)
	a.waitClear(t, 20*time.Second)
	b.waitClear(t, 20*time.Second)

	// One frame each at the rung a session opens at, and the same length, for
	// the reason given at TestSimultaneousTransmitBothRecover.
	chunk, _ := a.radio.PayloadHint()
	chunk -= dataFrameOverhead(t)
	toB, toA := payloadOf(chunk, 'X'), payloadOf(chunk, 'Y')
	if v := os.Getenv("LINK_COLLISION_CHUNKS_A"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("LINK_COLLISION_CHUNKS_A: %q is not a count of frames", v)
		}
		toB = payloadOf(chunk*n, 'X')
	}

	type outcome struct {
		who string
		err error
	}
	done := make(chan outcome, 2)
	release := make(chan struct{})
	// LINK_COLLISION_STAGGER holds B's send back by that long. Released
	// together, the two stations key within a carrier-sense slot or two of
	// each other; a collision can as well begin anywhere in the time a
	// station is deaf to the other's key-up, and how far apart the two
	// keyed is how far apart their timeouts then run out.
	var stagger time.Duration
	if v := os.Getenv("LINK_COLLISION_STAGGER"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("LINK_COLLISION_STAGGER: %v", err)
		}
		stagger = d
	}
	for _, p := range []struct {
		s    *station
		data []byte
		hold time.Duration
	}{{a, toB, 0}, {b, toA, stagger}} {
		go func() {
			<-release
			time.Sleep(p.hold)
			done <- outcome{p.s.call, p.s.sess.Send(p.data)}
		}()
	}
	// Taken now: rate control steps down on every unanswered attempt, so the
	// modem's idea of a frame is a different one by the end. A retry is never
	// shorter than the first attempt, and an acknowledgement or an
	// identification is well under half of it.
	frame := a.radio.LeadTime() + a.modem.FrameDuration(chunk+dataFrameOverhead(t))
	began := time.Now()
	close(release)

	result := "ok"
	// A stall detector only: six attempts of a frame, a four-second wait and
	// up to two seconds of backoff are under a minute.
	stall := time.After(3 * time.Minute)
	for i := 0; i < 2 && result != "stall"; i++ {
		select {
		case got := <-done:
			if got.err != nil {
				result = "lost"
			}
		case <-stall:
			result = "stall"
		}
	}
	recovered := time.Since(began)

	if ov := overlap(began, a.keyer.spans(), b.keyer.spans()); ov < 3*frame/4-stagger {
		result = "nocollision"
	}
	if ov := c.Stats().Overruns; ov[EndA] != 0 || ov[EndB] != 0 {
		result = "overrun"
	}
	if result == "ok" {
		if !bytes.Equal(b.events.received(), toB) || !bytes.Equal(a.events.received(), toA) {
			result = "corrupt"
		}
	}

	dataSpans := func(s *station) int {
		n := 0
		for _, p := range s.keyer.spans() {
			if p.end.After(began) && p.end.Sub(p.start) >= 3*frame/4 {
				n++
			}
		}
		return n
	}
	said.mu.Lock()
	log := said.buf.String()
	said.mu.Unlock()
	swallowed := strings.Count(log, "demodulated its own transmission")
	if dir := os.Getenv("LINK_COLLISION_LOGDIR"); dir != "" {
		name := fmt.Sprintf("%s-%d.log", time.Now().UTC().Format("20060102T150405.000"), os.Getpid())
		if err := said.save(filepath.Join(dir, name), c); err != nil {
			t.Logf("saving the station log: %v", err)
		}
	}
	// Printed and not t.Logf'd, so a loop reading stdout gets it without -v.
	fmt.Printf("COLLISION outcome=%s collisions=%d dataA=%d dataB=%d swallowed=%d recovered=%.1fs frame=%.2fs late=%d\n",
		result, shippedCollisions(began, frame, a.keyer.spans(), b.keyer.spans()),
		dataSpans(a), dataSpans(b), swallowed, recovered.Seconds(), frame.Seconds(), c.Stats().LateTicks)
}

// shippedCollisions is leadingCollisions with the two thresholds apart, which
// a half-second lead needs: an acknowledgement's key-up is then longer than
// half a data frame's, so "is a data transmission" is three quarters of the
// first attempt's key-up, and "collided" is a quarter of it keyed together
// with any transmission of the other station's.
func shippedCollisions(since time.Time, frame time.Duration, x, y []txSpan) int {
	n := 0
	for _, p := range x {
		if !p.end.After(since) || p.end.Sub(p.start) < 3*frame/4 {
			continue
		}
		if overlap(since, []txSpan{p}, y) < frame/4 {
			break
		}
		n++
	}
	return n
}
