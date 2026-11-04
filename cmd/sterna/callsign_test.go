package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/probe"
)

// The identifying call is checked before any hardware opens, and the value
// that comes back is the one the air, the TNC and the log all use.
func TestStationCallIsCheckedOnceAndUpperCased(t *testing.T) {
	for _, c := range []struct {
		in, want string
		refused  string // a fragment the refusal must contain, "" for accepted
	}{
		{"n0call", "N0CALL", ""},
		{" N0CALL-7 ", "N0CALL-7", ""},
		{"dl/n0call/p", "DL/N0CALL/P", ""},
		// Character classes are the application's business, not this check's:
		// a generic worldwide modem does not decide what a callsign looks like.
		{"n0call!", "N0CALL!", ""},
		// Upper-casing stops at ASCII, as callsign comparison does.
		{"n0cällé", "N0CäLLé", ""},
		{"", "", "required"},
		{"   ", "", "required"},
		// A forgotten value takes the next flag as the callsign: `-mycall -v`
		// used to identify as "-V".
		{"-v", "", "took the next flag"},
		{"-monitor", "", "took the next flag"},
		{"cq", "", "broadcast"},
		{"All", "", "broadcast"},
		{"N0 CALL", "", "-mycall"},
		{strings.Repeat("A", 256), "", "-mycall"},
	} {
		got, err := stationCall(c.in)
		switch {
		case c.refused == "" && err != nil:
			t.Errorf("stationCall(%q) refused: %v", c.in, err)
		case c.refused == "" && got != c.want:
			t.Errorf("stationCall(%q) = %q, want %q", c.in, got, c.want)
		case c.refused != "" && err == nil:
			t.Errorf("stationCall(%q) = %q, want it refused", c.in, got)
		case c.refused != "" && !strings.Contains(err.Error(), c.refused):
			t.Errorf("stationCall(%q): %v, want it to say %q", c.in, err, c.refused)
		}
	}
}

// A doubtful callsign is warned about and never refused: the operator is the
// licensee, and the placeholder the documentation uses is the likeliest bad
// value of all, since a newcomer pastes it.
func TestCallsignDoubtCatchesThePlaceholder(t *testing.T) {
	for _, c := range []struct {
		call  string
		doubt string // a fragment of the warning, "" for none
	}{
		{"N0CALL", "placeholder"},
		{"N0CALL-1", "placeholder"},
		{"DL/N0CALL/P", "placeholder"},
		{"X", "no digit"},
		{"NOCALL", "no digit"},
		{"ABC-1", "no digit"}, // the SSID's digit is not the call's
		{"K1ABC", ""},
		{"W1AW", ""},
		{"N0CALLS", ""},
		{"VK2/G4XYZ-15", ""},
	} {
		got := callsignDoubt(c.call)
		switch {
		case c.doubt == "" && got != "":
			t.Errorf("callsignDoubt(%q) = %q, want nothing", c.call, got)
		case c.doubt != "" && !strings.Contains(got, c.doubt):
			t.Errorf("callsignDoubt(%q) = %q, want it to mention %q", c.call, got, c.doubt)
		}
	}
}

// -probe-budget is held to the range PROBEBUDGET holds a client to, and
// refused with the same error rather than clamped or quietly replaced.
func TestProbeBudgetFlagHasTheCommandsFloor(t *testing.T) {
	for _, c := range []struct {
		d  time.Duration
		ok bool
	}{
		{probe.DefaultBudget, true},
		{probe.MinBudget, true},
		{probe.MaxBudget, true},
		{time.Millisecond, false},
		{probe.MinBudget - time.Nanosecond, false},
		{0, false}, // used to log budget=0s with the 60 s default in force
		{-5 * time.Second, false},
		{48 * time.Hour, false},
	} {
		err := checkProbeBudget(c.d)
		var be *probe.BudgetError
		switch {
		case c.ok && err != nil:
			t.Errorf("-probe-budget %v refused: %v", c.d, err)
		case !c.ok && err == nil:
			t.Errorf("-probe-budget %v accepted", c.d)
		case !c.ok && !errors.As(err, &be):
			t.Errorf("-probe-budget %v: %v is not the BudgetError PROBEBUDGET answers with", c.d, err)
		case !c.ok && !strings.Contains(err.Error(), "-probe-budget"):
			t.Errorf("-probe-budget %v: the refusal does not name the flag: %v", c.d, err)
		}
	}
}
