package rig

import (
	"slices"
	"testing"
)

// A release after Close is still sent, as Key's comment says, and it leaves
// nothing behind it: the connection it made is dropped again. It used to
// stay open, since Close had already done the only reset (found in review,
// 2026-12-28).
func TestAReleaseAfterCloseIsSentAndLeavesNoConnection(t *testing.T) {
	c, f := keyedRig(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Unkey(); err != nil {
		t.Fatalf("a release after Close: %v", err)
	}
	c.mu.Lock()
	open := c.conn != nil
	c.mu.Unlock()
	if open {
		t.Error("the controller holds a connection to rigctld after Close and a release")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"T 1", "T 0", "T 0"}; !slices.Equal(f.commands, want) {
		t.Errorf("rigctld saw %q, want %q: the release after Close was not sent", f.commands, want)
	}
}
