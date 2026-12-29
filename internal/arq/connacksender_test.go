package arq

import (
	"context"
	"strings"
	"testing"
	"time"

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

// A refusal that does not cite the call is not an answer to it (L-4 of the
// 2026-12-28 security review).
//
// Connect used to take any CONNACK with a reason, addressed to this station,
// as the called station's refusal, whatever session it cited: a refusing
// station cited its own session then and could not cite the caller's. So a
// refusal from anybody ended the call as "TESTB refused the connection", and
// it needed no forger: a station called a moment ago, whose "busy" was held
// back by its carrier sense, ended the next call under the next station's
// name. A refusal cites the call it refuses now (answerCall), so one that
// cites anything else is left unanswered-for, and the call goes on.
func TestARefusalCitingAnotherCallDoesNotEndThisOne(t *testing.T) {
	for _, c := range []struct {
		name string
		cite func(call *wire.Frame) uint32
	}{
		{"citing a session of the refuser's own", func(*wire.Frame) uint32 { return 0x7777 }},
		{"citing no session", func(*wire.Frame) uint32 { return 0 }},
		{"citing the call but for one bit", func(call *wire.Frame) uint32 { return call.Session ^ 1<<31 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			caller := answeredBySomeoneElse(t, func(call *wire.Frame) *wire.Frame {
				return &wire.Frame{Session: c.cite(call), Reason: wire.ReasonBusy}
			})
			err := caller.sess.Connect("TESTB")
			if err == nil {
				t.Fatal("the call succeeded with nobody accepting it")
			}
			if strings.Contains(err.Error(), "refused") {
				t.Fatalf("a refusal %s ended the call to TESTB, reported as TESTB's: %v", c.name, err)
			}
			if !strings.Contains(err.Error(), "did not answer") {
				t.Fatalf("the call ended with %v; want it to run to the end of its attempts unanswered", err)
			}
		})
	}

	// The control: the same refusal citing the call ends it, at once.
	caller := answeredBySomeoneElse(t, func(call *wire.Frame) *wire.Frame {
		return &wire.Frame{Session: call.Session, Reason: wire.ReasonBusy}
	})
	if err := caller.sess.Connect("TESTB"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a refusal citing the call ended it with %v; want it refused", err)
	}
}

// A CONNACK that is not for this call does not cost the call anything: the
// wait it arrived in goes on, and the answer behind it is taken. It used to
// end the wait, for an acceptance citing another session, and the next
// CONNECT then went out at once and a rung lower, so a handful of frames
// from anybody spent the call's attempts in as many seconds.
func TestACallWaitsOnPastAnAnswerToAnotherCall(t *testing.T) {
	ea, eb, _ := newPair()
	caller := newPatientStation(t, "TESTA", ea, false)
	done := make(chan error, 1)
	go func() { done <- caller.sess.Connect("TESTB") }()
	call := readFrame(t, eb.inbox, wire.TypeConnect)

	// More of them than the call has attempts, all inside its first wait.
	for i := 0; i < 8; i++ {
		reason := wire.ReasonBusy
		if i%2 == 1 {
			reason = wire.ReasonNormal
		}
		hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "TESTC", Dst: "TESTA", Session: call.Session + 1 + uint32(i), Reason: reason})
	}
	hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "TESTB", Dst: "TESTA", Session: call.Session})
	if err := callReturns(t, done, 5*time.Second); err != nil {
		t.Fatalf("the call ended with %v; want the session its own answer opened", err)
	}
	if got := caller.sess.State(); got != StateConnected {
		t.Fatalf("state is %v after the call's own answer", got)
	}
	for _, f := range sentSince(eb.inbox) {
		if f.Type == wire.TypeConnect {
			t.Fatal("a second CONNECT went out: a CONNACK for another call ended the wait for this one's")
		}
	}
}

// A call to TESTB that only TESTC answers has not been answered by TESTB.
//
// SKIPPED, and not a defect: this fails on the code as it is, and the code is
// as the specification describes it. It is kept as the statement of what is
// left of an open design question. A CONNACK has to cite the call to be taken
// (the two tests above), so the station that sends it has heard the call's
// CONNECT; but any station that has can accept the call, or refuse it, in
// the called station's place, and the host is told the session is with
// TESTB.
//
// Not fixed here, because it wants a decision and not a line:
//
//   - SPEC §30.4.2 flags the missing source check as deliberate ("Flagged,
//     not specified"), on the ground that the protocol authenticates nothing:
//     a station that forges the CONNACK can forge its source as well.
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
	t.Skip("an open design question, not a defect: SPEC §30.4.2 has Connect take a CONNACK citing the call " +
		"from any source; enabling this needs that section changed first (see the comment)")

	caller := answeredBySomeoneElse(t, func(call *wire.Frame) *wire.Frame {
		return &wire.Frame{Session: call.Session, Reason: wire.ReasonNormal}
	})
	err := caller.sess.Connect("TESTB")
	if err == nil || caller.sess.State() == StateConnected {
		t.Fatalf("the host was told it is in a session with %q, on TESTC's acceptance (err=%v, state=%v)",
			caller.sess.Peer(), err, caller.sess.State())
	}
}
