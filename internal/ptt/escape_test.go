package ptt

import (
	"fmt"
	"testing"
)

// lines is a DTR/RTS pair as the radio sees it between two escape calls.
type lines struct{ dtr, rts bool }

func (l lines) String() string { return fmt.Sprintf("DTR=%v RTS=%v", l.dtr, l.rts) }

func (l lines) apply(t *testing.T, op uintptr) lines {
	t.Helper()
	switch op {
	case setRTS:
		l.rts = true
	case clrRTS:
		l.rts = false
	case setDTR:
		l.dtr = true
	case clrDTR:
		l.dtr = false
	default:
		t.Fatalf("unknown escape code %d", op)
	}
	return l
}

// keyedBy is what keys the radio in each mode: the Digirig's RTS, a plain DTR
// cable, and the AIOC's stock composite of DTR asserted with RTS low.
func keyedBy(mode string, l lines) bool {
	switch mode {
	case "rts":
		return l.rts
	case "dtr":
		return l.dtr
	case "dtr-rts":
		return l.dtr && !l.rts
	}
	panic("unknown mode " + mode)
}

var everyLineState = []lines{{false, false}, {false, true}, {true, false}, {true, true}}

// Windows changes one line per call, so an unkey passes through a state the
// radio can see after every call. The first call must release the radio,
// whatever the lines were: the idle sequence runs straight after opening a
// port whose driver may have raised both, and on every release.
func TestEscapeIdleUnkeysOnTheFirstCall(t *testing.T) {
	for _, mode := range []string{"rts", "dtr", "dtr-rts"} {
		_, idle, err := escapeSequences(mode)
		if err != nil {
			t.Fatal(err)
		}
		for _, start := range everyLineState {
			l := start
			for i, op := range idle {
				l = l.apply(t, op)
				if keyedBy(mode, l) {
					t.Errorf("%s from %v: still keyed after idle call %d (%v)", mode, start, i+1, l)
				}
			}
			if l.dtr || l.rts {
				t.Errorf("%s from %v: idle left %v, want both lines low", mode, start, l)
			}
		}
	}
}

// Keying must end keyed from any state, and a composite mode must never show
// the radio both lines high on the way: the line that has to be low goes low
// before the other goes up.
func TestEscapeKeyReachesTheKeyedState(t *testing.T) {
	for _, mode := range []string{"rts", "dtr", "dtr-rts"} {
		key, _, err := escapeSequences(mode)
		if err != nil {
			t.Fatal(err)
		}
		for _, start := range everyLineState {
			l := start
			for i, op := range key {
				l = l.apply(t, op)
				if mode == "dtr-rts" && l.dtr && l.rts && i < len(key)-1 {
					t.Errorf("%s from %v: both lines high after key call %d", mode, start, i+1)
				}
			}
			if !keyedBy(mode, l) {
				t.Errorf("%s from %v: key left %v, which does not key the radio", mode, start, l)
			}
		}
	}
}

func TestEscapeRejectsAnUnknownMode(t *testing.T) {
	if _, _, err := escapeSequences("cts"); err == nil {
		t.Fatal("an unimplemented modem control line must be refused")
	}
}
