package rig

import (
	"slices"
	"strings"
	"testing"
)

// A release counts as made on one reply only: "RPRT 0", which is how
// rigctld answers a command that returns no data (see exchange). Any other
// line was taken for success as well, because a line that is not a report
// is how data arrives and the reader did not ask whether data was due. For
// "T 0" none is, so such a line is not rigctld saying the transmitter is
// down: it is the answer to something else, on a connection out of step,
// and the rig may never have been told. Believed, it leaves a transmitter
// keyed with the guard satisfied and nothing left to try again (test audit
// 2026-12-28, by reading).
//
// So the doubt goes the other way: the release is asked for again, and on a
// connection of its own, since on the old one the "RPRT 0" still to come
// belongs to nobody.
func TestAReleaseAnsweredWithSomethingElseIsAskedForAgain(t *testing.T) {
	c, f := keyedRig(t)
	defer c.Close()
	f.mu.Lock()
	f.strayNext = 1
	f.mu.Unlock()

	if err := c.Unkey(); err != nil {
		t.Fatalf("the release failed although rigctld took it on a second connection: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the release was reported as made and the rig is still keyed; rigctld saw %q", f.commands)
	}
	if want := []string{"T 1", "T 0", "T 0"}; !slices.Equal(f.commands, want) {
		t.Fatalf("rigctld saw %q, want %q", f.commands, want)
	}
	if f.from[1] == f.from[2] {
		t.Error("the second release went down the connection that had just answered out of step")
	}
}

// And when the second is answered the same way, Unkey says the release was
// not made: the guard above it counts on the error to try again and, in the
// end, to latch.
func TestAReleaseNeverAnsweredWithItsReportIsAnError(t *testing.T) {
	c, f := keyedRig(t)
	defer c.Close()
	f.mu.Lock()
	f.strayNext = 2
	f.mu.Unlock()

	err := c.Unkey()
	if err == nil {
		t.Fatal("a release answered twice with a line that is not its report was reported as made")
	}
	if !strings.Contains(err.Error(), `"T 0"`) || !strings.Contains(err.Error(), "145012500") {
		t.Errorf("the error is %q; want it to name the command and the line that came back", err)
	}
	f.mu.Lock()
	if !f.keyed {
		t.Fatal("the fake unkeyed on a command it was told not to obey")
	}
	f.mu.Unlock()
	// The next release, the guard's retry, gets through.
	if err := c.Unkey(); err != nil {
		t.Fatalf("the release after the two that were not answered: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig is still keyed; rigctld saw %q", f.commands)
	}
}

// The same reading of a key: "T 1" answered with anything but its report is
// not known to have keyed and not known to have failed, so it is an error,
// and Key releases after an error (see Key).
func TestAKeyAnsweredWithSomethingElseIsReleased(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	f.mu.Lock()
	f.strayNext = 1
	f.mu.Unlock()

	if err := c.Key(); err == nil {
		t.Fatal("a key answered with a line that is not its report was reported as made")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"T 1", "T 0"}; !slices.Equal(f.commands, want) {
		t.Fatalf("rigctld saw %q, want %q: no release followed the key that was not confirmed", f.commands, want)
	}
	if f.from[0] == f.from[1] {
		t.Error("the release went down the connection that had just answered out of step")
	}
}

// A command that returns no data and is not about the transmitter is read
// the same way: a mode change answered with something else is not known to
// have been made.
func TestASetModeAnsweredWithSomethingElseIsAnError(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	f.mu.Lock()
	f.strayNext = 1
	f.mu.Unlock()
	if err := c.SetMode(ModeUSB, 2400); err == nil {
		t.Fatal("a mode change answered with a line that is not its report was reported as made")
	}
	// And the controller is in step again for the next command.
	if mode, _, err := c.Mode(); err != nil || mode != ModeFM {
		t.Fatalf("the mode after it reads %q, %v; want FM, which the fake never left", mode, err)
	}
}
