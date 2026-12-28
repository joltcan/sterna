package arq

import (
	"context"
	"fmt"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// rungRecorder is a transmitter with a mode ladder that notes the rung each
// frame went out at, for a station handed its frames by the test.
type rungRecorder struct {
	*fakeStepper
	sent  []*wire.Frame
	rungs []string
}

func (r *rungRecorder) Send(_ context.Context, raw []byte) error {
	f, err := wire.Decode(raw)
	if err != nil {
		return err
	}
	r.sent = append(r.sent, f)
	r.rungs = append(r.rungs, r.TxMode())
	return nil
}

func (r *rungRecorder) Frames() <-chan []byte { return make(chan []byte) }

// A station that only receives has one sign that its acknowledgements are not
// arriving: the sender repeating a frame it already has. Two in a row with
// nothing new between them step its rung down before the next reply goes out
// (staleBeforeStepDown), which is what gets an acknowledgement through on a
// path that is worse in the direction it travels — the one-way-bad path this
// project has on the air. No test in this package reached that step.
//
// One repeat is not the sign: a retry can cross the acknowledgement in
// flight. And a new frame between two repeats is the far end saying it heard,
// so the count starts again.
func TestRepeatedDeliveredFramesLowerTheAnswerersRung(t *testing.T) {
	const sess = 0x11
	st := testLadder()
	tx := &rungRecorder{fakeStepper: st}
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.Adapt = true
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	if s.rate == nil {
		t.Fatal("no rate control on a station with a mode ladder and Adapt on")
	}
	putIn(s, StateConnected, "N0CALL", sess)
	// Identified a moment ago, so every transmission below is an
	// acknowledgement and nothing else.
	s.markIdentified()

	top, below := st.ladder[st.ceil], st.ladder[st.ceil-1]
	step := 0
	// hear hands the station a polled DATA frame and checks what the ladder
	// has done by the time its acknowledgement has gone out, and the rung
	// that acknowledgement went at.
	hear := func(seq uint16, wantAck uint16, wantDowns int, wantRung, why string) {
		t.Helper()
		step++
		before := len(tx.sent)
		s.handleIncoming(context.Background(), encoded(t, &wire.Frame{Type: wire.TypeData,
			Version: wire.Version, Session: sess, Seq: seq, Flags: wire.FlagPoll, Payload: []byte{byte(seq)}}))
		if got := len(tx.sent) - before; got != 1 || tx.sent[before].Type != wire.TypeAck || tx.sent[before].Ack != wantAck {
			t.Fatalf("step %d: frame %d drew %d transmission(s) %v; want one ACK %d",
				step, seq, got, fmt.Sprint(tx.sent[before:]), wantAck)
		}
		if st.downs != wantDowns || tx.rungs[before] != wantRung {
			t.Fatalf("step %d: after frame %d the ladder has stepped down %d time(s) and the "+
				"acknowledgement went at %s; want %d and %s: %s",
				step, seq, st.downs, tx.rungs[before], wantDowns, wantRung, why)
		}
	}

	hear(1, 1, 0, top, "a new frame is no evidence against the rung")
	hear(1, 1, 0, top, "one repeat can be a retry that crossed the acknowledgement")
	hear(1, 1, 1, below, "a second repeat running means two acknowledgements went unheard, "+
		"and this one must already go at the lower rung")
	hear(1, 1, 1, below, "the step cleared the run: the next repeat is the first of a new one")
	hear(2, 2, 1, below, "a new frame says the acknowledgement at the lower rung was heard")
	hear(2, 2, 1, below, "one repeat after a new frame is the first of its run, "+
		"not the second of the run before it")
	if st.ups != 0 {
		t.Errorf("the ladder stepped up %d time(s) on a station that only acknowledged", st.ups)
	}
	if got := len(drainEvents(s)); got != 2 {
		t.Errorf("the host was given %d payloads; two frames arrived, each repeated", got)
	}
}
