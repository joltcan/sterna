package arq

import (
	"context"
	"strings"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// answeredBySomeoneElse is a far end at which the station called never
// answers, and another does: every CONNECT draws a CONNACK addressed to the
// caller from TESTC, built by reply from the CONNECT it answers. It stops
// with the test: nothing closes the far end's inbox, so a loop over it alone
// would outlive every test that used it.
func answeredBySomeoneElse(t *testing.T, reply func(call *wire.Frame) *wire.Frame) *station {
	t.Helper()
	ea, eb, _ := newPair()
	caller := newStation(t, "TESTA", ea, false)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case raw := <-eb.Frames():
				f, err := wire.Decode(raw)
				if err != nil || f.Type != wire.TypeConnect {
					continue
				}
				r := reply(f)
				r.Type, r.Version, r.Src, r.Dst = wire.TypeConnAck, wire.Version, "TESTC", f.Src
				if out, err := r.Encode(); err == nil {
					_ = eb.Send(context.Background(), out)
				}
			}
		}
	}()
	return caller
}

// A call to TESTB that only TESTC answers has not been answered by TESTB.
//
// SKIPPED, and not a defect: this fails on the code as it is, and the code is
// as the specification describes it. What the test asks for is a change to
// SPEC §30.4.2, which comes first; until the maintainer makes it, removing
// the skip would hold the reference to a rule its specification declines.
// It is kept as the statement of an open design question, with the two cases
// that make it one. Connect takes any CONNACK addressed to this
// station as the called station's: a refusal from anybody ends the call as
// "TESTB refused the connection", and an acceptance citing the proposed
// session opens a session the host is told is with TESTB. The refusal needs
// no forger. A station called a moment ago, whose "busy" was held back by its
// carrier sense, ends the next call under the next station's name; refusals
// are exempt from the session check, so nothing else stops it. (Seen by the
// review of the test-gap audit of 2026-12-27, which reproduced both.)
//
// Not fixed here, because it wants a decision and not a line:
//
//   - SPEC §30.4.2 has the caller match "by destination address only" and
//     flags the missing source check as deliberate ("Flagged, not
//     specified"), on the ground that the protocol authenticates nothing.
//     The late-refusal case above is not forgery, and the note does not
//     weigh it.
//   - The obvious check, that the CONNACK's Src is the callsign called,
//     refuses every call made to an alias: a station answers under its
//     primary callsign whatever it was called as (frameBytesOn), which
//     TestSSIDsAddressSeparateSubNodes holds. A check would have to know the
//     far station's aliases, or the answer would have to say which callsign
//     it answers for, and that is a change to what goes on the air.
//
// The awaitPong twin of this does check (probe.go), and has
// TestAPongFromAnotherStationIsNotTheProbedStationsAnswer.
func TestACallIsNotAnsweredByAnotherStationsConnack(t *testing.T) {
	t.Skip("an open design question, not a defect: SPEC §30.4.2 has Connect match a CONNACK by destination " +
		"alone; enabling this needs that section changed first (see the comment)")

	t.Run("a refusal from another station", func(t *testing.T) {
		caller := answeredBySomeoneElse(t, func(*wire.Frame) *wire.Frame {
			// As a busy station refuses: citing its own session, not ours.
			return &wire.Frame{Session: 0x7777, Reason: wire.ReasonBusy}
		})
		err := caller.sess.Connect("TESTB")
		if err == nil {
			t.Fatal("the call succeeded with nobody accepting it")
		}
		if strings.Contains(err.Error(), "refused") {
			t.Fatalf("TESTC's refusal ended the call to TESTB, reported as TESTB's: %v", err)
		}
	})

	t.Run("an acceptance from another station", func(t *testing.T) {
		caller := answeredBySomeoneElse(t, func(call *wire.Frame) *wire.Frame {
			return &wire.Frame{Session: call.Session, Reason: wire.ReasonNormal}
		})
		err := caller.sess.Connect("TESTB")
		if err == nil || caller.sess.State() == StateConnected {
			t.Fatalf("the host was told it is in a session with %q, on TESTC's acceptance (err=%v, state=%v)",
				caller.sess.Peer(), err, caller.sess.State())
		}
	})
}
