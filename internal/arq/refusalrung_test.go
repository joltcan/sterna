package arq

import (
	"context"
	"sync"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// A refusing CONNACK must go out at the calling rung, exactly as the accepting
// one does. A caller on a marginal path has no session to adapt with; a refusal
// it cannot demodulate reads as silence and burns its whole retry budget on a
// station that did in fact answer. §30.4.1 states this as an unqualified MUST,
// and it applies to the refusals as much as the acceptance — a busy station
// adapted to a high rung with its current peer would otherwise answer a new
// caller at that rung.
//
// ackRecorder is a stepping transceiver that records the transmit rung in
// force at each Send, so the test can see which rung a refusal went out on.
type ackRecorder struct {
	*fakeStepper
	mu    sync.Mutex
	sends []recordedSend
}

type recordedSend struct {
	typ    wire.Type
	mode   string
	reason wire.Reason
}

func (a *ackRecorder) Send(_ context.Context, raw []byte) error {
	f, err := wire.Decode(raw)
	a.mu.Lock()
	if err == nil {
		a.sends = append(a.sends, recordedSend{f.Type, a.TxMode(), f.Reason})
	}
	a.mu.Unlock()
	return nil
}
func (a *ackRecorder) Frames() <-chan []byte { return make(chan []byte) }
func (a *ackRecorder) Busy() bool            { return false }

func (a *ackRecorder) connackModes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, s := range a.sends {
		if s.typ == wire.TypeConnAck {
			out = append(out, s.mode)
		}
	}
	return out
}

func TestARefusingConnackGoesOutAtTheCallingRung(t *testing.T) {
	// A ladder with the station sitting at its ceiling, as a station adapted
	// high with a current peer would be. The calling rung is one above the
	// floor: atTheCallingRung steps to the bottom, then one back up.
	ladder := []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4"}
	const callingRung = "QPSK-1/2"

	tx := &ackRecorder{fakeStepper: &fakeStepper{ladder: ladder, idx: len(ladder) - 1, ceil: len(ladder) - 1}}
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.Adapt = true // rate control on, so the calling-rung logic is live
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	if s.rate == nil {
		t.Fatal("rate control did not initialise, so the calling-rung logic is inert and this test proves nothing")
	}

	// Not listening: an inbound CONNECT is refused with ReasonNotAccepting.
	s.dispatch(context.Background(), &wire.Frame{
		Type: wire.TypeConnect, Src: "W1AW", Dst: "N0CALL", Session: 5})

	modes := tx.connackModes()
	if len(modes) != 1 {
		t.Fatalf("expected exactly one refusing CONNACK, got %d (%v)", len(modes), modes)
	}
	if modes[0] != callingRung {
		t.Errorf("the refusing CONNACK went out at %s, not the calling rung %s: a caller on a "+
			"marginal path cannot decode it, and a refusal it cannot decode is the silence the "+
			"protocol forbids", modes[0], callingRung)
	}
	// The ladder is restored afterwards, as atTheCallingRung promises.
	if got := tx.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the transmit rung was left at %s, not restored to the ceiling QAM16-3/4", got)
	}
}

// The same for the busy refusal a station calling out, or tearing a session
// down, gives any other caller: the caller has never heard us either, so it
// goes at the calling rung too, and it leaves the call or the teardown exactly
// as it was.
func TestABusyRefusalGoesOutAtTheCallingRung(t *testing.T) {
	ladder := []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4"}
	const callingRung = "QPSK-1/2"

	for _, c := range []struct {
		name  string
		state State
		peer  string
	}{
		{"calling out", StateConnecting, "SM0ABC"},
		{"tearing a session down", StateDisconnecting, "N0CALL"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := &ackRecorder{fakeStepper: &fakeStepper{ladder: ladder, idx: len(ladder) - 1, ceil: len(ladder) - 1}}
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
			s.SetListen(true)
			s.mu.Lock()
			s.state, s.peer, s.sessID = c.state, c.peer, 0x1234
			s.mu.Unlock()

			s.dispatch(context.Background(), &wire.Frame{
				Type: wire.TypeConnect, Src: "K9XYZ", Dst: "W1AW", Session: 0x33})

			tx.mu.Lock()
			sends := append([]recordedSend(nil), tx.sends...)
			tx.mu.Unlock()
			// The identification follows, since this transceiver cannot put
			// the two in one transmission, and goes at the same rung.
			if len(sends) != 2 || sends[0].typ != wire.TypeConnAck || sends[0].reason != wire.ReasonBusy ||
				sends[1].typ != wire.TypeID {
				t.Fatalf("the station %s answered K9XYZ with %+v, want one busy CONNACK and then its ID", c.name, sends)
			}
			for _, sent := range sends {
				if sent.mode != callingRung {
					t.Errorf("the busy refusal's %s went out at %s, not the calling rung %s", sent.typ, sent.mode, callingRung)
				}
			}
			if got := tx.TxMode(); got != "QAM16-3/4" {
				t.Errorf("the transmit rung was left at %s, not restored to the ceiling QAM16-3/4", got)
			}
			if st, p, id := s.State(), s.Peer(), s.SessionID(); st != c.state || p != c.peer || id != 0x1234 {
				t.Errorf("refusing K9XYZ left the station %s with %q, session %#x; want %s with %q untouched",
					st, p, id, c.state, c.peer)
			}
		})
	}
}
