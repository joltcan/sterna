package rig

import (
	"slices"
	"testing"
)

// keyedRig is a controller that has keyed the fake rig, with nothing else
// said to it yet.
func keyedRig(t *testing.T) (*Controller, *fakeRigctld) {
	t.Helper()
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Key(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.keyed {
		t.Fatal("the fake rig did not key")
	}
	return c, f
}

// Unkey's comment calls releasing the transmitter the one operation worth
// retrying on a fresh connection, because failing silently leaves the
// station transmitting. Nothing ran the retry: the fake could not lose a
// connection, and with the retry removed every test passed (audit
// 2026-12-27, radio-audio-03).
//
// The connection dies under the first "T 0" without rigctld acting on it,
// which is the case the retry exists for: a reply that is merely lost leaves
// the rig unkeyed either way and shows nothing.
func TestUnkeyRetriesOnAFreshConnection(t *testing.T) {
	c, f := keyedRig(t)
	defer c.Close()
	f.mu.Lock()
	f.dropNext = 1
	f.mu.Unlock()

	if err := c.Unkey(); err != nil {
		t.Fatalf("the release failed although rigctld took it on a second connection: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig is still keyed; rigctld saw %q", f.commands)
	}
	if want := []string{"T 1", "T 0", "T 0"}; !slices.Equal(f.commands, want) {
		t.Fatalf("rigctld saw %q, want %q", f.commands, want)
	}
	if f.from[1] == f.from[2] {
		t.Error("the retry went down the connection that had just failed")
	}
}

// The other failure the retry is for leaves the connection open: hamlib
// refuses the "T 0" (RPRT -1, a radio that did not answer its CAT in time).
// A lost connection has been reset by the time Unkey sees the error, so the
// test above passes with Unkey's own reset deleted; here that reset is what
// puts the retry on a connection of its own, away from a stream that may be
// a reply out of step (review 2026-12-28).
func TestUnkeyRetriesOnAFreshConnectionAfterARefusal(t *testing.T) {
	c, f := keyedRig(t)
	defer c.Close()
	f.mu.Lock()
	f.failNext = true
	f.mu.Unlock()

	if err := c.Unkey(); err != nil {
		t.Fatalf("the release failed although rigctld took it at the second asking: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig is still keyed; rigctld saw %q", f.commands)
	}
	if want := []string{"T 1", "T 0", "T 0"}; !slices.Equal(f.commands, want) {
		t.Fatalf("rigctld saw %q, want %q", f.commands, want)
	}
	if f.from[1] == f.from[2] {
		t.Error("the retry after a refusal went down the same connection")
	}
}

// When the retry fails too, Unkey says so: the guard above it counts on the
// error to try again and, in the end, to latch. A release reported as made
// when both attempts were lost is a keyed rig nobody is told about.
func TestAnUnkeyThatFailsTwiceIsAnError(t *testing.T) {
	c, f := keyedRig(t)
	defer c.Close()
	f.mu.Lock()
	f.dropNext = 2
	f.mu.Unlock()

	if err := c.Unkey(); err == nil {
		t.Fatal("a release lost on both connections was reported as made")
	}
	f.mu.Lock()
	if !f.keyed {
		t.Fatal("the fake unkeyed on a command it was told to lose")
	}
	f.mu.Unlock()
	// And the controller is not wedged by it: the next release, the guard's
	// retry, connects again and gets through.
	if err := c.Unkey(); err != nil {
		t.Fatalf("the release after the two that were lost: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig is still keyed; rigctld saw %q", f.commands)
	}
}

// Close unkeys. It is what releases the rig when the modem shuts down while
// transmitting, and for a station whose guard has given up it is the last
// thing that will try. The Unkey could be taken out of Close with every test
// passing.
func TestCloseUnkeys(t *testing.T) {
	c, f := keyedRig(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig was left keyed by Close; rigctld saw %q", f.commands)
	}
	if want := []string{"T 1", "T 0"}; !slices.Equal(f.commands, want) {
		t.Fatalf("rigctld saw %q, want %q", f.commands, want)
	}
}

// The same when the connection it held has gone: Close's release takes the
// fresh one like any other.
func TestCloseUnkeysOverAConnectionThatDied(t *testing.T) {
	c, f := keyedRig(t)
	f.mu.Lock()
	f.dropNext = 1
	f.mu.Unlock()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig was left keyed by Close; rigctld saw %q", f.commands)
	}
}
