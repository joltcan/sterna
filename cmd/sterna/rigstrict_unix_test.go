//go:build !windows

package main

import (
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
)

// open gives back the PTT line it had already opened when the radio turns
// out not to be usable. The line is a stand-in rigctld's, which is sent a
// release when the keyer closes. -rig points at a second stand-in, so that
// whatever the first is sent is the keyer's alone. Both answer every question
// with a bare acknowledgement, so the radio's frequency and mode cannot be
// read: a radio that is not ready.
//
// The audio device open closes on the same paths is not seen here: it is the
// null device, and closing that leaves nothing to look at.
func TestOpenReleasesThePTTLineWhenTheRadioIsNotReady(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	flags := func(rig *fakeRigctld, rigAddr string) radioFlags {
		rf := defaultRadioFlags(t)
		rf.backend, rf.pttSpec, rf.rigAddr = "null", rig.spec(), rigAddr
		return rf
	}
	released := func(t *testing.T, rig *fakeRigctld, when string) {
		t.Helper()
		if _, unkeys := rig.releases(); unkeys == 0 {
			t.Errorf("%s: the PTT line was left open, with no release sent to it", when)
		}
	}

	// -rig-strict refuses a radio that is not ready. It had no test at all.
	rig := startFakeRigctld(t)
	rf := flags(rig, startFakeRigctld(t).ln.Addr().String())
	rf.rigStrict = true
	r, err := rf.open(logger, nil)
	if err == nil {
		r.Close()
		t.Fatal("-rig-strict started on a radio whose frequency and mode could not be read")
	}
	if !strings.Contains(err.Error(), "radio not ready") {
		t.Errorf("-rig-strict refused with %q, want it to say the radio is not ready", err)
	}
	released(t, rig, "-rig-strict refusing")

	// Without it the same radio is a warning, and the station starts.
	rig = startFakeRigctld(t)
	rf = flags(rig, startFakeRigctld(t).ln.Addr().String())
	if r, err = rf.open(logger, nil); err != nil {
		t.Fatalf("a radio that is not ready stopped a station that did not ask for -rig-strict: %v", err)
	}
	r.Close()

	// A rigctld that is not there at all, strict or not.
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := gone.Addr().String()
	gone.Close()
	rig = startFakeRigctld(t)
	rf = flags(rig, addr)
	if r, err = rf.open(logger, nil); err == nil {
		r.Close()
		t.Fatal("open succeeded with -rig naming an address nothing listens on")
	}
	released(t, rig, "-rig unreachable")
}
