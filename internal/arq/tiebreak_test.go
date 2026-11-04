package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// The crossed-call tiebreak folds case in ASCII alone, as wire.SameCall does
// (SPEC §10.12), so the two ends of a crossing reach opposite answers by the
// same rule. Upper-casing in Unicode put "SM0åA" ahead of "SM0ÅB", where the
// folded octets put "SM0ÅB" first (Å is C3 85, å is C3 A5): a peer applying
// the rule as written would also have found its own call the winner, and both
// would have waited for an answer neither sent. ASCII letters still fold, or
// a lower-case configuration would sort after every upper-case callsign.
func TestTheCrossedCallTiebreakFoldsInASCIIAlone(t *testing.T) {
	for _, c := range []struct {
		me, them string
		answers  bool // their call wins, so this station answers it
	}{
		{"SM0åA", "SM0ÅB", true},
		{"SM0ÅB", "SM0åA", false},
		{"n0call", "W1AW", false},
		{"w1aw", "N0CALL", true},
	} {
		t.Run(c.me+" against "+c.them, func(t *testing.T) {
			ea, eb, _ := newPair()
			cfg := DefaultConfig()
			cfg.MyCall = c.me
			s, err := New(cfg, ea)
			if err != nil {
				t.Fatal(err)
			}
			putIn(s, StateConnecting, c.them, 0x1234)

			s.dispatch(context.Background(), &wire.Frame{Type: wire.TypeConnect, Src: c.them, Dst: c.me, Session: 0x5a})

			var answered bool
			for _, f := range sentSince(eb.inbox) {
				answered = answered || (f.Type == wire.TypeConnAck && f.Reason == wire.ReasonNormal)
			}
			if answered != c.answers {
				t.Errorf("%s answered the crossing call from %s: %v, want %v", c.me, c.them, answered, c.answers)
			}
		})
	}
}
