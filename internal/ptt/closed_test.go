package ptt

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A guard that has been closed does not key. Close is the station saying it
// has finished with the transmitter, and it leaves no timer: a key that
// reached the keyer after it would be a transmitter up with nothing left that
// will bring it down. The serial and CM108 keyers refuse it themselves; the
// rigctld controller did not, and nor does a keyer with nothing to close, so
// the guard, which every station runs behind, has to (found by the refuter
// of the test-gap audit, 2026-12-27: Close then Key reached the keyer).
//
// By reading, Radio.Close does not stop a send that is still waiting in
// carrier sense, so one that wins the channel after it would key. Whether a
// station's shutdown can get there was not traced.
func TestAClosedGuardDoesNotKey(t *testing.T) {
	for _, keyedFirst := range []bool{false, true} {
		f := &fakeKeyer{}
		g := NewGuarded(f, time.Hour, nil)
		wantKeys := 0
		if keyedFirst {
			if err := g.Key(); err != nil {
				t.Fatal(err)
			}
			wantKeys = 1
		}
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
		if err := g.Key(); err == nil {
			t.Errorf("keyed before close %v: a key after Close reported success", keyedFirst)
		}
		keys, unkeys := f.counts()
		if keys != wantKeys {
			t.Errorf("keyed before close %v: %d keys reached the transmitter, want %d: the last came after Close",
				keyedFirst, keys, wantKeys)
		}
		// Every key that reached the keyer was released. Not an exact count:
		// a Close that also releases a guard it never keyed is one release
		// more than is needed and no harm, and nothing asks that it not.
		if unkeys < wantKeys {
			t.Errorf("keyed before close %v: %d releases reached the keyer for %d keys", keyedFirst, unkeys, wantKeys)
		}
		// A release after Close is still safe to ask for, as Unkey promises.
		if err := g.Unkey(); err != nil {
			t.Errorf("keyed before close %v: unkey after Close returned %v", keyedFirst, err)
		}
	}
}

// Close marks the guard closed before it releases, and that order is the
// fix: marked after, a key that arrives between the release and the mark
// reaches the keyer with no timer that Close will cancel and nobody left to
// release it. The test above is one goroutine and passes either way (review
// 2026-12-28). Here four goroutines key while Close runs, and every key that
// reached the keyer must have its release.
//
// Nothing is timed: each round waits for every goroutine to have asked once,
// and joins them before it counts. The right order passes every round by
// construction; the wrong one fails only when a key lands in the gap, hence
// the rounds.
func TestKeysRacingCloseAreAllReleased(t *testing.T) {
	const keyers = 4
	for round := 0; round < 200; round++ {
		f := &fakeKeyer{}
		g := NewGuarded(f, time.Hour, nil)
		var stop atomic.Bool
		var started, done sync.WaitGroup
		for i := 0; i < keyers; i++ {
			started.Add(1)
			done.Add(1)
			go func() {
				defer done.Done()
				_ = g.Key()
				started.Done()
				for !stop.Load() {
					_ = g.Key()
				}
			}()
		}
		started.Wait()
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
		stop.Store(true)
		done.Wait()
		if keys, unkeys := f.counts(); keys == 0 || keys != unkeys {
			t.Fatalf("round %d: %d keys and %d releases reached the keyer: a key got in behind Close",
				round, keys, unkeys)
		}
	}
}
