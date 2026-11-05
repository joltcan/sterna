package arq

import (
	"fmt"
	"testing"
)

// A broadcast name is never this station's callsign or alias (D34). CQ and
// ALL name every station, so an identification under one identifies nobody,
// and a station answering to one could not be called: a frame addressed to a
// broadcast name is let in only as identification, a beacon or a general
// call. -mycall refused one; New and SetCallsigns, which every other way of
// setting the station's identifiers goes through, took it.
func TestABroadcastNameIsNeverThisStationsCallsign(t *testing.T) {
	ea, _, _ := newPair()
	for _, c := range []struct {
		mycall  string
		aliases []string
	}{
		{"CQ", nil},
		{"cq", nil},
		{"All", nil},
		{" ALL ", nil},
		{"W1AW", []string{"W1AW-1", "cq"}},
		{"W1AW", []string{"ALL"}},
	} {
		name := fmt.Sprintf("%q %q", c.mycall, c.aliases)
		cfg := DefaultConfig()
		cfg.MyCall, cfg.Aliases = c.mycall, append([]string(nil), c.aliases...)
		if _, err := New(cfg, ea); err == nil {
			t.Errorf("New took %s", name)
		}

		cfg = DefaultConfig()
		cfg.MyCall, cfg.Aliases = "SM0ABC", []string{"SM0ABC-1"}
		s, err := New(cfg, ea)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetCallsigns(c.mycall, c.aliases...); err == nil {
			t.Errorf("SetCallsigns took %s", name)
		}
		if got := s.callsigns(); fmt.Sprint(got) != fmt.Sprint([]string{"SM0ABC", "SM0ABC-1"}) {
			t.Errorf("a refused SetCallsigns(%s) left the station answering to %v", name, got)
		}
	}

	// Calls that merely contain one are stations like any other.
	cfg := DefaultConfig()
	cfg.MyCall, cfg.Aliases = "CQ1ABC", []string{"ALL-1"}
	if _, err := New(cfg, ea); err != nil {
		t.Errorf("New refused CQ1ABC with the alias ALL-1: %v", err)
	}
}
