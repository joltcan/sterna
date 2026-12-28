package rig

import (
	"slices"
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
