package arq

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// MYCALL is the first thing every host program sends, and SetCallsigns is
// where it lands: from then on the callsign the client gave is the one this
// station identifies with and answers to. The only tests of the method here
// were of the names it refuses. The host interface's own tests run against a
// double of the session, and the one that sends MYCALL through a real one
// (internal/link, TestGeneralCallAndBlockSNThroughTheHostInterface) sets the
// callsign the station was built with. So with the store taken out this
// package's tests passed, and the station went on identifying under the
// callsign it was started with: on the air under one operator's call for
// another's traffic.
//
// Each station is handed frames without being run, so what it transmitted for
// one is complete when handleIncoming returns.
func TestSetCallsignsChangesWhoTheStationIs(t *testing.T) {
	start := func(t *testing.T) (*Session, *recordingTx) {
		t.Helper()
		cfg := DefaultConfig()
		cfg.MyCall, cfg.Aliases = "N0CALL", []string{"N0CALL-1"}
		tx := &recordingTx{}
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		s.SetListen(true)
		// Surrounding space goes, and an alias that is nothing but space is
		// no alias: a host sends its list as it has it.
		if err := s.SetCallsigns(" W1AW ", "W1AW-7", "  ", " W1AW-9"); err != nil {
			t.Fatalf("SetCallsigns: %v", err)
		}
		return s, tx
	}
	callTo := func(dst string) *wire.Frame {
		return &wire.Frame{Type: wire.TypeConnect, Version: wire.Version, Src: "SM0ABC", Dst: dst, Session: 0x51}
	}
	sentBy := func(tx *recordingTx) [][]byte {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return append([][]byte(nil), tx.sent...)
	}

	t.Run("it identifies with the new callsign", func(t *testing.T) {
		s, _ := start(t)
		if got, want := fmt.Sprint(s.callsigns()), fmt.Sprint([]string{"W1AW", "W1AW-7", "W1AW-9"}); got != want {
			t.Fatalf("the station answers to %s; want %s", got, want)
		}
		raw, err := s.idFrame()
		if err != nil {
			t.Fatal(err)
		}
		id, err := wire.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if id.Src != "W1AW" || string(id.Payload) != "W1AW" {
			t.Fatalf("after MYCALL W1AW the identification is from %q and reads %q", id.Src, id.Payload)
		}
	})

	for _, dst := range []string{"W1AW", "w1aw-7", "W1AW-9"} {
		t.Run("it answers a call to "+dst, func(t *testing.T) {
			s, tx := start(t)
			s.handleIncoming(context.Background(), encoded(t, callTo(dst)))

			var acks []*wire.Frame
			for _, raw := range sentBy(tx) {
				f, err := wire.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				// Everything it keys is in the new name: the CONNACK, and
				// the identification that goes with it.
				if f.Src != "W1AW" {
					t.Fatalf("transmitted a %s from %q; the station is W1AW now", f.Type, f.Src)
				}
				if f.Type == wire.TypeID && string(f.Payload) != "W1AW" {
					t.Fatalf("identified as %q while answering a call to %s", f.Payload, dst)
				}
				if f.Type == wire.TypeConnAck {
					acks = append(acks, f)
				}
			}
			if len(acks) != 1 || acks[0].Reason != wire.ReasonNormal || acks[0].Session != 0x51 {
				t.Fatalf("a call to %s drew %v; want it accepted, once", dst, decodeAll(t, sentBy(tx)))
			}
			var up *Event
			for _, ev := range drainEvents(s) {
				if ev.Kind == EventConnected {
					up = &ev
				}
			}
			if up == nil || !wire.SameCall(up.CalledAs, dst) || !up.Inbound {
				t.Fatalf("the host was told %+v; want an inbound session called as %s", up, dst)
			}
		})
	}

	for _, dst := range []string{"N0CALL", "N0CALL-1"} {
		t.Run("it no longer answers a call to "+dst, func(t *testing.T) {
			s, tx := start(t)
			s.handleIncoming(context.Background(), encoded(t, callTo(dst)))
			if sent := sentBy(tx); len(sent) != 0 {
				t.Fatalf("keyed %v for a call to %s, a callsign the host has replaced", decodeAll(t, sent), dst)
			}
			if got := s.State(); got != StateListening {
				t.Fatalf("state is %v after a call to a callsign this station gave up", got)
			}
		})
	}

	// A refused set changes nothing, whichever name it was refused for: the
	// callsign and the aliases are replaced together or not at all, so a list
	// with one bad entry cannot leave the station under a new call with the
	// old aliases, or the other way round.
	t.Run("a refused set changes nothing", func(t *testing.T) {
		for _, c := range []struct {
			mycall  string
			aliases []string
		}{
			{"", nil},
			{"   ", []string{"K1ABC-1"}},
			{"K1 ABC", nil},
			{"K1ABC", []string{"K1ABC-1", "bad call"}},
			{"K1ABC", []string{"K1ABC-1", strings.Repeat("X", wire.MaxCallsign+1)}},
			{strings.Repeat("X", wire.MaxCallsign+1), nil},
		} {
			s, _ := start(t)
			if err := s.SetCallsigns(c.mycall, c.aliases...); err == nil {
				t.Errorf("SetCallsigns(%.20q, %.20q) was taken", c.mycall, c.aliases)
			}
			if got, want := fmt.Sprint(s.callsigns()), fmt.Sprint([]string{"W1AW", "W1AW-7", "W1AW-9"}); got != want {
				t.Errorf("a refused SetCallsigns(%.20q, %.20q) left the station answering to %s; want %s",
					c.mycall, c.aliases, got, want)
			}
		}
	})
}
