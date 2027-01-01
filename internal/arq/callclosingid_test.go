package arq

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// waitKeyups waits until tx has made n transmissions.
func waitKeyups(t *testing.T, tx *keyupEndpoint, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(tx.transmissions()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %v had gone out after 5 s, want %d transmissions", tx.transmissions(), n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A call nobody answers ends on an identified transmission: its last CONNECT
// goes out as its first does, the identification ahead of it in the same
// keyup, and the CONNECTs between go alone.
//
// Only the first attempt identified. A call that drew no answer then ended on
// a run of CONNECTs, which name the caller in a header and identify nobody,
// and nothing followed them: the station went back to idle, where no timer then
// identified. With the ID in the last attempt's own keyup the exchange ends
// identified and no transmission is added.
func TestAnUnansweredCallIdentifiesWithItsLastConnect(t *testing.T) {
	ea, _, _ := newPair() // nobody answers: every attempt goes out
	tx := newKeyupEndpoint(t, ea)
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.Connect("W1AW"); err == nil {
		t.Fatal("a call nobody answered succeeded")
	}
	id, connect := wire.TypeID, wire.TypeConnect
	want := [][]wire.Type{{id, connect}, {connect}, {connect}, {connect}, {id, connect}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the unanswered call went out as %v, want %v: the last attempt identifies as the first does", got, want)
	}
}

// A call that ends before its last attempt, with a CONNECT gone out since it
// identified, identifies once on the way out; one that has sent nothing since
// its identification adds nothing.
//
// The host that asked for the call can leave, and the called station can
// refuse, after any attempt. Either ended the exchange on a bare CONNECT.
func TestACallThatEndsOnABareConnectIdentifiesOnTheWayOut(t *testing.T) {
	id, connect := wire.TypeID, wire.TypeConnect
	// Citing the call, as a refusal does and has to for the call to take it.
	refusal := func(t *testing.T, ea *endpoint, s *Session) {
		hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "SM0ABC", Session: s.SessionID(), Reason: wire.ReasonBusy})
	}
	abandon := func(_ *testing.T, _ *endpoint, s *Session) { s.AbandonCall() }
	for _, c := range []struct {
		name  string
		after int // transmissions made before the call is ended
		end   func(*testing.T, *endpoint, *Session)
		want  [][]wire.Type
	}{
		{"abandoned after a retry", 2, abandon, [][]wire.Type{{id, connect}, {connect}, {id}}},
		{"refused after a retry", 2, refusal, [][]wire.Type{{id, connect}, {connect}, {id}}},
		{"abandoned after the first attempt", 1, abandon, [][]wire.Type{{id, connect}}},
		{"refused after the first attempt", 1, refusal, [][]wire.Type{{id, connect}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx := newKeyupEndpoint(t, ea)
			tx.refuseDone = true // as the radio: nothing is keyed on a context already done
			cfg := DefaultConfig()
			cfg.MyCall = "SM0ABC"
			cfg.AckTimeout = 400 * time.Millisecond
			cfg.Retries = 4
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { _ = s.Run(ctx) }()

			done := make(chan error, 1)
			go func() { done <- s.Connect("W1AW") }()
			waitKeyups(t, tx, c.after)
			c.end(t, ea, s)
			if err := callReturns(t, done, 3*time.Second); err == nil {
				t.Fatal("a call that was abandoned or refused succeeded")
			}
			if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("the call went out as %v, want %v", got, c.want)
			}
			if st := s.State(); st != StateIdle {
				t.Errorf("the station was left %s, not idle", st)
			}
		})
	}
}

// The DISCACK that answers a repeated DISC for the session just closed
// identifies as the first one did: the identification ahead of it, in the
// same keyup.
//
// The first answer carried the identification that ended the communication.
// The repeat is one more transmission after it, from a station that is idle
// by then and identified on no timer, so sent bare it was the station's last
// word and named nobody.
func TestARepeatedDiscIsAnsweredWithAnIdentification(t *testing.T) {
	ea, eb, _ := newPair()
	tx := newKeyupEndpoint(t, ea)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	disc := func() *wire.Frame {
		return &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11}
	}
	s.dispatch(context.Background(), disc())
	s.dispatch(context.Background(), disc())

	id, discack := wire.TypeID, wire.TypeDiscAck
	want := [][]wire.Type{{id, discack}, {id, discack}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the DISC and its repeat were answered %v, want %v", got, want)
	}
	heard := sentSince(eb.inbox)
	if len(heard) != 4 {
		t.Fatalf("the peer heard %d frames, want 4", len(heard))
	}
	if again := heard[2]; again.Src != "W1AW" || string(again.Payload) != "W1AW" || again.Dst != "" {
		t.Errorf("the repeat's identification came from %q naming %q to %q, want W1AW to nobody",
			again.Src, again.Payload, again.Dst)
	}
	if again := heard[3]; again.Session != 0 {
		t.Errorf("the repeated DISCACK cites session %#x, want 0 (SPEC 30.10.1)", again.Session)
	}
	s.mu.Lock()
	owed := s.txSinceID
	s.mu.Unlock()
	if owed {
		t.Error("the station still owes an identification after its last transmission")
	}
}

// Where the identification and the last CONNECT cannot share a transmission,
// the CONNECT goes alone and the identification follows the wait for an
// answer: the call still ends on an identification, and no carrier drop is
// put in front of the CONNECT.
//
// The last attempt used to identify as the first does in this case too: the
// ID as a keyup of its own and then the CONNECT. That ended the call on the
// bare CONNECT the identification was there to follow, added a transmission,
// and dropped the carrier just ahead of the last CONNECT the far station
// could have answered (the drop that cost a first CONNECT on 2026-09-25).
func TestAnUnansweredCallThatCannotShareAKeyupIdentifiesAfterItsLastConnect(t *testing.T) {
	id, connect := wire.TypeID, wire.TypeConnect
	want := [][]wire.Type{{id}, {connect}, {connect}, {connect}, {connect}, {connect}, {id}}
	for _, c := range []struct {
		name string
		wrap func(*testing.T, *endpoint) (Transceiver, *keyupRecorder)
	}{
		{"cannot batch", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			p := &plainEndpoint{keyupRecorder: &keyupRecorder{endpoint: e}, t: t}
			return p, p.keyupRecorder
		}},
		{"transmit limit fits one frame", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			b := &budgetKeyupEndpoint{newKeyupEndpoint(t, e)}
			return b, b.keyupRecorder
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair() // nobody answers: every attempt goes out
			tx, rec := c.wrap(t, ea)
			caller := newStation(t, "SM0ABC", tx, false) // Retries 4: five attempts

			if err := caller.sess.Connect("W1AW"); err == nil {
				t.Fatal("a call nobody answered succeeded")
			}
			if got := rec.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the unanswered call went out as %v, want %v: "+
					"the identification closes the call, after its last CONNECT", got, want)
			}
			caller.sess.mu.Lock()
			owed := caller.sess.txSinceID
			caller.sess.mu.Unlock()
			if owed {
				t.Error("the station still owes an identification after its last transmission")
			}
		})
	}
}

// failOnceEndpoint refuses its nth transmission, nothing keyed, and makes
// every other: a radio whose carrier sense gave up on one busy channel.
type failOnceEndpoint struct {
	*keyupEndpoint
	mu   sync.Mutex
	made int
	nth  int
}

func (f *failOnceEndpoint) refused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made++
	return f.made == f.nth
}

func (f *failOnceEndpoint) Send(ctx context.Context, frame []byte) error {
	if f.refused() {
		return errChannelBusy
	}
	return f.keyupEndpoint.Send(ctx, frame)
}

func (f *failOnceEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	if f.refused() {
		return errChannelBusy
	}
	return f.keyupEndpoint.SendBatch(ctx, frames)
}

// A call cut short because the station is stopping identifies on the way out
// as one its host withdrew does, before Run returns.
//
// A call runs on the run loop's own context, so stopping the station ends it
// the same way AbandonCall does. The CONNECT already sent bare would be the
// station's last transmission: a calling station is not in a session, so the
// shutdown that follows has no DISC to identify with. The identification has
// 5 s of its own (farewellWait), which Run waits out before it returns.
func TestACallCutShortByTheStationStoppingIdentifiesBeforeRunReturns(t *testing.T) {
	ea, _, _ := newPair()
	tx := newKeyupEndpoint(t, ea)
	tx.refuseDone = true // as the radio: nothing is keyed on a context already done
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	cfg.AckTimeout = 400 * time.Millisecond
	cfg.Retries = 4
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx) }()

	done := make(chan error, 1)
	go func() { done <- s.Connect("W1AW") }()
	waitKeyups(t, tx, 2)
	cancel()
	if err := callReturns(t, done, 3*time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("the call returned %v, want an error that is context.Canceled", err)
	}
	if err := callReturns(t, ran, 3*time.Second); err != nil {
		t.Errorf("Run returned %v on a stop", err)
	}
	id, connect := wire.TypeID, wire.TypeConnect
	want := [][]wire.Type{{id, connect}, {connect}, {id}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the call went out as %v, want %v", got, want)
	}
}

// A call that ends because the radio refused one of its CONNECTs identifies
// on the way out, when a CONNECT had gone out bare before the refusal.
func TestACallEndedByAFailedSendIdentifiesOnTheWayOut(t *testing.T) {
	ea, _, _ := newPair()
	tx := &failOnceEndpoint{keyupEndpoint: newKeyupEndpoint(t, ea), nth: 3}
	caller := newStation(t, "SM0ABC", tx, false)

	if err := caller.sess.Connect("W1AW"); !errors.Is(err, errChannelBusy) {
		t.Fatalf("the call returned %v, want the radio's refusal", err)
	}
	id, connect := wire.TypeID, wire.TypeConnect
	want := [][]wire.Type{{id, connect}, {connect}, {id}}
	if got := tx.transmissions(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the call went out as %v, want %v: the third attempt was refused, "+
			"and the second went out bare", got, want)
	}
	if st := caller.sess.State(); st != StateIdle {
		t.Errorf("the station was left %s, not idle", st)
	}
}

// A call that ends after a first attempt whose CONNECT could not share the
// identification's transmission identifies on the way out, as a call that
// ends on any other CONNECT sent alone does.
//
// Where the two cannot share (a transceiver that cannot batch, a
// transmit-time limit with room for one frame) the first attempt is an
// identification and then the CONNECT in a transmission of its own. A call
// that ended there — nobody answered and one attempt was its whole budget, it
// was refused, its host withdrew it — sent nothing more, so its last
// transmission was a CONNECT that had followed its identification rather
// than carried one, which SPEC 30.7 already said is followed by an
// identification. A call whose only CONNECT did share adds nothing.
func TestACallEndingAfterAFirstAttemptThatCouldNotShareIdentifies(t *testing.T) {
	id, connect := wire.TypeID, wire.TypeConnect
	// Citing the call, as a refusal does and has to for the call to take it.
	refusal := func(t *testing.T, ea *endpoint, s *Session) {
		hear(t, ea, &wire.Frame{Type: wire.TypeConnAck, Src: "W1AW", Dst: "SM0ABC", Session: s.SessionID(), Reason: wire.ReasonBusy})
	}
	abandon := func(_ *testing.T, _ *endpoint, s *Session) { s.AbandonCall() }
	unanswered := func(*testing.T, *endpoint, *Session) {}

	plain := func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
		p := &plainEndpoint{keyupRecorder: &keyupRecorder{endpoint: e}, t: t}
		return p, p.keyupRecorder
	}
	oneFrame := func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
		b := &budgetKeyupEndpoint{newKeyupEndpoint(t, e)}
		return b, b.keyupRecorder
	}
	batching := func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
		k := newKeyupEndpoint(t, e)
		return k, k.keyupRecorder
	}
	apart := [][]wire.Type{{id}, {connect}, {id}}
	for _, c := range []struct {
		name    string
		wrap    func(*testing.T, *endpoint) (Transceiver, *keyupRecorder)
		retries int
		after   int // transmissions made before the call is ended
		end     func(*testing.T, *endpoint, *Session)
		want    [][]wire.Type
	}{
		{"cannot batch, one attempt, nobody answers", plain, 0, 0, unanswered, apart},
		{"cannot batch, refused after the first attempt", plain, 4, 2, refusal, apart},
		{"cannot batch, withdrawn after the first attempt", plain, 4, 2, abandon, apart},
		{"limit fits one frame, one attempt, nobody answers", oneFrame, 0, 0, unanswered, apart},
		{"limit fits one frame, refused after the first attempt", oneFrame, 4, 2, refusal, apart},
		{"batching, one attempt, nobody answers", batching, 0, 0, unanswered, [][]wire.Type{{id, connect}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, _, _ := newPair()
			tx, rec := c.wrap(t, ea)
			cfg := DefaultConfig()
			cfg.MyCall = "SM0ABC"
			cfg.AckTimeout = 400 * time.Millisecond
			cfg.Retries = c.retries
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { _ = s.Run(ctx) }()

			done := make(chan error, 1)
			go func() { done <- s.Connect("W1AW") }()
			deadline := time.Now().Add(5 * time.Second)
			for len(rec.transmissions()) < c.after {
				if time.Now().After(deadline) {
					t.Fatalf("only %v had gone out after 5 s, want %d transmissions", rec.transmissions(), c.after)
				}
				time.Sleep(2 * time.Millisecond)
			}
			c.end(t, ea, s)
			if err := callReturns(t, done, 3*time.Second); err == nil {
				t.Fatal("a call nobody took succeeded")
			}
			if got := rec.transmissions(); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("the call went out as %v, want %v", got, c.want)
			}
			s.mu.Lock()
			owed := s.txSinceID
			s.mu.Unlock()
			if owed {
				t.Error("the station still owes an identification after its last transmission")
			}
			if st := s.State(); st != StateIdle {
				t.Errorf("the station was left %s, not idle", st)
			}
		})
	}
}

// oneFrameLadder is a ladder endpoint whose transmit-time limit has room for
// one frame a transmission.
type oneFrameLadder struct{ *callLog }

func (o *oneFrameLadder) MaxBatch([]int) int { return 1 }

func (o *oneFrameLadder) BatchFitsAt(sizes []int, _ []string) bool { return len(sizes) <= 1 }

// The identification that closes a call goes at the rung the call's
// unanswered CONNECTs have left the ladder on, before a call that opened no
// session gives the ladder back.
//
// At the shipped settings that is BPSK-1/2: four unanswered CONNECTs have
// walked the ladder to the bottom, the fifth and sixth go there
// (atTheCallingRung), and so does the identification, in the last CONNECT's
// transmission where the two fit one and alone after it where they do not.
// Only then does the ladder go back to where the call found it
// (rater.giveBack; callladder_test.go holds that). It is the ladder the identification follows and not the
// last CONNECT: with a budget of four attempts every CONNECT goes at
// QPSK-1/2, the fourth silence steps the ladder to the bottom, and the
// identification alone goes there.
func TestTheClosingIdentificationFollowsTheLadderTheCallWalked(t *testing.T) {
	for _, c := range []struct {
		retries int
		want    []string
	}{
		{5, []string{"ID@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2",
			"CONNECT@BPSK-1/2", "CONNECT@BPSK-1/2", "ID@BPSK-1/2"}},
		{3, []string{"ID@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2", "CONNECT@QPSK-1/2",
			"ID@BPSK-1/2"}},
	} {
		t.Run(fmt.Sprintf("retries %d", c.retries), func(t *testing.T) {
			ea, _, _ := newPair() // nobody answers: every attempt goes out
			log := &callLog{openEndpoint: newOpen(ea, "QAM16-3/4", nil)}
			cfg := DefaultConfig()
			if cfg.Retries != 5 {
				t.Fatalf("the default is %d retries: this test is written for the shipped 5", cfg.Retries)
			}
			cfg.Retries = c.retries
			cfg.MyCall = "SM0ABC"
			cfg.AckTimeout = 40 * time.Millisecond
			cfg.Adapt = true
			cfg.MaxPayload = log.maximum
			sess, err := New(cfg, &oneFrameLadder{log})
			if err != nil {
				t.Fatal(err)
			}
			caller := runStation(t, sess)

			if err := caller.sess.Connect("W1AW"); err == nil {
				t.Fatal("a call nobody answered succeeded")
			}
			if got := log.taken(); strings.Join(got, " | ") != strings.Join(c.want, " | ") {
				t.Errorf("the call went out as\n  %s\nwant\n  %s", strings.Join(got, " | "), strings.Join(c.want, " | "))
			}
		})
	}
}
