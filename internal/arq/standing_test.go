package arq

import "testing"

// Standing is what the session holds, each field its own and each followed
// when it changes: run's startup line is built from it, and the test of
// that line can only be as good as this.
func TestStandingIsWhatTheSessionHolds(t *testing.T) {
	for _, want := range []Standing{
		{MyCall: "W1AW"},
		{MyCall: "W1AW", Digipeat: true},
		{MyCall: "SM0ABC-7", AnswerProbes: true},
	} {
		ea, _, _ := newPair()
		cfg := DefaultConfig()
		cfg.MyCall, cfg.Digipeat, cfg.AnswerProbes = want.MyCall, want.Digipeat, want.AnswerProbes
		s, err := New(cfg, ea)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Standing(); got != want {
			t.Errorf("a session made as %+v stands as %+v", want, got)
		}

		s.SetListen(true)
		want.Listening = true
		if got := s.Standing(); got != want {
			t.Errorf("after SetListen(true): %+v, want %+v", got, want)
		}
		// Listening is the offer to answer, which stands while the station is
		// doing something else, and not the idle state that shows it.
		s.mu.Lock()
		s.state = StateConnected
		s.mu.Unlock()
		if got := s.Standing(); got != want {
			t.Errorf("in a session, having been told to listen: %+v, want %+v", got, want)
		}
		s.mu.Lock()
		s.state = StateListening
		s.mu.Unlock()
		s.SetAnswerProbes(!want.AnswerProbes)
		want.AnswerProbes = !want.AnswerProbes
		if err := s.SetCallsigns("N0CALL"); err != nil {
			t.Fatal(err)
		}
		want.MyCall = "N0CALL"
		s.SetListen(false)
		want.Listening = false
		if got := s.Standing(); got != want {
			t.Errorf("after a new callsign, probe answering turned over and SetListen(false): %+v, want %+v", got, want)
		}
	}
}
