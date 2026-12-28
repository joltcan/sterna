package arq

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// lineWatch is a log handler that tells a test when the session has said
// one of two things, so that the test waits for the moment and not for a
// length of time: that it is about to wait out a backoff, which it says
// immediately before it starts listening (sendChunks), and that it has
// ignored a frame acknowledging data never sent (acksUnsent).
type lineWatch struct {
	retransmitting, ignored chan struct{}
}

func newLineWatch() *lineWatch {
	return &lineWatch{retransmitting: make(chan struct{}, 16), ignored: make(chan struct{}, 16)}
}

func (w *lineWatch) Enabled(context.Context, slog.Level) bool { return true }
func (w *lineWatch) WithAttrs([]slog.Attr) slog.Handler       { return w }
func (w *lineWatch) WithGroup(string) slog.Handler            { return w }
func (w *lineWatch) Handle(_ context.Context, r slog.Record) error {
	var ch chan struct{}
	switch r.Message {
	case "no acknowledgement; retransmitting":
		ch = w.retransmitting
	case "ignored a frame acknowledging data that was never sent":
		ch = w.ignored
	default:
		return nil
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return nil
}

// An acknowledgement of frames never sent is as much to be ignored when it
// arrives in the backoff before a retransmission as when it arrives in the
// wait for a reply (SPEC §30.5.4, acksUnsent). The backoff is spent
// listening (hearOut), and what is heard there does three things a frame
// known to be wrong must not do: it counts as the far end still being there
// (lastHeard), it sets back the count the two ends pick their backoff by
// (backoffRound), and it ends the backoff, with the retransmission going
// out at once. For the far end's own DATA it also delivers the payload,
// answers the poll and keeps the acknowledgement. Every test of the rule
// put its frame in the wait for a reply, or handed it to the dispatcher
// (test audit 2026-12-28).
//
// Nothing here is timed. The station says when it starts the backoff, the
// frame goes in then, twice, and the station says when it has ignored it. The
// channel reads busy from the first transmission until the test has looked,
// which keeps the station listening well past the backoff (hearOutLimit, 6.4
// s with the window of 8 here), so the frame cannot arrive after the
// retransmission instead, where the same rule would hide the difference.
func TestAnAcknowledgementAheadDuringTheBackoffIsNotHeardAndConfirmsNothing(t *testing.T) {
	const session = 0x5EBA0001
	for _, c := range []struct {
		name  string
		ahead func(first *wire.Frame) *wire.Frame
	}{
		{"an ACK", func(first *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeAck, Session: session, Ack: first.Seq + 4}
		}},
		{"a selective reject", func(first *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeSREJ, Session: session, Ack: first.Seq + 4, Payload: []byte{0x01}}
		}},
		{"the far end's own data", func(first *wire.Frame) *wire.Frame {
			return &wire.Frame{Type: wire.TypeData, Session: session, Seq: 1, Ack: first.Seq + 4,
				Flags: wire.FlagPoll, Payload: []byte("from a station that acknowledges ahead")}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			tx := &sensingEndpoint{endpoint: ea}
			watch := newLineWatch()

			cfg := DefaultConfig()
			cfg.MyCall = "N0CALL"
			cfg.AckTimeout = 800 * time.Millisecond
			cfg.Retries = 4
			cfg.Window = 8
			sess, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			sess.SetLogger(slog.New(watch))
			sess.SetListen(true)
			st := runStation(t, sess)
			ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeConnect, Session: session, Src: "W1AW", Dst: "N0CALL"})
			st.await(t, EventConnected, 2*time.Second)

			sent := make(chan error, 1)
			go func() { sent <- sess.Send([]byte("one frame")) }()
			// Past the identification and the CONNACK, to the frame.
			first := nextOf(eb.inbox, 5*time.Second, wire.TypeData)
			if first == nil {
				t.Fatal("no data")
			}
			tx.busy.Store(true)
			select {
			case <-watch.retransmitting:
			case <-time.After(10 * time.Second):
				t.Fatal("the station never said it was about to retransmit")
			}
			// The station is in its backoff, or one statement from it.
			sess.mu.Lock()
			heardBefore, unheardBefore := sess.lastHeard, sess.unheard
			sess.mu.Unlock()
			if unheardBefore != 1 {
				t.Fatalf("%d transmissions counted as unanswered before the first retransmission, want 1", unheardBefore)
			}
			ea.inbox <- encoded(t, c.ahead(first))

			state := func() (time.Time, int, uint16) {
				sess.mu.Lock()
				defer sess.mu.Unlock()
				return sess.lastHeard, sess.unheard, sess.rxSeq
			}
			select {
			case <-watch.ignored:
			case <-time.After(5 * time.Second):
				heard, unheard, _ := state()
				t.Fatalf("the frame was not ignored. The far end counts as heard at a new time: %v; "+
					"transmissions counted as unanswered: %d, want 1", !heard.Equal(heardBefore), unheard)
			}
			// The frame goes in a second time, and what the first one did is
			// looked at only when the station has said it ignored the second.
			// The line is logged before the frame is dropped, so at the first
			// line the station has not yet done whatever it is going to do
			// with the frame, and a guard that said so and acted on the frame
			// all the same could pass, looked at straight away: for the ACK
			// it did in one run of four in review, and in none of 20 when
			// that was tried again. One loop reads every frame, in order, so
			// by the second line the first frame is behind it.
			ea.inbox <- encoded(t, c.ahead(first))
			select {
			case <-watch.ignored:
			case <-time.After(5 * time.Second):
				t.Fatal("the same frame, sent again, was not ignored again")
			}
			heard, unheard, rx := state()
			if !heard.Equal(heardBefore) {
				t.Error("a frame acknowledging data never sent counted as hearing the far end")
			}
			if unheard != 1 {
				t.Errorf("%d transmissions counted as unanswered after the ignored frame, want the 1 there was", unheard)
			}
			if rx != 0 {
				t.Errorf("the ignored frame's data was taken in: receive point %d", rx)
			}
			// It arrived in the backoff and ended nothing: with the channel
			// still busy the station has transmitted nothing since, neither
			// the frame again nor an answer to the ignored frame's poll.
			for quiet := false; !quiet; {
				select {
				case raw := <-eb.inbox:
					if f, err := wire.Decode(raw); err == nil {
						t.Errorf("the station transmitted %v (seq %d, ack %d) on the ignored frame, the channel still busy",
							f.Type, f.Seq, f.Ack)
					}
				default:
					quiet = true
				}
			}
			select {
			case err := <-sent:
				t.Fatalf("Send returned %v on an acknowledgement of data that was never sent", err)
			default:
			}

			// The channel clears, and the frame goes out again as it was:
			// not confirmed, and acknowledging nothing of the far end's.
			tx.busy.Store(false)
			var again *wire.Frame
			for deadline := time.After(10 * time.Second); again == nil; {
				select {
				case raw := <-eb.inbox:
					f, err := wire.Decode(raw)
					if err != nil {
						continue
					}
					if f.Type != wire.TypeData {
						t.Errorf("the station transmitted %v (ack %d) before its retransmission", f.Type, f.Ack)
						continue
					}
					again = f
				case <-deadline:
					t.Fatal("the frame was never retransmitted: the ignored acknowledgement confirmed it, or ended the group")
				}
			}
			if again.Seq != first.Seq || again.Ack != 0 {
				t.Errorf("the retransmission is frame %d acknowledging %d; want frame %d acknowledging nothing",
					again.Seq, again.Ack, first.Seq)
			}
			// And an honest acknowledgement still ends it.
			ea.inbox <- encoded(t, &wire.Frame{Type: wire.TypeAck, Session: session, Ack: first.Seq})
			select {
			case err := <-sent:
				if err != nil {
					t.Fatalf("send: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the send never finished")
			}
			for drained := false; !drained; {
				select {
				case ev := <-st.events:
					if ev.Kind == EventData {
						t.Errorf("the payload of the ignored frame reached the host: %q", ev.Data)
					}
				default:
					drained = true
				}
			}
		})
	}
}
