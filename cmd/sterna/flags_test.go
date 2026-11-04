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
func TestAStrayWordCannotDropMonitor(t *testing.T) {
	for _, args := range [][]string{
		{"-mycall", "N0CALL", "-audio", "null", "stray", "-monitor"},
		{"-mycall", "N0CALL", "-in", "USB", "PnP", "Sound", "Device", "-monitor"},
	} {
		err := cmdRun(args)
		if err == nil || !strings.Contains(err.Error(), "-monitor") {
			t.Errorf("run %s: got %v, want a refusal saying -monitor was not read", strings.Join(args, " "), err)
			continue
		}
		if args[3] == "USB" && !strings.Contains(err.Error(), "quoted") {
			t.Errorf("run %s: %v does not say to quote the name", strings.Join(args, " "), err)
		}
	}
}
