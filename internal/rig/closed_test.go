package rig

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// A controller that has been closed does not key the rig. Close sends the
// release and drops the connection; a Key after it used to connect again and
// send "T 1", with nothing left that would ever send the "T 0" (found by the
// refuter of the test-gap audit, 2026-12-27). The serial and CM108 keyers
// have refused a key after Close since they were given their closed latch.
func TestAClosedControllerDoesNotKey(t *testing.T) {
	c, f := keyedRig(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Key(); err == nil {
		t.Error("a key after Close reported success")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Errorf("the rig was keyed after Close; rigctld saw %q", f.commands)
	}
	if n := len(f.commands); n < 2 || slices.Contains(f.commands[2:], "T 1") {
		t.Errorf("rigctld was sent a key after Close: %q", f.commands)
	}
}

// The mark is made before Close's release, and that order is the fix: made
// after it, a key that arrives between the two is sent, and nothing follows
// it. The test above is one goroutine and cannot tell the orders apart
// (review 2026-12-28). Here keys are being sent from four goroutines when
// Close is called; however they fall, the last thing rigctld was told must
// leave the rig unkeyed.
//
// Nothing is timed. Each round waits for every goroutine to have keyed once
// before closing, and joins them before it looks. The right order passes
// every round by construction; the wrong one fails only on the rounds where
// a key lands in the gap, which is why there are many.
func TestKeysRacingCloseLeaveTheRigUnkeyed(t *testing.T) {
	const keyers = 4
	for round := 0; round < 100; round++ {
		c, f := keyedRig(t)
		var stop atomic.Bool
		var started, done sync.WaitGroup
		for i := 0; i < keyers; i++ {
			started.Add(1)
			done.Add(1)
			go func() {
				defer done.Done()
				_ = c.Key()
				started.Done()
				for !stop.Load() {
					_ = c.Key()
				}
			}()
		}
		started.Wait()
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		stop.Store(true)
		done.Wait()
		f.mu.Lock()
		keyed, last := f.keyed, f.commands[max(0, len(f.commands)-4):]
		f.mu.Unlock()
		f.ln.Close()
		if keyed {
			t.Fatalf("round %d: the rig was left keyed, a key got in behind Close; rigctld's last commands were %q",
				round, last)
		}
	}
}
