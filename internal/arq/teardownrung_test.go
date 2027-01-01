package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// hearingRecorder is ackRecorder on a transceiver that can also hear: what is
// queued on inbox arrives as if from the air, so a teardown can be driven
// through its wait for the DISCACK by hand.
type hearingRecorder struct {
	*ackRecorder
	inbox chan []byte
}

func (h *hearingRecorder) Frames() <-chan []byte { return h.inbox }

func encoded(t *testing.T, f *wire.Frame) []byte {
	t.Helper()
	f.Version = wire.Version
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (a *ackRecorder) recorded() []recordedSend {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]recordedSend(nil), a.sends...)
}

var teardownLadder = []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4"}

// Every frame of a teardown goes at the calling rung: the DISC, the DISCACK
// answering it whichever way it arrives, and the identifications that end the
// exchange at both ends — the disconnecting station's after its wait, the
// answering station's ahead of its DISCACK, and the shutdown's ahead of its
// DISC. Like a call, a teardown has nothing after it for rate control to learn
// from, and the station answering a DISC has often only received, so its own
// rung may still be the ceiling it was configured with.
//
// Measured on the air: twelve 2000-byte transfers between two stations
// configured at QAM64-3/4. In the ten whose DISC was decoded, the answering
// station's DISCACK went at that untouched ceiling and none was decoded,
// while its CONNACK at the calling rung was decoded in all twelve. The ladder
// here stands in for that one, at its ceiling.
func TestEveryTeardownFrameGoesOutAtTheCallingRung(t *testing.T) {
	const callingRung, ceiling = "QPSK-1/2", "QAM16-3/4"
	disc := func() *wire.Frame {
		return &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11}
	}

	for _, c := range []struct {
		name     string
		heard    []*wire.Frame
		drive    func(ctx context.Context, s *Session)
		want     []wire.Type
		shutdown bool
	}{
		{"answering the peer's DISC", nil,
			func(ctx context.Context, s *Session) { s.dispatch(ctx, disc()) },
			[]wire.Type{wire.TypeID, wire.TypeDiscAck}, false},
		{"answering a repeated DISC for the session just closed", nil,
			func(ctx context.Context, s *Session) {
				s.finishSession("N0CALL")
				s.dispatch(ctx, disc())
			},
			[]wire.Type{wire.TypeID, wire.TypeDiscAck}, false},
		{"disconnecting, and answered",
			[]*wire.Frame{{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11}},
			func(ctx context.Context, s *Session) { _ = s.disconnect(ctx) },
			[]wire.Type{wire.TypeDisc, wire.TypeID}, false},
		{"disconnecting, the peer's DISC crossing ours",
			[]*wire.Frame{disc()},
			func(ctx context.Context, s *Session) { _ = s.disconnect(ctx) },
			[]wire.Type{wire.TypeDisc, wire.TypeID, wire.TypeDiscAck}, false},
		{"shutting down while connected", nil,
			func(ctx context.Context, s *Session) {
				done, cancel := context.WithCancel(ctx)
				cancel()
				_ = s.Run(done)
			},
			[]wire.Type{wire.TypeID, wire.TypeDisc}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := &hearingRecorder{
				ackRecorder: &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: len(teardownLadder) - 1, ceil: len(teardownLadder) - 1}},
				inbox:       make(chan []byte, 4),
			}
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			cfg.Adapt = true
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			if s.rate == nil {
				t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
			}
			putIn(s, StateConnected, "N0CALL", 0x11)
			for _, f := range c.heard {
				tx.inbox <- encoded(t, f)
			}

			c.drive(context.Background(), s)

			sends := tx.recorded()
			if len(sends) != len(c.want) {
				t.Fatalf("transmitted %+v, want the types %v", sends, c.want)
			}
			for i, got := range sends {
				if got.typ != c.want[i] {
					t.Fatalf("transmitted %+v, want the types %v", sends, c.want)
				}
				if got.mode != callingRung {
					t.Errorf("the %v went out at %s, not the calling rung %s: a teardown frame the far end "+
						"cannot demodulate is lost outright, and nothing repeats it", got.typ, got.mode, callingRung)
				}
			}
			if got := tx.TxMode(); got != ceiling {
				t.Errorf("the transmit rung was left at %s, not restored to %s", got, ceiling)
			}
			// A shutdown only says goodbye; the process is ending, and the
			// session with it.
			if st := s.State(); !c.shutdown && (st == StateConnected || st == StateDisconnecting) {
				t.Errorf("after the teardown the station is still %s", st)
			}
		})
	}
}

// The identification a connected station makes on its timer goes at the
// calling rung too, and for the reason the teardown's does: a station that has
// only received may still be at its configured ceiling, which the far end of a
// path that carries that rung one way only hears as a header and nothing else.
// An identification it cannot demodulate identifies nobody.
func TestThePeriodicIdentificationGoesOutAtTheCallingRung(t *testing.T) {
	const callingRung, ceiling = "QPSK-1/2", "QAM16-3/4"
	tx := &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: len(teardownLadder) - 1, ceil: len(teardownLadder) - 1}}
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.Adapt = true
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	if s.rate == nil {
		t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
	}
	putIn(s, StateConnected, "N0CALL", 0x11)

	s.maybeIdentify(context.Background()) // never identified, so the interval has lapsed

	sends := tx.recorded()
	if len(sends) != 1 || sends[0].typ != wire.TypeID {
		t.Fatalf("the timer transmitted %+v, want one identification", sends)
	}
	if sends[0].mode != callingRung {
		t.Errorf("the periodic identification went out at %s, not the calling rung %s", sends[0].mode, callingRung)
	}
	if got := tx.TxMode(); got != ceiling {
		t.Errorf("the transmit rung was left at %s, not restored to %s", got, ceiling)
	}
}

// A repeated DISC for the session just closed can arrive while the station is
// already in its next session, at the rung that session has reached. The
// answer borrows the calling rung and gives it back: the session under way
// keeps its rung, its peer and its identifier.
func TestARepeatedDiscIsAnsweredWithoutDisturbingTheNextSession(t *testing.T) {
	const callingRung, current = "QPSK-1/2", "QAM16-1/2"
	tx := &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: 3, ceil: len(teardownLadder) - 1}}
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.Adapt = true
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	if s.rate == nil {
		t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
	}
	putIn(s, StateConnected, "K9XYZ", 0x22)
	s.mu.Lock()
	s.lastID = 0x11
	s.mu.Unlock()

	s.dispatch(context.Background(), &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})

	sends := tx.recorded()
	if len(sends) != 2 || sends[0].typ != wire.TypeID || sends[1].typ != wire.TypeDiscAck {
		t.Fatalf("the repeated DISC was answered %+v, want the identification and one DISCACK", sends)
	}
	for _, sent := range sends {
		if sent.mode != callingRung {
			t.Errorf("the re-answer's %s went at %s, not the calling rung %s: the rung held now is the "+
				"next session's and says nothing about the way back to the peer being answered", sent.typ, sent.mode, callingRung)
		}
	}
	if got := tx.TxMode(); got != current {
		t.Errorf("the session under way was left at %s, not its own %s", got, current)
	}
	if st, peer := s.State(), s.Peer(); st != StateConnected || peer != "K9XYZ" {
		t.Errorf("the session under way became %s with %q; the repeat must change nothing", st, peer)
	}
	s.mu.Lock()
	sess := s.sessID
	s.mu.Unlock()
	if sess != 0x22 {
		t.Errorf("the session identifier became %#x, want the current 0x22 kept", sess)
	}
}

// With adaptation off the operator pinned the mode and meant it, at the end of
// a session as at its start: every teardown frame goes at the pinned mode, and
// the ladder is never touched.
func TestATeardownKeepsAPinnedMode(t *testing.T) {
	const pinned = "QAM16-3/4"
	newPinned := func(t *testing.T) (*Session, *hearingRecorder) {
		t.Helper()
		tx := &hearingRecorder{
			ackRecorder: &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: len(teardownLadder) - 1, ceil: len(teardownLadder) - 1}},
			inbox:       make(chan []byte, 4),
		}
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		cfg.Adapt = false
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		putIn(s, StateConnected, "N0CALL", 0x11)
		return s, tx
	}
	check := func(t *testing.T, tx *hearingRecorder, want []wire.Type) {
		t.Helper()
		sends := tx.recorded()
		if len(sends) != len(want) {
			t.Fatalf("transmitted %+v, want the types %v", sends, want)
		}
		for i, got := range sends {
			if got.typ != want[i] || got.mode != pinned {
				t.Errorf("transmitted %+v, want the types %v all at the pinned %s", sends, want, pinned)
				break
			}
		}
		if tx.downs != 0 {
			t.Errorf("the ladder was stepped down %d times with adaptation off", tx.downs)
		}
	}

	t.Run("answering a DISC", func(t *testing.T) {
		s, tx := newPinned(t)
		s.dispatch(context.Background(), &wire.Frame{Type: wire.TypeDisc, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
		check(t, tx, []wire.Type{wire.TypeID, wire.TypeDiscAck})
	})
	t.Run("disconnecting", func(t *testing.T) {
		s, tx := newPinned(t)
		tx.inbox <- encoded(t, &wire.Frame{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
		_ = s.disconnect(context.Background())
		check(t, tx, []wire.Type{wire.TypeDisc, wire.TypeID})
	})
	t.Run("identifying on the timer", func(t *testing.T) {
		s, tx := newPinned(t)
		s.maybeIdentify(context.Background())
		check(t, tx, []wire.Type{wire.TypeID})
	})
}

// A ladder already below the calling rung stays where it is, for a teardown as
// for a call: the session went there on rate control's own evidence, and the
// borrow neither climbs nor leaves it moved.
func TestATeardownFromBelowTheCallingRungStaysThere(t *testing.T) {
	tx := &hearingRecorder{
		ackRecorder: &ackRecorder{fakeStepper: &fakeStepper{ladder: teardownLadder, idx: 0, ceil: len(teardownLadder) - 1}},
		inbox:       make(chan []byte, 4),
	}
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	cfg.Adapt = true
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	if s.rate == nil {
		t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	tx.inbox <- encoded(t, &wire.Frame{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11})

	_ = s.disconnect(context.Background())

	sends := tx.recorded()
	if len(sends) != 2 || sends[0].typ != wire.TypeDisc || sends[1].typ != wire.TypeID {
		t.Fatalf("transmitted %+v, want a DISC and the closing ID", sends)
	}
	for _, got := range sends {
		if got.mode != "BPSK-1/2" {
			t.Errorf("the %v went at %s from a ladder at BPSK-1/2: a teardown goes no higher than the "+
				"calling rung, and does not climb above where the session already is", got.typ, got.mode)
		}
	}
	if got := tx.TxMode(); got != "BPSK-1/2" || tx.ups != 0 {
		t.Errorf("the ladder ended at %s after %d steps up, want it left at BPSK-1/2", got, tx.ups)
	}
}

// A teardown that hears nothing waits the acknowledgement timeout — times one
// plus the relays on a routed session, as a one-frame group's reply is waited
// for — and no longer: the DISCACK is the reply to one frame, which is what
// that timeout is set to cover. A timer never fires early, so the lower bound
// is exact; the upper one leaves a whole AckTimeout of slack for a loaded
// machine and still tells the right wait from twice it.
func TestATeardownThatHearsNothingWaitsTheAcknowledgementTimeout(t *testing.T) {
	const ack = 500 * time.Millisecond
	for _, c := range []struct {
		name string
		via  []string
	}{
		{"direct", nil},
		{"through one relay", []string{"SM3RLY"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ea, eb, _ := newPair()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			cfg.AckTimeout = ack
			s, err := New(cfg, ea)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", 0x11, c.via...)
			w := runStation(t, s)
			want := ack * time.Duration(1+len(c.via))

			done := make(chan error, 1)
			start := time.Now()
			go func() { done <- w.sess.Disconnect() }()
			if err := callReturns(t, done, 3*want); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took < want || took >= want+ack {
				t.Errorf("the unanswered teardown took %v, want %v (and less than %v)", took, want, want+ack)
			}
			var disc, id bool
			for _, f := range sentSince(eb.inbox) {
				disc = disc || f.Type == wire.TypeDisc
				id = id || f.Type == wire.TypeID
			}
			if !disc || !id {
				t.Errorf("the unanswered teardown sent DISC=%v and its closing ID=%v; want both", disc, id)
			}
		})
	}
}

// And it waits that long for a DISCACK that takes it, past the old fixed 2 s.
// Measured on the air, the DISCACK's header had been decoded up to 1.77 s
// after the DISC's audio ended, at 160 ms of airtime; at the calling rung it
// lasts 152 ms longer, and the answering station's TX delay may be lengthened
// in 200 ms steps. A route doubles the turnarounds a reply has to make, so
// through one relay the wait is twice as long, as a one-frame group's is.
func TestATeardownWaitsForALateDiscack(t *testing.T) {
	for _, c := range []struct {
		name string
		ack  time.Duration
		via  []string
	}{
		{"direct, at the default acknowledgement timeout", DefaultConfig().AckTimeout, nil},
		{"through one relay", 2 * time.Second, []string{"SM3RLY"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ea, eb, _ := newPair()
			cfg := DefaultConfig()
			cfg.MyCall = "W1AW"
			cfg.AckTimeout = c.ack
			s, err := New(cfg, ea)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnected, "N0CALL", 0x11, c.via...)
			w := runStation(t, s)

			done := make(chan error, 1)
			go func() { done <- w.sess.Disconnect() }()
			readFrame(t, eb.inbox, wire.TypeDisc)
			// Past the old 2 s, inside the wait owed.
			time.Sleep(2500 * time.Millisecond)
			for _, f := range sentSince(eb.inbox) {
				if f.Type == wire.TypeID {
					t.Fatal("the teardown had already given up and identified before its DISCACK, " +
						"2.5 s after the DISC")
				}
			}
			hear(t, ea, &wire.Frame{Type: wire.TypeDiscAck, Src: "N0CALL", Dst: "W1AW", Session: 0x11})
			if err := callReturns(t, done, 400*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			var id bool
			for _, f := range sentSince(eb.inbox) {
				id = id || f.Type == wire.TypeID
			}
			if !id {
				t.Error("the teardown ended without its closing identification")
			}
		})
	}
}
