package rig

import (
	"strings"
	"testing"
	"time"
)

// rigctld obeys "T 1" and its reply is lost: the rig is keyed and Key has an
// error to return. Found by audit on 2026-12-27. Key used to reset the
// connection and leave it there, so the rig stayed keyed until something
// above remembered to release a transmitter it had been told was not keyed.
// Key now does what Unkey always did, and sends "T 0" on a fresh connection.
func TestAKeyWhoseReplyIsLostIsReleased(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.timeout = 200 * time.Millisecond

	f.mu.Lock()
	f.muteNext = true
	f.mu.Unlock()
	err = c.Key()
	if err == nil {
		t.Fatal("key reported success although no reply arrived")
	}
	if !strings.Contains(err.Error(), `"T 1"`) {
		t.Errorf("the error does not name the command that failed: %v", err)
	}
	if strings.Contains(err.Error(), "may still be keyed") {
		t.Errorf("the release went through and the error says it did not: %v", err)
	}

	// Key has returned, so the release has been made or it has not: there is
	// nothing to wait for.
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keyed {
		t.Fatalf("the rig is still keyed; rigctld saw %q", f.commands)
	}
	if len(f.commands) != 2 || f.commands[0] != "T 1" || f.commands[1] != "T 0" {
		t.Fatalf("rigctld saw %q, want T 1 then T 0", f.commands)
	}
	if f.from[0] == f.from[1] {
		t.Error("the release went down the connection whose reply was lost, behind whatever is stuck on it")
	}
}

// A key hamlib refuses is released too: a refusal says the command failed,
// not where the rig was left.
func TestAKeyThatHamlibRefusesIsReleased(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	f.mu.Lock()
	f.failNext = true
	f.mu.Unlock()
	if err := c.Key(); err == nil || !strings.Contains(err.Error(), "hamlib error") {
		t.Fatalf("key returned %v; want the hamlib error", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) != 2 || f.commands[1] != "T 0" {
		t.Errorf("rigctld saw %q, want T 1 then T 0", f.commands)
	}
}

// With rigctld gone there is nothing to send the release to, and Key says
// that the transmitter's state is not known rather than only that keying
// failed.
func TestAKeyThatCannotBeReleasedSaysSo(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	c.timeout = 200 * time.Millisecond
	f.ln.Close()
	c.mu.Lock()
	c.reset()
	c.mu.Unlock()

	err = c.Key()
	if err == nil {
		t.Fatal("key reported success with rigctld gone")
	}
	if !strings.Contains(err.Error(), "may still be keyed") {
		t.Errorf("the error does not say the release failed too: %v", err)
	}
}
