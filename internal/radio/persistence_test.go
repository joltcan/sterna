package radio

import (
	"context"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
)

// carrierSenseRadio is a station on a channel it reads as clear, with the
// backoff draw seeded so a test can say which slots it will take.
func carrierSenseRadio(persistence float64, seed int64) (*Radio, *recordingKeyer) {
	key := &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // an explicit threshold: carrier sense answers, and nothing captures
	cfg.Persistence = persistence
	// The slot is real time in the loop and immaterial here: what is counted
	// is draws, not how long they took.
	cfg.SlotTime = time.Microsecond
	r := New(cfg, &recordingDevice{}, key, fsk.New(), nil)
	r.rng = rand.New(rand.NewSource(seed)) //nolint:gosec // a test's fixed sequence
	return r, key
}

// On a clear slot a station transmits with probability p and otherwise waits
// a slot and draws again, so two stations that were both holding for the same
// transmission to end do not both key the moment it does. That is the
// reference implementation's mechanism, waitForClearChannel, and it is what
// this test holds: docs/SPEC.md 30.6 asks only for carrier sense with
// p-persistent backoff and leaves the mechanism and its parameters to the
// implementation (Appendix B, Q21), so the one draw a clear slot and none a
// busy one counted below are this code's and not a clause of the
// specification. Every test ran at p = 1 or on a channel that never cleared,
// so the draw could be skipped, a station transmitting on the first clear
// slot whatever its persistence, and nothing failed (audit 2026-12-27,
// radio-audio-11).
//
// No clock is read. The radio's generator is seeded, and a twin with the same
// seed says how many draws it takes to win at this persistence; the radio
// must have made exactly that many, which shows as its generator standing
// where the twin's does. Seeds are tried in order until one is found that
// loses at least twice first, so the case is never the one where the first
// draw wins and the skipped draw looks the same.
func TestPersistenceHoldsBackSomeClearSlots(t *testing.T) {
	const p = 0.25
	for _, wantLosses := range []int{2, 5} {
		var seed int64
		var draws int
		for seed = 1; ; seed++ {
			twin := rand.New(rand.NewSource(seed)) //nolint:gosec // as above
			draws = 1
			for twin.Float64() > p {
				draws++
			}
			if draws > wantLosses {
				break
			}
		}
		r, key := carrierSenseRadio(p, seed)
		if _, err := r.waitForClearChannel(context.Background()); err != nil {
			t.Fatalf("seed %d: a clear channel refused the transmission: %v", seed, err)
		}
		twin := rand.New(rand.NewSource(seed)) //nolint:gosec // as above
		for i := 0; i < draws; i++ {
			twin.Float64()
		}
		if got, want := r.rng.Float64(), twin.Float64(); got != want {
			t.Errorf("seed %d: the transmission was not let go on draw %d, the first to win at p = %.2f: "+
				"the generator's next value is %v, and after %d draws it is %v", seed, draws, p, got, draws, want)
		}
		if key.keys.Load() != 0 {
			t.Error("carrier sense itself keyed the transmitter")
		}
	}

	// At p = 1 the first clear slot is taken: one draw, whatever it is.
	r, _ := carrierSenseRadio(1, 7)
	if _, err := r.waitForClearChannel(context.Background()); err != nil {
		t.Fatal(err)
	}
	twin := rand.New(rand.NewSource(7)) //nolint:gosec // as above
	twin.Float64()
	if got, want := r.rng.Float64(), twin.Float64(); got != want {
		t.Errorf("at p = 1 the first clear slot was not taken with one draw")
	}
}

// A channel that never clears does not hold a transmission for ever: after
// carrierSenseLimit the send is refused, with nothing keyed, and the caller
// is told why. The same end comes to a station whose persistence never lets
// it win a slot. Removing the give-up left every send to such a channel
// blocked for good, which no test of its own showed.
//
// The limit is shortened through the one field that exists for this; the
// test waits for the refusal, not for a time, and the only bound on it is
// that it is told how long was waited.
func TestABusyChannelGivesUpWithoutKeying(t *testing.T) {
	for _, tc := range []struct {
		name        string
		busy        bool
		persistence float64
	}{
		{"a channel that stays busy", true, 1},
		{"a clear channel and a draw that never wins", false, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, key := carrierSenseRadio(tc.persistence, 3)
			r.giveUp = 30 * time.Millisecond
			r.busy.Store(tc.busy)
			dev := r.dev.(*recordingDevice)

			done := make(chan error, 1)
			go func() { done <- r.Send(context.Background(), []byte("a frame")) }()
			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("the send was still waiting for the channel a thousand times past its limit")
			}
			if err == nil || !strings.Contains(err.Error(), "channel busy for 30ms, giving up") {
				t.Fatalf("send returned %v; want the carrier-sense refusal naming its limit", err)
			}
			if key.keys.Load() != 0 || dev.plays.Load() != 0 || r.Keyups() != 0 {
				t.Errorf("a transmission carrier sense gave up on reached the transmitter: keyed %d, played %d, %d keyups",
					key.keys.Load(), dev.plays.Load(), r.Keyups())
			}
		})
	}
}

// And the limit a station runs with is the half minute docs/TNC.md states:
// the field above is a test's, New leaves it alone, and a radio whose field
// is unset waits carrierSenseLimit. This used to compare the constant with
// its own literal, and the fallback could be doubled with every test here
// passing (review 2026-12-28).
//
// What this cannot show is that the loop waits what senseLimit says. The
// one test that does is TestAGeneralCallTheChannelNeverClearedForKeyedNothing
// (cqkeyed_test.go), which waits the real 30 s out and must go on doing so.
func TestTheCarrierSenseLimitIsHalfAMinute(t *testing.T) {
	r, _ := carrierSenseRadio(1, 1)
	if r.giveUp != 0 {
		t.Fatalf("a new radio has its give-up set to %v; only a test sets it", r.giveUp)
	}
	if got := r.senseLimit(); got != 30*time.Second {
		t.Errorf("a new radio gives a busy channel %v; docs/TNC.md and the channel-busy message say 30s", got)
	}
	r.giveUp = 30 * time.Millisecond
	if got := r.senseLimit(); got != 30*time.Millisecond {
		t.Errorf("a radio told to give up after 30ms gives up after %v", got)
	}
}

// The transmit cap is checked before carrier sense as well as after it, so a
// batch that can never be sent is refused at once and not after the wait for
// a channel it will not use. TestOverlongFrameRefusedBeforeKeying runs on a
// clear channel, where the cap after the wait refuses the frame just as
// well; with the one before it removed, the only test to notice waited 30 s
// and failed on the carrier-sense refusal (review 2026-12-28).
//
// The channel here stays busy, so the cap after the wait is never reached:
// the refusal is the first cap's or it is carrier sense giving up.
func TestAnOverlongBatchIsRefusedBeforeCarrierSense(t *testing.T) {
	r, key := carrierSenseRadio(1, 1)
	r.cfg.MaxTransmit = 1 // effectively zero
	r.giveUp = 50 * time.Millisecond
	r.busy.Store(true)
	err := r.Send(context.Background(), []byte("too long for this limit"))
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("send on a busy channel returned %v; want the transmit-time limit, not carrier sense", err)
	}
	if key.keys.Load() != 0 || r.dev.(*recordingDevice).plays.Load() != 0 {
		t.Error("the transmitter was reached despite the batch being refused")
	}
}
