package arq

import (
	"testing"
	"time"
)

// The identification interval a station is built with is held inside the
// regulatory envelope whatever it was asked for (SPEC §30.7: it "MUST NOT
// exceed 10 minutes. It cannot be disabled", and one outside (0, 10 min] is
// replaced by the default). No shipped configuration sets it today, which is
// why nothing noticed the clamp having no test; the day a flag or a
// configuration key reaches it, this is the rule that key must not get past.
// Zero and a negative interval would identify on every tick, which is not
// the hazard; a day is, and so is a nanosecond over the limit.
func TestAnIdentificationIntervalOutsideTheLimitIsReplaced(t *testing.T) {
	const def = 9 * time.Minute
	for _, c := range []struct {
		asked, want time.Duration
	}{
		{0, def},
		{-time.Second, def},
		{time.Nanosecond, time.Nanosecond},
		{time.Second, time.Second},
		{def, def},
		{10 * time.Minute, 10 * time.Minute},
		{10*time.Minute + time.Nanosecond, def},
		{24 * time.Hour, def},
		{time.Duration(1<<63 - 1), def},
	} {
		cfg := DefaultConfig()
		cfg.MyCall = "W1AW"
		cfg.IDInterval = c.asked
		s, err := New(cfg, &recordingTx{})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.cfg.IDInterval; got != c.want {
			t.Errorf("asked to identify every %v, the station identifies every %v; want %v", c.asked, got, c.want)
		}
		// And the interval is what the timer reads: just short of it the
		// station does not yet owe an identification, and at it, it does.
		s.mu.Lock()
		s.lastIDAt = time.Now().Add(-c.want + time.Minute)
		s.mu.Unlock()
		if c.want > time.Minute && s.idLapsed() {
			t.Errorf("asked for %v: an identification is due a minute before the %v interval is up", c.asked, c.want)
		}
		s.mu.Lock()
		s.lastIDAt = time.Now().Add(-c.want)
		s.mu.Unlock()
		if !s.idLapsed() {
			t.Errorf("asked for %v: no identification is due %v after the last", c.asked, c.want)
		}
	}
	if got := DefaultConfig().IDInterval; got != def {
		t.Errorf("the default identification interval is %v; the limit's replacement is %v", got, def)
	}
}
