package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A station that dropped its side of a session without a teardown and calls
// again gets back in, over the real waveform, carrier sense and lead: the far
// end asks whether anybody is still in the old session, hears nothing, and
// takes the next CONNECT. The log line is what that costs the caller; before
// the question it was one exchange.
func TestAStationThatDroppedItsSideGetsBackIn(t *testing.T) {
	requireRealtime(t, shippedMode, 0)
	c := benchCable(t, func(cfg *Config) { cfg.Profile = ofdm.AnyRadio })
	evidenceOnFailure(t, c)
	ctx := testCtx(t)
	// As shipped, because the cost is made of the timings.
	a := newStationOn(t, "TESTA", shippedMode, ofdm.AnyRadio, c.A(), shippedStation, false)
	b := newStationOn(t, "TESTB", shippedMode, ofdm.AnyRadio, c.B(), shippedStation, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)
	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	b.await(t, arq.EventConnected, 20*time.Second)
	old := b.sess.SessionID()

	if err := a.sess.Abort(); err != nil { // no DISC: the far end is not told
		t.Fatal(err)
	}
	b.waitClear(t, 10*time.Second)
	if b.sess.State() != arq.StateConnected {
		t.Fatalf("the far end is %s after an abort it was not told of", b.sess.State())
	}
	began := time.Now()
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("a station that dropped its side could not get back in: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
	}
	t.Logf("back in after %s", time.Since(began).Round(10*time.Millisecond))
	if id := b.sess.SessionID(); id == old || id != a.sess.SessionID() {
		t.Errorf("the far end is in session %#x and the caller in %#x; the old one was %#x", id, a.sess.SessionID(), old)
	}
}
