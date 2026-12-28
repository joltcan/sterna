//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// A station whose transmitter cannot be released stops, and exits with the
// status kept for that. It used to stay up: every later key was refused, the
// log had a line per attempt, and nothing else showed that the station was
// dead (security review 2026-12-28, L-16).
//
// The real binary against a stand-in rigctld that keys and then refuses every
// release. tx is used because it transmits unasked; the stop is the same code
// run uses. It was given a thousand frames and must not get past the first.
func TestAStationThatCannotUnkeyExitsWithItsOwnStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	rig := startFakeRigctld(t)
	rig.mu.Lock()
	rig.stuck = true
	rig.mu.Unlock()
	cmd := exec.Command(buildSterna(t), "tx", "-mycall", "N0CALL", "-audio", "wav", "-in", longHissWAV(t),
		"-ptt", rig.spec(), "-count", "1000", "-interval", "10ms")
	p := startStopping(t, cmd, "radio ready")
	err := p.wait(t)
	out := p.output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitTransmitterLost {
		t.Fatalf("exited with %v; want status %d:\n%s", err, exitTransmitterLost, out)
	}
	if !strings.Contains(out, "CHECK THE RADIO") || !strings.Contains(out, "could not be released") {
		t.Errorf("the output does not say the transmitter could not be released:\n%s", out)
	}
	if _, keys := rig.state(); keys != 1 {
		t.Errorf("the line was keyed %d times; a station that could not release its first keyup "+
			"must not key a second", keys)
	}
}
