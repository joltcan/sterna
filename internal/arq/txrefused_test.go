package arq

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/wire"
)

// A transceiver refuses a transmission for reasons that are ordinary on the
// air: carrier sense gave up on a channel that never cleared, the
// transmit-time limit had no room, the device went away. The one transceiver
// here that could refuse (failingEndpoint) refuses Send alone, so every
// other way to the air — a batch, a batch at named rungs, a batch built after
// carrier sense — had never failed in a test, and what each leaves behind was
// unasserted: above all whether the station believes it identified in a
// transmission that never happened, and so stays quiet for the next nine
// minutes on the strength of nothing.
//
// The stations here are not run: each is handed the one call or frame under
// test, so what it attempted and what it holds afterwards are read once the
// call returns.

var errRefused = errors.New("the channel never cleared")

// refusable is a transmitter that can be told to refuse, and that records
// each transmission that went out, by frame type, and each way to the air
// that was tried.
type refusable struct {
	refuse map[string]bool
	tried  []string
	keyups [][]wire.Type
}

func (r *refusable) keyup(how string, frames [][]byte) error {
	r.tried = append(r.tried, how)
	if r.refuse[how] {
		return errRefused
	}
	var types []wire.Type
	for _, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil {
			return err
		}
		types = append(types, f.Type)
	}
	r.keyups = append(r.keyups, types)
	return nil
}

func (r *refusable) Send(_ context.Context, raw []byte) error { return r.keyup("Send", [][]byte{raw}) }
func (r *refusable) Frames() <-chan []byte                    { return make(chan []byte) }

// refusableBatch can put several frames in one transmission.
type refusableBatch struct{ *refusable }

func (r refusableBatch) SendBatch(_ context.Context, frames [][]byte) error {
	return r.keyup("SendBatch", frames)
}

// refusableRungs can also send each frame of a transmission at its own rung,
// and has the ladder that makes a session ask it to.
type refusableRungs struct {
	refusableBatch
	*fakeStepper
}

func (r refusableRungs) SendBatchAt(_ context.Context, frames [][]byte, _ []string) error {
	return r.keyup("SendBatchAt", frames)
}
func (r refusableRungs) BatchFitsAt([]int, []string) bool { return true }

// refusableWait builds its transmission after carrier sense, and measures:
// what a relay and a probe responder transmit through.
type refusableWait struct{ refusableBatch }

func (r refusableWait) SendBatchAfterWait(_ context.Context, build func(time.Duration) ([][]byte, error)) error {
	if r.refuse["SendBatchAfterWait"] {
		// Carrier sense gave up: the frames were never asked for.
		r.tried = append(r.tried, "SendBatchAfterWait")
		return errRefused
	}
	frames, err := build(0)
	if err != nil {
		return err
	}
	return r.keyup("SendBatchAfterWait", frames)
}
func (r refusableWait) ProbeMeasurement() (probe.Measurement, bool) {
	return probe.Measure(healthySounding())
}
func (r refusableWait) Profiles() []path.Profile { return (&probeStation{}).Profiles() }

// refusedStation is a station in a session with N0CALL that has never
// identified, on tx.
func refusedStation(t *testing.T, tx Transceiver, set func(*Config)) *Session {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	if set != nil {
		set(&cfg)
	}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	return s
}

// notIdentified fails unless the station still owes its identification and
// knows nothing went out.
func notIdentified(t *testing.T, s *Session) {
	t.Helper()
	if !s.idLapsed() {
		t.Error("the station counts itself identified by a transmission the transceiver refused")
	}
	if s.identificationOwed() {
		t.Error("the station counts a refused transmission as something it put on the air")
	}
}

func dataFrame(t *testing.T) []byte {
	t.Helper()
	return encoded(t, &wire.Frame{Type: wire.TypeData, Session: 0x11, Seq: 1, Flags: wire.FlagPoll, Payload: []byte("x")})
}

// A data group or a reply with the identification at its front, in one
// transmission: refused, neither went out.
func TestARefusedTransmissionIdentifiesNobody(t *testing.T) {
	t.Run("the identification and the group in one batch", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"SendBatch": true}}
		s := refusedStation(t, refusableBatch{tx}, nil)
		err := s.sendGroupIdentifying(context.Background(), [][]byte{dataFrame(t)}, nil)
		if !errors.Is(err, errRefused) {
			t.Fatalf("a refused group returned %v", err)
		}
		if len(tx.tried) != 1 || tx.tried[0] != "SendBatch" || len(tx.keyups) != 0 {
			t.Fatalf("tried %v, on the air %v; want one batch, refused, and nothing after it", tx.tried, tx.keyups)
		}
		notIdentified(t, s)
	})

	t.Run("the same at named rungs", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"SendBatchAt": true}}
		s := refusedStation(t, refusableRungs{refusableBatch{tx}, testLadder()}, func(c *Config) { c.Adapt = true })
		if s.rate == nil || s.idRung() == "" {
			t.Fatal("the station is not above the calling rung, so nothing here names a rung")
		}
		err := s.sendGroupIdentifying(context.Background(), [][]byte{dataFrame(t)}, nil)
		if !errors.Is(err, errRefused) {
			t.Fatalf("a refused group returned %v", err)
		}
		if len(tx.tried) != 1 || tx.tried[0] != "SendBatchAt" || len(tx.keyups) != 0 {
			t.Fatalf("tried %v, on the air %v; want one batch at rungs, refused, and nothing after it", tx.tried, tx.keyups)
		}
		notIdentified(t, s)
	})

	// Where the two cannot share, the identification goes first and alone.
	// Refused, the group does not follow it: nothing may go out ahead of an
	// identification that is owed.
	t.Run("the identification alone, ahead of the group", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"Send": true}}
		s := refusedStation(t, tx, nil)
		err := s.sendGroupIdentifying(context.Background(), [][]byte{dataFrame(t)}, nil)
		if !errors.Is(err, errRefused) {
			t.Fatalf("a refused identification returned %v", err)
		}
		if len(tx.tried) != 1 || len(tx.keyups) != 0 {
			t.Fatalf("tried %v, on the air %v; the group must not go out behind a refused identification", tx.tried, tx.keyups)
		}
		notIdentified(t, s)
	})
}

// The two-transmission forms of an identified frame (sendWithID), each with
// its first transmission refused and each with its second.
func TestARefusedHalfOfAnIdentifiedFrame(t *testing.T) {
	frames := func(t *testing.T, s *Session) (id, raw []byte) {
		t.Helper()
		id, err := s.idFrame()
		if err != nil {
			t.Fatal(err)
		}
		raw, err = s.frameBytes(wire.TypeConnAck, "N0CALL", wire.ReasonBusy, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id, raw
	}
	t.Run("one transmission, refused", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"SendBatch": true}}
		s := refusedStation(t, refusableBatch{tx}, nil)
		id, raw := frames(t, s)
		if err := s.sendWithID(context.Background(), id, raw, true); !errors.Is(err, errRefused) {
			t.Fatalf("returned %v", err)
		}
		if len(tx.keyups) != 0 {
			t.Fatalf("on the air: %v", tx.keyups)
		}
		notIdentified(t, s)
	})

	// An answer goes first and its identification after. The answer is on
	// the air, so the exchange goes on and the error is not the caller's;
	// but the identification is still owed, and the station must know it.
	t.Run("the identification after its frame, refused", func(t *testing.T) {
		tx := &refuseSecond{refusable: &refusable{}}
		s := refusedStation(t, tx, nil)
		id, raw := frames(t, s)
		if err := s.sendWithID(context.Background(), id, raw, true); err != nil {
			t.Fatalf("the frame went out and the call returned %v; only the identification failed", err)
		}
		if len(tx.keyups) != 1 || tx.keyups[0][0] != wire.TypeConnAck {
			t.Fatalf("on the air: %v; want the CONNACK alone", tx.keyups)
		}
		if !s.idLapsed() {
			t.Error("the station counts itself identified by an identification the transceiver refused")
		}
		if !s.identificationOwed() {
			t.Error("a frame went out unidentified and the station does not hold that it owes an identification")
		}
	})

	// The answer itself refused, in the same form. Its error is the caller's:
	// swallowed as the identification's is, the caller would count an answer
	// given that no station heard. And the identification does not go out
	// for it: an identification owed to a frame that never left is owed to
	// nothing, and keying it into the channel that just refused is a second
	// attempt nobody asked for.
	t.Run("the frame ahead of its identification, refused", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"Send": true}}
		s := refusedStation(t, tx, nil)
		id, raw := frames(t, s)
		if err := s.sendWithID(context.Background(), id, raw, true); !errors.Is(err, errRefused) {
			t.Fatalf("the frame was refused and the call returned %v", err)
		}
		if len(tx.tried) != 1 || len(tx.keyups) != 0 {
			t.Fatalf("tried %v, on the air %v; want the frame alone, refused, and no identification behind it",
				tx.tried, tx.keyups)
		}
		notIdentified(t, s)
	})

	// A call's identification goes first. Refused, the frame it was for
	// stays off the air.
	t.Run("the identification ahead of its frame, refused", func(t *testing.T) {
		tx := &refusable{refuse: map[string]bool{"Send": true}}
		s := refusedStation(t, tx, nil)
		id, raw := frames(t, s)
		if err := s.sendWithID(context.Background(), id, raw, false); !errors.Is(err, errRefused) {
			t.Fatalf("returned %v", err)
		}
		if len(tx.tried) != 1 || len(tx.keyups) != 0 {
			t.Fatalf("tried %v, on the air %v; the frame must not follow a refused identification", tx.tried, tx.keyups)
		}
		notIdentified(t, s)
	})

	// And the frame refused behind an identification that went: the error
	// is the caller's, and the identification stands.
	t.Run("the frame behind its identification, refused", func(t *testing.T) {
		tx := &refuseSecond{refusable: &refusable{}}
		s := refusedStation(t, tx, nil)
		id, raw := frames(t, s)
		if err := s.sendWithID(context.Background(), id, raw, false); !errors.Is(err, errRefused) {
			t.Fatalf("returned %v", err)
		}
		if len(tx.keyups) != 1 || tx.keyups[0][0] != wire.TypeID {
			t.Fatalf("on the air: %v; want the identification alone", tx.keyups)
		}
		if s.idLapsed() || s.identificationOwed() {
			t.Error("the identification went out and the station does not count it")
		}
	})
}

// refuseSecond lets its first Send out and refuses the second.
type refuseSecond struct {
	*refusable
	sends int
}

func (r *refuseSecond) Send(ctx context.Context, raw []byte) error {
	r.sends++
	r.refuse = map[string]bool{"Send": r.sends == 2}
	return r.refusable.Send(ctx, raw)
}

// A host write whose first group the transceiver refuses, at named rungs as
// rate control sends it: the write fails with the transceiver's own error,
// and the session is over. Plain Send has this test
// (TestFailedSendTearsTheSessionDown); the path a station with a mode ladder
// takes did not.
func TestAGroupRefusedAtItsRungsEndsTheSession(t *testing.T) {
	tx := &refusable{refuse: map[string]bool{"SendBatchAt": true}}
	s := refusedStation(t, refusableRungs{refusableBatch{tx}, testLadder()}, func(c *Config) { c.Adapt, c.Window = true, 4 })
	// Identified a moment ago, so the group is the DATA alone and the
	// refusal is of data, not of an identification.
	s.markIdentified()

	// Two frames, so the group names a rung: the polled frame of a group goes
	// a rung below one that has not yet earned its polls (groupRungs).
	err := s.sendData(context.Background(), bytes.Repeat([]byte("x"), s.chunkLimit()+1))
	if !errors.Is(err, errRefused) {
		t.Fatalf("a write whose group was refused returned %v", err)
	}
	if len(tx.keyups) != 0 {
		t.Fatalf("on the air: %v", tx.keyups)
	}
	if len(tx.tried) == 0 || tx.tried[0] != "SendBatchAt" {
		t.Fatalf("the group went by %v; a station with a ladder sends it at named rungs", tx.tried)
	}
	if got := s.State(); got == StateConnected {
		t.Fatal("the session is still up with sequence numbers reserved for data that never went out")
	}
	var down bool
	for _, ev := range drainEvents(s) {
		down = down || ev.Kind == EventDisconnected
	}
	if !down {
		t.Error("the host was not told the session ended")
	}
	if got := s.Outbound(); got != 0 {
		t.Errorf("%d bytes still counted as queued for a session that is over", got)
	}
	// Nothing went out, so no identification is owed for it and none is
	// attempted into the channel that just refused the data.
	if n := len(tx.tried); n != 1 {
		t.Errorf("%d transmissions attempted (%v); want the refused group and nothing more", n, tx.tried)
	}
}

// A relay whose repeat the transceiver refuses drops it: the frame is not
// kept for a later transmission, where it would arrive out of the order its
// sender gave it, and the endpoints' own retransmissions bring it back. The
// identification that would have led the transmission did not go either. And
// the relay is not left the worse for it: the next frame it is named to carry
// goes out, identified.
func TestARefusedRepeatIsDroppedAndTheRelayCarriesOn(t *testing.T) {
	routed := func(t *testing.T, seq uint16) []byte {
		t.Helper()
		f := &wire.Frame{Type: wire.TypeData, Session: 7, Seq: seq, Flags: wire.FlagPoll}
		if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Origin: "SM0ABC"}); err != nil {
			t.Fatal(err)
		}
		return encoded(t, f)
	}
	for _, c := range []struct {
		name string
		how  string
		tx   func(*refusable) Transceiver
	}{
		{"built after carrier sense", "SendBatchAfterWait", func(r *refusable) Transceiver { return refusableWait{refusableBatch{r}} }},
		{"as a batch", "SendBatch", func(r *refusable) Transceiver { return refusableBatch{r} }},
		{"frame by frame", "Send", func(r *refusable) Transceiver { return r }},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := &refusable{refuse: map[string]bool{c.how: true}}
			cfg := DefaultConfig()
			cfg.MyCall, cfg.Digipeat = "SM2DIGI", true
			s, err := New(cfg, c.tx(tx))
			if err != nil {
				t.Fatal(err)
			}
			s.handleIncoming(context.Background(), routed(t, 1))
			if len(tx.tried) != 1 || tx.tried[0] != c.how || len(tx.keyups) != 0 {
				t.Fatalf("tried %v, on the air %v; want one refused transmission and no second attempt", tx.tried, tx.keyups)
			}
			notIdentified(t, s)

			tx.refuse = nil
			s.handleIncoming(context.Background(), routed(t, 2))
			var ids, data int
			for _, k := range tx.keyups {
				for _, typ := range k {
					switch typ {
					case wire.TypeID:
						ids++
					case wire.TypeData:
						data++
					}
				}
			}
			if ids != 1 || data != 1 {
				t.Fatalf("after the channel cleared the relay put %v on the air; want its identification "+
					"and the one frame it was then handed, not the one it dropped", tx.keyups)
			}
			if s.idLapsed() {
				t.Error("the relay identified and does not count it")
			}
		})
	}
}

// An answer to a probe that the transceiver refuses was not given, and the
// identification that would have gone with it was not sent. The admission is
// spent all the same: the budget is what bounds how often a stranger can
// make this station try to key, and a stranger who could have it tried again
// at once, for as long as the channel stayed busy, would not be bounded.
//
// That rule is the reference's own and is decided in one place, the comment
// on probe.Responder.Admit ("The budget is spent at admission rather than on
// a successful transmission, and deliberately"). docs/SPEC.md §30.13 states
// it since 2026-12-28, as what the reference does: the exchange is outside
// the interoperability contract, so this holds a decision of this
// implementation, not a requirement on another one. docs/TNC.md does not
// state it.
func TestARefusedProbeAnswerIdentifiesNobodyAndStillCostsTheBudget(t *testing.T) {
	tx := &refusable{refuse: map[string]bool{"SendBatchAfterWait": true}}
	cfg := DefaultConfig()
	cfg.MyCall, cfg.AnswerProbes, cfg.ProbeBudget = "W1AW", true, probe.MinBudget
	s, err := New(cfg, refusableWait{refusableBatch{tx}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	ping := func(src string) *wire.Frame {
		payload, err := probe.EncodePing(probe.Ping{FullArray: true})
		if err != nil {
			t.Fatal(err)
		}
		return &wire.Frame{Type: wire.TypePing, Src: src, Dst: "W1AW",
			Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}}}
	}
	s.handlePing(context.Background(), ping("SM0ABC"), time.Now())
	if len(tx.tried) != 1 || len(tx.keyups) != 0 {
		t.Fatalf("tried %v, on the air %v; want one refused answer", tx.tried, tx.keyups)
	}
	notIdentified(t, s)

	// The channel clears. Another station's probe, a moment later, is not
	// answered: the refused attempt was this budget period's answer.
	tx.refuse = nil
	s.handlePing(context.Background(), ping("SM5XYZ"), time.Now())
	if len(tx.tried) != 1 {
		t.Fatalf("a second probe inside the budget drew another attempt to key (%v, on the air %v); "+
			"a refused answer must cost what a sent one costs", tx.tried, tx.keyups)
	}
}

// oneFrameWait is refusableWait under a transmit-time limit with room for one
// frame, so an identification and an answer cannot share a transmission.
type oneFrameWait struct{ refusableWait }

func (oneFrameWait) MaxBatch([]int) int { return 1 }

// Where the identification cannot share the answer's transmission it goes
// first, alone, and an answer follows only an identification that went out:
// a station that has never identified does not key a PONG, which names its
// sender in a header and identifies nobody, behind one the transceiver
// refused.
func TestAProbeIsNotAnsweredBehindARefusedIdentification(t *testing.T) {
	tx := &refusable{refuse: map[string]bool{"Send": true}}
	cfg := DefaultConfig()
	cfg.MyCall, cfg.AnswerProbes, cfg.ProbeBudget = "W1AW", true, probe.MinBudget
	s, err := New(cfg, oneFrameWait{refusableWait{refusableBatch{tx}}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetListen(true)
	payload, err := probe.EncodePing(probe.Ping{FullArray: true})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePing(context.Background(), &wire.Frame{Type: wire.TypePing, Src: "SM0ABC", Dst: "W1AW",
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}}}, time.Now())
	if len(tx.tried) != 1 || tx.tried[0] != "Send" || len(tx.keyups) != 0 {
		t.Fatalf("tried %v, on the air %v; want the identification alone, refused, and no answer behind it",
			tx.tried, tx.keyups)
	}
	notIdentified(t, s)

	// With the channel clear the same station does both, in that order, as
	// two transmissions: the limit is why the first attempt went that way.
	tx.refuse, tx.tried = nil, nil
	s2, err := New(cfg, oneFrameWait{refusableWait{refusableBatch{tx}}})
	if err != nil {
		t.Fatal(err)
	}
	s2.SetListen(true)
	s2.handlePing(context.Background(), &wire.Frame{Type: wire.TypePing, Src: "SM0ABC", Dst: "W1AW",
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}}}, time.Now())
	if len(tx.keyups) != 2 || len(tx.keyups[0]) != 1 || tx.keyups[0][0] != wire.TypeID ||
		len(tx.keyups[1]) != 1 || tx.keyups[1][0] != wire.TypePong {
		t.Fatalf("on a clear channel the answer went as %v; want the identification, then the PONG", tx.keyups)
	}
	if s2.idLapsed() {
		t.Error("the station identified ahead of its answer and does not count it")
	}
}
