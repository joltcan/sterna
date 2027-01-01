package rig

import (
	"strings"
	"testing"
)

// A connection that only read the radio hangs up without a word to it, and
// one that keys still releases as it closes. The radio here is keyed by
// somebody else, through the same rigctld, while it is read: the reader must
// leave it keyed, where Close, the only way out there was, sent "T 0".
func TestHangupSendsTheRadioNothingAndCloseStillReleases(t *testing.T) {
	f := newFakeRigctld(t)
	f.mu.Lock()
	f.keyed = true
	f.mu.Unlock()

	reader, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	if st := reader.Check(ModeFM); len(st.Problems) != 0 {
		t.Fatalf("the stand-in radio is not ready: %v", st.Problems)
	}
	if keyed, err := reader.Keyed(); err != nil || !keyed {
		t.Fatalf("Keyed() = %v, %v; want the other program's keyup seen", keyed, err)
	}
	reader.Hangup()
	// Every command is answered before the call that sent it returns, so
	// what the stand-in has seen by now is all the reader ever sent.
	f.mu.Lock()
	sent, keyed := strings.Join(f.commands, ","), f.keyed
	f.mu.Unlock()
	if strings.Contains(sent, "T ") || !keyed {
		t.Fatalf("a reader that hung up sent the radio a PTT command (keyed is now %v): %s", keyed, sent)
	}

	// Close, the keyer's way out, still releases.
	keyer, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	if err := keyer.Close(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.commands[len(f.commands)-1]; f.keyed || last != "T 0" {
		t.Errorf("Close left the radio keyed=%v; rigctld last saw %q, want T 0", f.keyed, last)
	}
}
