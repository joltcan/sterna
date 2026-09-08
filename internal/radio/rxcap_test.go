package radio

import (
	"errors"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
)

// A fake mode ladder for AtRxCappedRung: it records where it sits and how it
// was stepped, and satisfies the modeLadder and modeIndexer surfaces that the
// cap uses. It carries only the ladder methods AtRxCappedRung touches.
type fakeLadder struct {
	names []string // index 0 is the most robust rung
	idx   int
	ceil  int
}

func (f *fakeLadder) TxMode() string   { return f.names[f.idx] }
func (f *fakeLadder) TxModeIndex() int { return f.idx }
func (f *fakeLadder) ModeIndex(name string) (int, bool) {
	for i, n := range f.names {
		if n == name {
			return i, true
		}
	}
	return 0, false
}
func (f *fakeLadder) StepDown() bool {
	if f.idx == 0 {
		return false
	}
	f.idx--
	return true
}
func (f *fakeLadder) StepUp() bool {
	if f.idx >= f.ceil {
		return false
	}
	f.idx++
	return true
}

// cappableModem satisfies phy.Modem so it can sit in a Radio, but only the
// ladder methods matter here. The rest panic: AtRxCappedRung must never reach
// them (with MaxTransmit==0 the StepDown guard skips FrameDuration/MaxPayload),
// and a panic is the alarm if a change ever makes it.
type cappableModem struct{ *fakeLadder }

func (m *cappableModem) Name() string                     { panic("unused") }
func (m *cappableModem) SampleRate() int                  { return 48000 }
func (m *cappableModem) MaxPayload() int                  { panic("unused") }
func (m *cappableModem) Modulate([]byte) ([]int16, error) { panic("unused") }
func (m *cappableModem) FrameDuration(int) time.Duration  { panic("unused") }
func (m *cappableModem) NewReceiver() phy.Receiver        { panic("unused") }

func ladderRadio(rxMode string, startIdx int) *Radio {
	l := &fakeLadder{names: []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4", "QAM64-1/2", "QAM64-3/4"}, idx: startIdx, ceil: startIdx}
	return &Radio{modem: &cappableModem{l}, rxMode: rxMode}
}

func TestAtRxCappedRung(t *testing.T) {
	t.Run("caps down to the received rung and restores", func(t *testing.T) {
		r := ladderRadio("QPSK-1/2", 6) // tx at ceiling QAM64-3/4, rx decoded at QPSK-1/2
		var sawTx string
		err := r.AtRxCappedRung(func() error {
			sawTx = r.modem.(*cappableModem).TxMode()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if sawTx != "QPSK-1/2" {
			t.Errorf("the acknowledgement was sent at %s, not capped to the decoded rung QPSK-1/2", sawTx)
		}
		if got := r.modem.(*cappableModem).TxMode(); got != "QAM64-3/4" {
			t.Errorf("the rung was left at %s, not restored to the ceiling QAM64-3/4", got)
		}
	})

	t.Run("never steps up when the rung is already below the received one", func(t *testing.T) {
		// The rater has already walked us to QPSK-1/2; the caller's data
		// happens to decode at a higher rung. The cap must not raise us.
		r := ladderRadio("QAM64-3/4", 1) // tx at QPSK-1/2, rx decoded at QAM64-3/4
		var sawTx string
		if err := r.AtRxCappedRung(func() error { sawTx = r.modem.(*cappableModem).TxMode(); return nil }); err != nil {
			t.Fatal(err)
		}
		if sawTx != "QPSK-1/2" {
			t.Errorf("the cap raised the rung to %s; it must only ever lower", sawTx)
		}
	})

	t.Run("no received mode yet: sends unchanged", func(t *testing.T) {
		r := ladderRadio("", 6)
		var sawTx string
		if err := r.AtRxCappedRung(func() error { sawTx = r.modem.(*cappableModem).TxMode(); return nil }); err != nil {
			t.Fatal(err)
		}
		if sawTx != "QAM64-3/4" {
			t.Errorf("with no decoded frame yet the ack went at %s, not the ceiling", sawTx)
		}
	})

	t.Run("restores even when the send fails", func(t *testing.T) {
		r := ladderRadio("QPSK-1/2", 6)
		want := errors.New("send failed")
		if err := r.AtRxCappedRung(func() error { return want }); !errors.Is(err, want) {
			t.Fatalf("error not propagated: %v", err)
		}
		if got := r.modem.(*cappableModem).TxMode(); got != "QAM64-3/4" {
			t.Errorf("rung left at %s after a failed send, not restored", got)
		}
	})
}
