package arq

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/wire"
)

// A probe result is a statement about one station's receiver: the verdict on
// the path to it, the profile suggested for it, the PROBE line the host is
// given under its callsign. A PONG addressed to this station by any other is
// not that statement, however well it decodes, and it does not take hostility
// to produce one: the answer of the station probed a moment ago, held back by
// its carrier sense, arrives during the wait for the next. Taken for the
// answer, it is a wrong measurement under the right name, where the rule is
// silence.
//
// The far end of the channel is the test: it hears each PING and decides who
// answers it. The two stations report different carrier ranges, so whose
// measurement came back can be read off the result.

// strangerProbe is a probing station with the far end left to the test, and
// the PONG of a station with the given callsign and carrier range.
func strangerProbe(t *testing.T, wait, deadline time.Duration) (caller *station, far *endpoint, pong func(src string, carLo int) []byte) {
	t.Helper()
	ea, eb, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	sess, err := New(cfg, newProbeStation(ea))
	if err != nil {
		t.Fatal(err)
	}
	// Before the run loop starts: they are fields, not configuration.
	sess.probeWait, sess.probeDeadline = wait, deadline
	pong = func(src string, carLo int) []byte {
		m, ok := probe.Measure(shapedSoundingAt(carLo, 57, func(int) (float64, float64) { return 22, 0 }))
		if !ok {
			t.Fatal("the test's sounding cannot be stated as a measurement")
		}
		val, err := probe.EncodePong(m)
		if err != nil {
			t.Fatal(err)
		}
		return encoded(t, &wire.Frame{Type: wire.TypePong, Version: wire.Version, Src: src, Dst: "SM0ABC",
			Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: val}}})
	}
	return runStation(t, sess), eb, pong
}

// answerPings has the far end transmit reply(n) for the n-th PING it hears,
// until the test ends.
func answerPings(t *testing.T, far *endpoint, reply func(n int) [][]byte) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for n := 0; ; {
			select {
			case <-done:
				return
			case raw := <-far.Frames():
				if f, err := wire.Decode(raw); err != nil || f.Type != wire.TypePing {
					continue
				}
				n++
				for _, r := range reply(n) {
					_ = far.Send(context.Background(), r)
				}
			}
		}
	}()
}

func TestAPongFromAnotherStationIsNotTheProbedStationsAnswer(t *testing.T) {
	const probed, stranger = 8, 22 // the first carrier each station reports

	// The stranger's answer first, the probed station's behind it: the first
	// does not end the wait, and the second is the result. The wait is long,
	// because the answer is what ends it.
	t.Run("the probed station's answer behind it is the one reported", func(t *testing.T) {
		caller, far, pong := strangerProbe(t, 20*time.Second, 30*time.Second)
		answerPings(t, far, func(int) [][]byte {
			return [][]byte{pong("K9XYZ", stranger), pong("w1aw", probed)}
		})
		out, err := caller.sess.Probe("W1AW")
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if out.M.CarLo != probed {
			t.Fatalf("the probe of W1AW returned a measurement from carrier %d up, which is K9XYZ's; "+
				"W1AW's starts at %d", out.M.CarLo, probed)
		}
		if out.Attempts != 1 {
			t.Errorf("%d attempts; the answer was behind the stranger's in the first wait", out.Attempts)
		}
		ev := caller.await(t, EventProbeResult, 5*time.Second)
		if ev.Probe == nil || ev.Probe.M.CarLo != probed || ev.Probe.Profile != "dataport" || !wire.SameCall(ev.Peer, "W1AW") {
			t.Fatalf("the host was given %+v for %q; want W1AW's measurement, on dataport", ev.Probe, ev.Peer)
		}
	})

	// Nobody but the stranger answers, every time. The probed station did not
	// answer, and that is what the operator is told: no result, under any
	// name.
	t.Run("alone it is no answer at all", func(t *testing.T) {
		caller, far, pong := strangerProbe(t, 300*time.Millisecond, 10*time.Second)
		answerPings(t, far, func(int) [][]byte { return [][]byte{pong("K9XYZ", stranger)} })

		out, err := caller.sess.Probe("W1AW")
		if err == nil {
			t.Fatalf("the probe of W1AW succeeded on K9XYZ's answer alone: a measurement from carrier %d up", out.M.CarLo)
		}
		if !strings.Contains(err.Error(), "did not answer") {
			t.Fatalf("Probe: %v; want W1AW reported as not answering", err)
		}
		if out.Attempts != probe.MaxAttempts {
			t.Errorf("%d attempts; a stranger's answer is not a reason to stop asking, nor to ask more than %d times",
				out.Attempts, probe.MaxAttempts)
		}
		for _, ev := range eventsSoFar(caller) {
			if ev.Kind == EventProbeResult {
				t.Fatalf("the host was given a probe result for %q: %+v", ev.Peer, ev.Probe)
			}
		}
	})
}
