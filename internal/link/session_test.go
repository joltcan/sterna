package link

import (
	"bytes"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/wire"
)

// The mode session tests use unless they are about long frames. Short frames
// keep the wall clock down, and the harness measures sessions, not waveforms.
const sessionMode = "QPSK-3/4"

// T1. Before any station can be believed about anything, the squelch has to
// learn the cable's floor the way it learns a card's — this is the harness's
// own foundation, and it is where a floor generated only during transmissions
// would show up as a station that is either permanently deaf or permanently
// blind, the two failure modes the measured squelch was built for.
func TestSquelchLearnsTheCableFloor(t *testing.T) {
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newStation(t, "TESTA", sessionMode, c.A(), nil, true)
	b := newStation(t, "TESTB", sessionMode, c.B(), nil, true)
	c.Start(ctx)

	// Unmeasured means busy: the safe direction, and the reason a test that
	// transmits too early blocks on its own carrier sense.
	//
	// Asserted on the squelch, which is where the rule is decided.
	// Radio.Busy() — what carrier sense actually consults — cannot be
	// asserted here, and that is a finding rather than a test limitation:
	// it reads a latch updated only on transitions by the capture loop, and
	// that latch's zero value is *clear*. Between Start and the first
	// capture chunk a station therefore reports a channel it has never
	// listened to as free. One chunk is 100 ms on this hardware, so the
	// window is small, but it fails open, and the whole point of the
	// measured squelch is that this particular thing fails closed.
	// Left for the maintainer: the interlocks are not ours to change.
	if _, _, ready := a.radio.Squelch(); ready {
		t.Error("A's squelch claimed to be ready before it had heard any audio")
	}

	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	floor, threshold, _ := a.radio.Squelch()
	if floor <= 0 {
		t.Fatalf("A learned a floor of %g; the endpoint noise is always on, so it cannot be zero", floor)
	}
	if threshold <= floor {
		t.Errorf("A's busy threshold %g is not above its floor %g", threshold, floor)
	}

	// A transmitting peer must read far above that threshold, or carrier
	// sense is blind — the fault that was live on real hardware in August
	// 2026, where the same signal read 0.32 on one card and 0.0074 on
	// another and one of them transmitted over its peer.
	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect through a learned threshold failed: %v\n%s\n%s",
			err, a.diagnose(), b.diagnose())
	}
	b.await(t, arq.EventConnected, 20*time.Second)

	if peak := c.Tap(AtoB).MaxLevel(); peak <= threshold {
		t.Errorf("B heard A's transmission at %g, at or below its own busy threshold %g: "+
			"carrier sense on this cable is blind", peak, threshold)
	}
	requireQuiet(t, c)
}

// T2, the keystone. Two full stacks, a real handshake, data both ways and a
// clean disconnect — through audio, squelch and carrier sense, with nothing
// faked between them. Everything else in this package is only believable if
// this passes, so it is deliberately the plainest test here.
func TestSessionOverTheCable(t *testing.T) {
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
	b.await(t, arq.EventConnected, 20*time.Second)

	toB := payloadOf(200, 'A')
	if err := a.sess.Send(toB); err != nil {
		t.Fatalf("A send: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	toA := payloadOf(200, 'B')
	if err := b.sess.Send(toA); err != nil {
		t.Fatalf("B send: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}

	waitFor(t, 30*time.Second, "B to receive A's 200 bytes",
		func() bool { return len(b.events.received()) >= len(toB) },
		func() string { return a.diagnose() + "\n" + b.diagnose() })
	waitFor(t, 30*time.Second, "A to receive B's 200 bytes",
		func() bool { return len(a.events.received()) >= len(toA) },
		func() string { return a.diagnose() + "\n" + b.diagnose() })

	if got := b.events.received(); !bytes.Equal(got, toB) {
		t.Errorf("B received %d bytes, not A's %d, byte-exact", len(got), len(toB))
	}
	if got := a.events.received(); !bytes.Equal(got, toA) {
		t.Errorf("A received %d bytes, not B's %d, byte-exact", len(got), len(toA))
	}

	if err := a.sess.Disconnect(); err != nil {
		t.Errorf("disconnect: %v", err)
	}
	a.await(t, arq.EventDisconnected, 20*time.Second)
	b.await(t, arq.EventDisconnected, 20*time.Second)

	// A starved run voids the tap assertions below, not only the data ones
	// above: a dropped capture chunk is a hole in the audio, and a frame
	// missing from that hole says nothing about the protocol. Seen live: 13
	// chunks dropped under whole-machine load and the CONNECT assertion
	// blamed the session.
	requireQuiet(t, c)

	// What a third receiver clipped onto the cable heard. Identification is
	// not optional and is not a courtesy: it must precede the first data
	// frame this station ever transmits.
	//
	// The tap is a monitor, not an oracle, and it is treated as one here. On
	// a loaded machine it has twice been seen to miss a frame that the
	// session plainly delivered — once B's CONNACK, once A's ID, both times
	// with every session-level assertion passing. The mechanism is not yet
	// understood (it does not reproduce running this test alone, only under
	// whole-package load), so a missing frame is reported and not counted as
	// a protocol failure: the ordering claim is made when the tap saw both
	// frames, and a tap that lost one is a harness datum worth a line in the
	// log. Recorded as an open harness question rather than papered over.
	// One snapshot, and every question answered from it. Reading Frames() and
	// then Count() asks a tap that is still recording two different questions
	// at two different instants: an ID arriving between the calls satisfied
	// heardID while being absent from the list the failure message printed,
	// and the test then reported "A sent data before identifying" against a
	// story with no ID in it at all. Seen once under whole-package load.
	// A false alarm about identification is worse than most: it is a licence
	// obligation, so it sends somebody hunting a compliance bug that is not
	// there.
	frames := c.Tap(AtoB).Frames()
	heardID := countIn(frames, wire.TypeID) > 0
	heardData := countIn(frames, wire.TypeData) > 0
	switch {
	case heardID && heardData && !sawBefore(frames, wire.TypeID, wire.TypeData):
		t.Errorf("A sent data before identifying; heard: %s", frameStory(frames))
	case !heardID || !heardData:
		t.Logf("the monitor tap missed a frame the session delivered "+
			"(id=%v data=%v); heard: %s — harness limitation, see the comment above",
			heardID, heardData, frameStory(frames))
	}
	for _, want := range []wire.Type{wire.TypeConnect, wire.TypeDisc} {
		if countIn(frames, want) == 0 {
			t.Errorf("no %v frame from A on the cable; heard: %s", want, frameStory(frames))
		}
	}
	if c.Tap(BtoA).Count(wire.TypeConnAck) == 0 {
		t.Logf("the monitor tap missed B's CONNACK; heard: %s — same harness "+
			"limitation, and the session connected regardless",
			frameStory(c.Tap(BtoA).Frames()))
	}

	if keys, unkeys := a.keyer.counts(); keys == 0 || keys != unkeys {
		t.Errorf("A keyed %d times and unkeyed %d: every transmission must end unkeyed", keys, unkeys)
	}
	requireQuiet(t, c)
}

func payloadOf(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i%251)
	}
	return b
}

// waitFor polls until cond holds, and prints what both stations believed when
// it does not. A session test that fails with only a deadline says nothing
// about which end went quiet, which is always the question.
func waitFor(t *testing.T, within time.Duration, what string, cond func() bool, diag func() string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s\n%s", within, what, diag())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sawBefore(frames []TapFrame, first, second wire.Type) bool {
	for _, f := range frames {
		switch f.Frame.Type {
		case first:
			return true
		case second:
			return false
		}
	}
	return false
}

// countIn counts one frame type within a snapshot, so a claim and the evidence
// printed beside it always describe the same instant.
func countIn(frames []TapFrame, want wire.Type) int {
	n := 0
	for _, f := range frames {
		if f.Frame.Type == want {
			n++
		}
	}
	return n
}

func frameStory(frames []TapFrame) string {
	if len(frames) == 0 {
		return "nothing at all"
	}
	out := ""
	for i, f := range frames {
		if i > 0 {
			out += " "
		}
		out += f.Frame.Type.String()
	}
	return out
}
