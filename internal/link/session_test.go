package link

import (
	"bytes"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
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
	//
	// Looked for again on 2026-12-27 and not found: 110 runs of this test
	// that finished under load without a dropped chunk (race build, twelve
	// and twenty-four busy loops, eight and twelve copies at once), no miss.
	// Both sightings are from 2026-08-07 or before, the day the harness and
	// the paragraph above were committed, against a receiver that has had
	// fifty-odd changes since; tap.go's code is as it was that day (one
	// import-path rename on 2026-09-04). What can be ruled out from the
	// code: the tap cannot be starved or overrun. It keeps every chunk the
	// mixer assembles and decodes them later on the caller's goroutine, so
	// there is no drop to count, and a miss is its receiver not decoding
	// audio it was given whole. So the two sightings left nothing to
	// examine, and that is what tapMissed changes: the next one keeps its
	// recordings and has them decoded again at once, two ways.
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
		tapMissed(t, c, AtoB)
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
		tapMissed(t, c, BtoA)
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

// tapMissed is what a tap miss leaves behind, since it does not fail the
// test: the run's evidence is kept, and the direction's recording is decoded
// again two ways, each answering a different question.
//
// replayDecode feeds a new receiver the whole recording from sample 0. That
// is what the tap's own receiver was fed, to the sample, cut into chunks at
// slightly different places, so the new receiver reaches the same state the
// tap's had reached at the missed frame. It says whether the miss is
// reproducible from the recording, and nothing about why: if this one hears
// the frame, the miss depended on where the chunks fell or was not
// deterministic at all.
//
// lateDecode gives every transmission in the recording a receiver that has
// heard nothing before the silence in front of it, as a station's has after
// a transmission of its own. If that hears the frame where the replay does
// not, the miss depends on what the receiver had heard before, and the saved
// capture is a fixture for the modem. If neither hears it, the frame is not
// decodable from what the card heard, however the session came by it.
func tapMissed(t *testing.T, c *Cable, d Dir) {
	t.Helper()
	keepEvidence(t)
	file := map[End]string{EndA: "a", EndB: "b"}[d.rxEnd()] + "_capture.wav"
	replay, err := replayDecode(c, d)
	if err != nil {
		t.Logf("could not decode %s again: %v", file, err)
		return
	}
	late, bursts, err := lateDecode(c, d)
	if err != nil {
		t.Logf("could not decode %s again: %v", file, err)
		return
	}
	t.Logf("%s, kept with this run's evidence, decoded again: a new receiver "+
		"from sample 0 hears: %s; a new receiver for each of its %d transmissions, "+
		"started in the silence before it, hears: %s",
		file, frameStory(replay), bursts, frameStory(late))
}

// heardBy copies everything one direction's receiving card has heard so far.
func heardBy(c *Cable, d Dir) []int16 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int16(nil), c.evCap[d.rxEnd()]...)
}

// decodeSpan runs heard[from:to] through a new monitor receiver on the
// cable's profile, in chunks of the cable's size, and stamps each frame with
// its place in the whole recording.
func decodeSpan(c *Cable, heard []int16, from, to int) ([]TapFrame, error) {
	rx, err := newTapReceiver(c.prof)
	if err != nil {
		return nil, err
	}
	tap := newTap(rx)
	for off := from; off < to; off += c.chunk {
		end := min(off+c.chunk, to)
		tap.observe(heard[off:end], sampleDuration(int64(end)))
	}
	return tap.Frames(), nil
}

// replayDecode runs the whole of one direction's recording through one new
// receiver. See tapMissed for what its answer does and does not mean.
func replayDecode(c *Cable, d Dir) ([]TapFrame, error) {
	heard := heardBy(c, d)
	return decodeSpan(c, heard, 0, len(heard))
}

// lateDecode gives each transmission in one direction's recording a new
// receiver of its own, and also reports how many transmissions it found.
//
// The transmissions are found in the recording itself, by level, and not
// taken from the sender's play timeline: the recording is in the receiving
// end's clock domain and behind the path's delay, and a start computed
// across those would be a guess where this is a measurement. A 10 ms block
// is part of a transmission when its peak is within 18 dB of the
// recording's, which no converter floor a session test sets comes near, and
// a pause of under 50 ms does not end one.
//
// Each receiver starts half a second before its transmission, or halfway
// back to the one before when they are closer than a second, and runs until
// the next receiver starts, so every sample after the first start is heard
// by exactly one of them.
func lateDecode(c *Cable, d Dir) ([]TapFrame, int, error) {
	heard := heardBy(c, d)
	const (
		block = audio.SampleRate / 100
		pause = 5 // blocks
		lead  = audio.SampleRate / 2
	)
	blockPeak := func(i int) int {
		pk := 0
		for _, v := range heard[i*block : min((i+1)*block, len(heard))] {
			pk = max(pk, int(v), -int(v))
		}
		return pk
	}
	blocks := (len(heard) + block - 1) / block
	top := 0
	for i := 0; i < blocks; i++ {
		top = max(top, blockPeak(i))
	}
	type span struct{ start, end int }
	var bursts []span
	quiet := pause
	for i := 0; i < blocks; i++ {
		if top == 0 || blockPeak(i) < top/8 {
			quiet++
			continue
		}
		if quiet >= pause {
			bursts = append(bursts, span{start: i * block})
		}
		bursts[len(bursts)-1].end = min((i+1)*block, len(heard))
		quiet = 0
	}

	var frames []TapFrame
	starts := make([]int, len(bursts)+1)
	starts[len(bursts)] = len(heard)
	for i, b := range bursts {
		before := b.start
		if i > 0 {
			before = (b.start - bursts[i-1].end) / 2
		}
		starts[i] = b.start - min(lead, before)
	}
	for i := range bursts {
		got, err := decodeSpan(c, heard, starts[i], starts[i+1])
		if err != nil {
			return nil, 0, err
		}
		frames = append(frames, got...)
	}
	return frames, len(bursts), nil
}

// Both second opinions have to be worth having. Over a healthy session's
// recording each must hear what the live tap heard, or its verdict on a miss
// would mean nothing.
//
// For the replay that is a check of the helper and little more: it is fed
// what the tap was fed. For the late start it is a claim about the modem
// that could be false, that a receiver which has heard half a second of
// floor, or less, decodes the transmission that follows as a receiver that
// has been listening all along does. If this fails on the late start alone
// the helper's lead-in is too short for the receiver, and tapMissed's second
// answer cannot be read until that is known.
func TestDecodingAgainHearsWhatTheTapHeard(t *testing.T) {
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
	// Data both ways and a disconnect, so each side's recording holds
	// several transmissions of different lengths and the late start has
	// gaps of a turnaround, not only the silence before a first call.
	toB, toA := payloadOf(200, 'A'), payloadOf(200, 'B')
	if err := a.sess.Send(toB); err != nil {
		t.Fatalf("A send: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	if err := b.sess.Send(toA); err != nil {
		t.Fatalf("B send: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	waitFor(t, 30*time.Second, "both 200-byte transfers",
		func() bool {
			return len(b.events.received()) >= len(toB) && len(a.events.received()) >= len(toA)
		},
		func() string { return a.diagnose() + "\n" + b.diagnose() })
	if err := a.sess.Disconnect(); err != nil {
		t.Errorf("disconnect: %v", err)
	}
	a.await(t, arq.EventDisconnected, 20*time.Second)
	b.await(t, arq.EventDisconnected, 20*time.Second)
	// Let the last transmission finish, so every receiver is asked about
	// the same finished audio.
	a.waitClear(t, 20*time.Second)
	b.waitClear(t, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	requireQuiet(t, c)

	for _, d := range []Dir{AtoB, BtoA} {
		replay, err := replayDecode(c, d)
		if err != nil {
			t.Fatal(err)
		}
		late, bursts, err := lateDecode(c, d)
		if err != nil {
			t.Fatal(err)
		}
		// The live tap is asked last, so it has heard at least as much.
		live := frameStory(c.Tap(d).Frames())
		if len(replay) == 0 {
			t.Errorf("%s side: nothing heard, so nothing compared", d.rxEnd())
		}
		if got := frameStory(replay); got != live {
			t.Errorf("%s side: a new receiver from sample 0 heard %q where the live tap heard %q",
				d.rxEnd(), got, live)
		}
		if got := frameStory(late); got != live {
			t.Errorf("%s side: a new receiver for each of the %d transmissions heard %q "+
				"where the live tap heard %q", d.rxEnd(), bursts, got, live)
		}
		t.Logf("%s side: %d transmissions; live tap, replay and late start all hear: %s",
			d.rxEnd(), bursts, live)
	}
}
