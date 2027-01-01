package radio

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/ptt"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// cqStation is this radio behind the link layer, joined as the program joins
// them: the shipped radio defaults, anyradio at the shipped QAM16-3/4.
// Carrier sense answers from the busy flag the test holds, where a station
// answers from its squelch.
func cqStation(t *testing.T, key ptt.Keyer, onEvent func(arq.Event)) (*Radio, *arq.Session) {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.5 // marks the squelch ready
	r := New(cfg, &recordingDevice{}, key, w, nil)
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = "SM0ABC"
	s, err := arq.New(lcfg, r)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	go func() {
		for ev := range s.Events() {
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return r, s
}

// A general call the channel never cleared for comes back from the link
// layer marked as having keyed nothing, on this radio's own count, and one
// that goes out does not.
//
// Each package tests its half against a stand-in for the other: the link
// layer against a radio that counts, the radio's count alone. Nothing held
// the two together, and the host interface's rule that such a call does not
// start the interval between general calls rests on exactly that joint. It
// takes the thirty seconds carrier sense waits, which is not a setting.
//
// The same wait is what docs/TNC.md warns a client about: the link layer is
// inside it for the whole thirty seconds. An ABORT asked for one second in is
// acted on when the call comes back, and so is a frame received meanwhile.
func TestAGeneralCallTheChannelNeverClearedForKeyedNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 30 s carrier sense gives a busy channel")
	}
	// The wait is the real one on purpose, and is not to be shortened with
	// Radio.giveUp: this is the only test in which a station waits out the
	// shipped limit, so it alone holds that the loop runs to the 30 s
	// docs/TNC.md states and not to some other figure.
	key := &recordingKeyer{}
	heardAt := make(chan time.Time, 1)
	r, s := cqStation(t, key, func(ev arq.Event) {
		if ev.Kind == arq.EventCQ {
			heardAt <- time.Now()
		}
	})

	r.busy.Store(true)
	started := time.Now()
	abortTook := make(chan time.Duration, 1)
	go func() {
		time.Sleep(time.Second)
		heard, err := (&wire.Frame{Type: wire.TypeCQ, Src: "W1AW", Dst: "CQ",
			Payload: []byte("NARROW")}).Encode()
		if err != nil {
			panic(err)
		}
		r.frames <- heard
		asked := time.Now()
		_ = s.Abort()
		abortTook <- time.Since(asked)
	}()
	err := s.SendCQ("NARROW")
	waited := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "channel busy for 30s") {
		t.Fatalf("SendCQ on a channel that never cleared = %v, want carrier sense to give up on it", err)
	}
	if !errors.Is(err, arq.ErrNotKeyed) {
		t.Errorf("SendCQ = %v, not marked arq.ErrNotKeyed: the interval between general calls "+
			"would run from a call that transmitted nothing", err)
	}
	if got, keyed := r.Keyups(), key.keys.Load(); got != 0 || keyed != 0 {
		t.Errorf("Keyups = %d and the keyer was keyed %d times for a call carrier sense refused", got, keyed)
	}
	if waited < 29*time.Second || waited > 40*time.Second {
		t.Errorf("the refusal took %s; carrier sense gives a busy channel 30 s", waited.Round(time.Millisecond))
	}
	t.Logf("refused after %s with nothing keyed", waited.Round(time.Millisecond))
	held := <-abortTook
	if held < 27*time.Second {
		t.Errorf("an ABORT asked for 1 s into the call was acted on after %s: something now "+
			"interrupts a general call waiting for the channel, and docs/TNC.md says nothing does",
			held.Round(time.Millisecond))
	}
	at := <-heardAt
	if at.Sub(started) < 27*time.Second {
		t.Errorf("a frame received 1 s into the call was handled %s in: docs/TNC.md says it is "+
			"held until the call comes back", at.Sub(started).Round(time.Millisecond))
	}
	t.Logf("an ABORT asked for 1 s in was acted on %s later; a frame received 1 s in was handled at %s",
		held.Round(time.Millisecond), at.Sub(started).Round(time.Millisecond))

	r.busy.Store(false)
	if err := s.SendCQ("NARROW"); err != nil {
		t.Fatalf("SendCQ on a clear channel: %v", err)
	}
	if got, keyed := r.Keyups(), key.keys.Load(); got != 1 || keyed != 1 {
		t.Errorf("Keyups = %d and the keyer was keyed %d times for an identification and a general "+
			"call; they share one transmission", got, keyed)
	}
}

// A general call that failed with the transmitter keyed is not marked: the
// interval runs from it.
func TestAGeneralCallThatFailedAtTheKeyIsNotMarkedSilent(t *testing.T) {
	r, s := cqStation(t, failingKeyer{}, nil)
	err := s.SendCQ("NARROW")
	if err == nil {
		t.Fatal("SendCQ succeeded on a keyer that fails")
	}
	if errors.Is(err, arq.ErrNotKeyed) {
		t.Errorf("SendCQ = %v, marked arq.ErrNotKeyed though the key was reached", err)
	}
	if got := r.Keyups(); got != 1 {
		t.Errorf("Keyups = %d after a key that failed, want 1", got)
	}
}
