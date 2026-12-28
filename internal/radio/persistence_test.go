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

// docs/SPEC.md 30.6 asks for carrier sense with p-persistent backoff: on a
// clear slot a station transmits with probability p and otherwise waits a
// slot and draws again, so two stations that were both holding for the same
// transmission to end do not both key the moment it does. Every test ran at
// p = 1 or on a channel that never cleared, so the draw could be skipped, a
// station transmitting on the first clear slot whatever its persistence, and
// nothing failed (audit 2026-12-27, radio-audio-11).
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

// And the limit a station runs with is the documented half minute: the field
// above is a test's, and New leaves it alone.
func TestTheCarrierSenseLimitIsHalfAMinute(t *testing.T) {
	r, _ := carrierSenseRadio(1, 1)
	if r.giveUp != 0 || carrierSenseLimit != 30*time.Second {
		t.Fatalf("a new radio gives up after %v (field) / %v (constant); the channel-busy message "+
			"other packages' tests quote says 30s", r.giveUp, carrierSenseLimit)
	}
}
