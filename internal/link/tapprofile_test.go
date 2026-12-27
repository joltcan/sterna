package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// The monitor tap has to hear a session on whatever profile the stations
// run, and for a long time it could not: its receiver was built on DataPort
// whatever the stations were built on, and a receiver of the wrong profile
// does not acquire a burst at all. So on any other profile the tap reported
// "nothing at all" for a session that connected, which reads exactly like
// two stations that never transmitted. AnyRadio is the sterna command's
// default profile, so the profile the tap was deaf to is the one stations
// actually run.
//
// DataPort is a case here too, so the default is pinned by the same
// assertions and not by the absence of a failure elsewhere.
func TestTapHearsASessionOnItsOwnProfile(t *testing.T) {
	if testing.Short() {
		t.Skip("three handshakes in real-time audio")
	}
	requireRealtime(t, sessionMode, 0)
	for _, prof := range []*ofdm.Profile{ofdm.AnyRadio, ofdm.DataPort, ofdm.DataPortWide} {
		t.Run(prof.Name(), func(t *testing.T) {
			c := benchCable(t, func(cfg *Config) { cfg.Profile = prof })
			evidenceOnFailure(t, c)
			ctx := testCtx(t)

			a := newStationOn(t, "TESTA", sessionMode, prof, c.A(), nil, false)
			b := newStationOn(t, "TESTB", sessionMode, prof, c.B(), nil, false)
			c.Start(ctx)
			a.waitClear(t, 10*time.Second)
			b.waitClear(t, 10*time.Second)

			b.sess.SetListen(true)
			if err := a.sess.Connect("TESTB"); err != nil {
				t.Fatalf("connect: %v\n%s\n%s", err, a.diagnose(), b.diagnose())
			}
			a.await(t, arq.EventConnected, 20*time.Second)
			b.await(t, arq.EventConnected, 20*time.Second)
			if err := a.sess.Disconnect(); err != nil {
				t.Errorf("disconnect: %v", err)
			}
			a.await(t, arq.EventDisconnected, 20*time.Second)
			b.await(t, arq.EventDisconnected, 20*time.Second)

			// A hole in the audio is a hole in what the tap heard.
			requireQuiet(t, c)

			// Any frame at all is the claim: a tap on the wrong profile
			// hears none, and which frames a tap on the right one may miss
			// under load is TestSessionOverTheCable's open question, not
			// this test's.
			aToB, bToA := c.Tap(AtoB).Frames(), c.Tap(BtoA).Frames()
			if len(aToB) == 0 {
				t.Errorf("the A->B tap heard nothing of a session that connected "+
					"and disconnected on %s", prof.Name())
			}
			if len(bToA) == 0 {
				t.Errorf("the B->A tap heard nothing of a session that connected "+
					"and disconnected on %s", prof.Name())
			}
			if countIn(aToB, wire.TypeConnect) == 0 {
				t.Logf("A->B tap heard no CONNECT; heard: %s", frameStory(aToB))
			}
			t.Logf("A->B: %s; B->A: %s", frameStory(aToB), frameStory(bToA))
		})
	}
}
