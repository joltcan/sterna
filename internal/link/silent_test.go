package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// T6. The bench observation this harness could not have been designed
// without: one station's log says it replied, and the other station's capture
// level never left its noise floor. That is a rig or wiring datum, not a
// decode one, and telling the two apart is the difference between chasing the
// modem and checking a cable.
//
// The cable can produce it exactly — kill one direction's gain mid-session —
// and the harness can then prove which kind of failure it is, machine-checked
// rather than eyeballed: the transmitting end keyed and put frames on its own
// timeline, while the receiving end heard nothing above its squelch
// threshold. A decode failure looks completely different: the audio arrives.
func TestSilentAckPathShowsAtTheCaptureLevel(t *testing.T) {
	if testing.Short() {
		t.Skip("a full session plus a retry budget of real-time audio")
	}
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
	if err := a.sess.Send(payloadOf(200, 'A')); err != nil {
		t.Fatalf("the healthy send failed: %v\n%s", err, a.diagnose())
	}

	// Cut B's transmit path to A. B is unaware: it hears A perfectly, decodes,
	// and answers into a wire that goes nowhere.
	keysBefore, _ := b.keyer.counts()
	c.Tap(BtoA).ResetMaxLevel()
	c.SetGain(BtoA, 0)

	err := a.sess.Send(payloadOf(200, 'D'))
	if err == nil {
		t.Fatalf("A's send succeeded with the return path dead\n%s\n%s",
			a.diagnose(), b.diagnose())
	}
	t.Logf("A gave up as it should: %v", err)

	// The discriminator, in three parts.
	//
	// One: B really did transmit. Its keyer counted key-ups, so "it says it
	// replied" is not a claim from a log, it is a count from the interface.
	keysAfter, _ := b.keyer.counts()
	if keysAfter <= keysBefore {
		t.Errorf("B never keyed while A was retrying (%d key-ups before, %d after): "+
			"this is not the silent-path case at all", keysBefore, keysAfter)
	}

	// Two: nothing arrived. A's end of the cable stayed at its noise floor,
	// well under the level that would have made its squelch call the channel
	// busy — the exact reading that pointed at the rig on the bench.
	_, threshold, _ := a.radio.Squelch()
	if peak := c.Tap(BtoA).MaxLevel(); peak >= threshold {
		t.Errorf("A heard %g on the dead path, at or above its %g busy threshold: "+
			"the path is not silent, so this test proves nothing", peak, threshold)
	} else {
		t.Logf("B keyed %d times; A's capture peaked at %g against a %g threshold",
			keysAfter-keysBefore, peak, threshold)
	}

	// Three: A drew the right conclusion. A link whose acknowledgements never
	// arrive is a dead link, and a dead link must not be left standing —
	// that is the lesson of the two-hour zombie.
	waitFor(t, 15*time.Second, "A to tear down the unacknowledged session",
		func() bool { return a.sess.State() != arq.StateConnected }, a.diagnose)

	requireQuiet(t, c)
}
