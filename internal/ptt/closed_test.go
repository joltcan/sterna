package ptt

import (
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
		if unkeys != wantKeys {
			t.Errorf("keyed before close %v: %d releases reached the keyer, want %d", keyedFirst, unkeys, wantKeys)
		}
		// A release after Close is still safe to ask for, as Unkey promises.
		if err := g.Unkey(); err != nil {
			t.Errorf("keyed before close %v: unkey after Close returned %v", keyedFirst, err)
		}
	}
}
