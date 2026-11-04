//go:build linux || darwin

package ptt

import (
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

// The first-day PTT failures are an unplugged interface and a port another
// program holds, and each needs its own advice. Every open failure used to
// ask about the dialout group, which fits only one of them, and on macOS none.
func TestSerialOpenErrorNamesTheLikelyCause(t *testing.T) {
	// A device that cannot exist, opened for real: the path through Open is
	// the one an operator's typo takes.
	_, err := Open("serial:/dev/sterna-no-such-port:dtr-rts")
	if err == nil {
		t.Fatal("a port that does not exist was opened")
	}
	if !strings.Contains(err.Error(), "plugged in") || strings.Contains(err.Error(), "dialout") {
		t.Errorf("a missing port gave %q; want it asked whether the interface is plugged in, and nothing about groups", err)
	}

	for _, c := range []struct {
		errno syscall.Errno
		want  string
	}{
		{syscall.EBUSY, "another program"},
		{syscall.EACCES, "may not open"},
	} {
		got := serialOpenError("/dev/ttyACM0", &fs.PathError{Op: "open", Path: "/dev/ttyACM0", Err: c.errno})
		if !strings.Contains(got.Error(), c.want) {
			t.Errorf("%v gave %q, want it to say %q", c.errno, got, c.want)
		}
	}
	// Anything else passes through unannotated rather than with a guess.
	if got := serialOpenError("/dev/ttyACM0", fmt.Errorf("odd")); strings.Contains(got.Error(), "(") {
		t.Errorf("an unrecognised failure was annotated: %q", got)
	}
}
