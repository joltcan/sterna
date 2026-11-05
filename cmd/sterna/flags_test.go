package main

import (
	"strings"
	"testing"
)

// A word the flag package cannot place ends parsing there, and everything
// after it used to be dropped without a sound. Every subcommand refuses it
// instead, naming it, before it opens anything: the refusal comes from the
// parse, so none of these reaches a sound card, a port or a network.
func TestEveryCommandRefusesAStrayArgument(t *testing.T) {
	for _, c := range commands {
		err := c.run([]string{"stray-word", "-v"})
		if err == nil {
			t.Errorf("%s accepted a stray argument", c.name)
			continue
		}
		if !strings.Contains(err.Error(), `"stray-word"`) || !strings.Contains(err.Error(), "-v") {
			t.Errorf("%s: %q does not name the stray word and what was left unread", c.name, err)
		}
	}
}

// The case that made this matter: -monitor after a stray word was dropped,
// and a station its operator had asked to stay off the air came up able to
// transmit. An unquoted device name with spaces does the same to every flag
// after the first space.
//
// The advice has to fit the mistake. `-listen false` is a switch given its
// value after a space, and telling that operator to quote a name sent them to
// the wrong fix; they need -listen=false, the form the help uses.
func TestAStrayWordCannotDropMonitor(t *testing.T) {
	for _, c := range []struct {
		args    []string
		want    string
		notWant string
	}{
		{[]string{"-mycall", "N0CALL", "-audio", "null", "stray", "-monitor"}, "quoted", "switch"},
		{[]string{"-mycall", "N0CALL", "-in", "USB", "PnP", "Sound", "Device", "-monitor"}, "quoted", "switch"},
		{[]string{"-mycall", "N0CALL", "-listen", "false", "-monitor"}, "-listen=false", "quoted"},
		{[]string{"-mycall", "N0CALL", "--listen", "FALSE", "-monitor"}, "-listen=FALSE", "quoted"},
		// A word after a switch that is not a value for one is an ordinary
		// stray word, and the equals-sign advice would be wrong for it.
		{[]string{"-mycall", "N0CALL", "-listen", "stray", "-monitor"}, "quoted", "switch"},
		// -listen here is -mycall's value, not a switch the operator wrote.
		{[]string{"-mycall", "-listen", "false", "-monitor"}, "quoted", "switch"},
	} {
		err := cmdRun(c.args)
		line := strings.Join(c.args, " ")
		if err == nil || !strings.Contains(err.Error(), "-monitor") {
			t.Errorf("run %s: got %v, want a refusal saying -monitor was not read", line, err)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), c.notWant) {
			t.Errorf("run %s: %v\nwant it to say %q and not %q", line, err, c.want, c.notWant)
		}
	}
}
