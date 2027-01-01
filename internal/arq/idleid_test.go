package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// idleStation is a station with no session, on a radio that writes down each
// keyup, that identified a moment ago.
func idleStation(t *testing.T, tx Transceiver, change func(*Config)) *Session {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	if change != nil {
		change(&cfg)
	}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	s.markIdentified()
	return s
}

// look is one look at the timers with the last identification this long ago,
// as the run loop makes it.
func look(s *Session, ago time.Duration) {
	s.mu.Lock()
	s.lastIDAt = time.Now().Add(-ago)
	s.mu.Unlock()
	s.dropIfPeerHasGone(context.Background())
	s.maybeIdentify(context.Background())
}

// Whatever a station with no session sends, an identification follows it
// within the interval, unless one went with it. The timer used to identify
// only for a station in a session, so a frame repeated for others, or a probe
// asked or answered, sent within nine minutes of the last identification was
// the last thing the station transmitted.
func TestAnIdleStationsLastTransmissionIsIdentified(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name     string
		change   func(*Config)
		transmit func(t *testing.T, s *Session)
		want     string
	}{
		{"a frame repeated for others", func(c *Config) { c.Digipeat = true }, func(t *testing.T, s *Session) {
			f := &wire.Frame{Type: wire.TypeData, Session: 9, Seq: 1, Payload: []byte("x")}
			if err := wire.SetPath(f, wire.Path{Hops: []string{"W1AW"}, Origin: "SM0ABC"}); err != nil {
				t.Fatal(err)
			}
			s.handleIncoming(ctx, encoded(t, f))
		}, "DATA"},
		{"a probe nobody answered", nil, func(t *testing.T, s *Session) {
			s.probeWait, s.probeDeadline = time.Millisecond, time.Millisecond
			var out ProbeOutcome
			if err := s.probe(ctx, "SM0ABC", &out, ctx); err == nil {
				t.Fatal("the probe was answered")
			}
		}, "PING"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := newDGRadio()
			s := idleStation(t, tx, c.change)
			c.transmit(t, s)
			if got := shape(tx.sent()); got != c.want {
				t.Fatalf("transmitted %q, want %q alone: the station had just identified", got, c.want)
			}
			look(s, s.cfg.IDInterval-time.Minute)
			if got := shape(tx.sent()); got != c.want {
				t.Errorf("identified before the interval was up: %q", got)
			}
			look(s, s.cfg.IDInterval)
			if got := shape(tx.sent()); got != c.want+" | ID" {
				t.Fatalf("after the interval the station had transmitted %q, want its identification after the %s", got, c.want)
			}
			if f := tx.sent()[1][0].f; f.Session != 0 || string(f.Payload) != "W1AW" {
				t.Errorf("identified as %q citing session %#x", f.Payload, f.Session)
			}
			// Nothing has gone out since, so nothing more is owed.
			for i := 0; i < 3; i++ {
				look(s, s.cfg.IDInterval)
			}
			if n := tx.Keyups(); n != 2 {
				t.Errorf("%d transmissions from a station with nothing to identify", n)
			}
		})
	}
}

// The identification owed as a session or a call ends is attempted for five
// seconds. On a channel busy for longer it used to be forgotten there; it is
// owed until it goes out, and does at the first look that finds the channel
// clear, not an interval later: the communication it belongs to is over.
func TestAnIdentificationABusyChannelHeldBackIsStillOwed(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		end  func(t *testing.T, s *Session, tx *dgRadio)
	}{
		{"a session dropped", func(t *testing.T, s *Session, tx *dgRadio) {
			putIn(s, StateConnected, "N0CALL", 0x1234)
			if err := s.sendFrame(ctx, wire.TypeAck, "", wire.ReasonNormal, nil); err != nil {
				t.Fatal(err)
			}
			tx.refuse = true
			if err := s.abort(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"a disconnect", func(t *testing.T, s *Session, tx *dgRadio) {
			s.cfg.AckTimeout = time.Millisecond
			putIn(s, StateConnected, "N0CALL", 0x1234)
			if err := s.sendFrame(ctx, wire.TypeAck, "", wire.ReasonNormal, nil); err != nil {
				t.Fatal(err)
			}
			tx.refuse = true
			if err := s.disconnect(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"a call that failed", func(t *testing.T, s *Session, tx *dgRadio) {
			s.cfg.AckTimeout = time.Millisecond
			putIn(s, StateConnecting, "N0CALL", 0x1234)
			if err := s.sendFrame(ctx, wire.TypeConnect, "N0CALL", wire.ReasonNormal, nil); err != nil {
				t.Fatal(err)
			}
			tx.refuse = true
			s.failCall()
			s.identifyIfOwed(ctx)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := newDGRadio()
			s := idleStation(t, tx, nil)
			c.end(t, s, tx)
			before := tx.Keyups()
			for i := 0; i < 3; i++ { // the channel is still busy
				look(s, time.Minute)
			}
			tx.refuse = false
			look(s, time.Minute)
			look(s, time.Minute)
			if n := tx.Keyups() - before; n != 1 {
				t.Fatalf("%d transmissions once the channel had cleared, want the one identification owed: %q", n, shape(tx.sent()))
			}
			last := tx.sent()[len(tx.sent())-1]
			if len(last) != 1 || last[0].f.Type != wire.TypeID {
				t.Errorf("the station ended on %q", shape(tx.sent()))
			}
		})
	}
}

// The run loop reaches it, and a station that is stopped first identifies on
// its way out.
func TestAnIdleStationIdentifiesFromTheRunLoopAndAsItStops(t *testing.T) {
	for _, c := range []struct {
		name string
		ago  time.Duration
		stop bool
	}{
		{"the interval runs out", 9 * time.Minute, false},
		{"stopped before it does", time.Minute, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := newDGRadio()
			s := idleStation(t, tx, nil)
			if err := s.sendFrame(context.Background(), wire.TypePing, "SM0ABC", wire.ReasonNormal, nil); err != nil {
				t.Fatal(err)
			}
			s.lastIDAt = time.Now().Add(-c.ago)
			s.timerCheck = 5 * time.Millisecond
			st := runStation(t, s)
			if c.stop {
				st.cancel()
				<-s.stopped
			}
			deadline := time.Now().Add(20 * time.Second)
			for tx.Keyups() < 2 {
				if time.Now().After(deadline) || c.stop {
					t.Fatalf("transmitted %q and never identified", shape(tx.sent()))
				}
				time.Sleep(2 * time.Millisecond)
			}
			if got := shape(tx.sent()); got != "PING | ID" {
				t.Errorf("transmitted %q", got)
			}
		})
	}
}

// The timers are looked at every thirty seconds, so an interval set to the
// ten-minute ceiling has to be answered at the look before it runs out.
func TestTheTenMinuteCeilingAllowsForTheTimersTick(t *testing.T) {
	tx := newDGRadio()
	s := idleStation(t, tx, func(c *Config) { c.IDInterval = 10 * time.Minute })
	putIn(s, StateConnected, "N0CALL", 0x1234)
	s.sessionOpened("N0CALL")
	look(s, 9*time.Minute)
	if n := tx.Keyups(); n != 0 {
		t.Fatalf("identified after nine minutes of a ten-minute interval")
	}
	look(s, 10*time.Minute-idCheckInterval+time.Millisecond)
	if got := shape(tx.sent()); got != "ID" {
		t.Errorf("at the last look inside ten minutes the station had sent %q; the next is after them", got)
	}
}
