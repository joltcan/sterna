package rig

import (
	"strings"
	"testing"
	"time"
)

// A reply that never comes ends the exchange with an error and the
// connection with it, so the next command starts on a new one. Kept, the old
// connection would still hold whatever rigctld sends late, and the next
// command would read that as its own answer: a frequency taken for a mode, or
// the "RPRT 0" of some earlier command taken for the acknowledgement of a
// "T 0". Only the error on SetMode was tested (audit 2026-12-27,
// radio-audio-20).
//
// The short timeout is for the reply that is withheld, which never arrives
// however long is waited. It is put back before the command that must be
// answered, so a loaded machine has the usual three seconds for that.
func TestATimeoutResetsAndTheNextCommandReconnects(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	usual := c.timeout
	c.timeout = 100 * time.Millisecond
	f.mu.Lock()
	f.muteNext = true
	f.mu.Unlock()
	if _, err := c.Frequency(); err == nil || !strings.Contains(err.Error(), `reading reply to "f"`) {
		t.Fatalf("a frequency with no reply returned %v; want the read error naming the command", err)
	}
	c.timeout = usual
	hz, err := c.Frequency()
	if err != nil || hz != 145012500 {
		t.Fatalf("the command after a timeout returned %d, %v", hz, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.from) != 2 || f.from[0] == f.from[1] {
		t.Errorf("the command after a timeout went down the connection that timed out (commands %q on connections %v)",
			f.commands, f.from)
	}
}

// hamlib can answer a request for data with an error report in place of the
// data. Each reader says so and none takes the report for a reading: taken
// as a PTT state, "RPRT -1" is not "0" and so reads as keyed.
func TestAnErrorInPlaceOfDataIsAnError(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, read := range []struct {
		name string
		call func() error
	}{
		{"the frequency", func() error { _, err := c.Frequency(); return err }},
		{"the mode", func() error { _, _, err := c.Mode(); return err }},
		{"the signal strength", func() error { _, err := c.StrengthDB(); return err }},
		{"the PTT state", func() error { _, err := c.Keyed(); return err }},
	} {
		f.mu.Lock()
		f.failNext = true
		f.mu.Unlock()
		if err := read.call(); err == nil || !strings.Contains(err.Error(), "hamlib error -1") {
			t.Errorf("%s, refused by hamlib, returned %v; want the hamlib error", read.name, err)
		}
		// And the connection is still in step: the same reading works next.
		if err := read.call(); err != nil {
			t.Errorf("%s after a refusal: %v", read.name, err)
		}
	}
}

// A strength that is not a number is an error and not a reading of zero,
// which is S9: a strong signal on a meter that said nothing. A fractional
// one, which some backends send, is read.
func TestAStrengthThatIsNotANumberIsAnError(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	f.mu.Lock()
	f.strength = "-12.5"
	f.mu.Unlock()
	if db, err := c.StrengthDB(); err != nil || db != -12 {
		t.Errorf("a strength of -12.5 read as %d, %v", db, err)
	}
	f.mu.Lock()
	f.strength = "S9+20"
	f.mu.Unlock()
	if db, err := c.StrengthDB(); err == nil || !strings.Contains(err.Error(), "unparsable signal strength") {
		t.Errorf("a strength of \"S9+20\" read as %d, %v; want an error", db, err)
	}
}
