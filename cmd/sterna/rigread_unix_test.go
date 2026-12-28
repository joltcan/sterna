//go:build !windows

package main

import (
	"io"
	"log/slog"
	"testing"
)

// -rig reads the radio and never keys or unkeys it. A monitor station is
// started beside the program that owns the radio's PTT, often through this
// same rigctld, and rx is run beside anything: a release sent to rigctld
// from either cuts short whatever that other program is transmitting.
func TestReadingTheRadioThroughRigctldNeverTouchesItsPTT(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, set := range map[string]func(*radioFlags){
		"a monitor station": func(rf *radioFlags) { rf.monitor = true },
		"rx":                func(rf *radioFlags) { rf.receiveOnly = true },
		"a VOX station":     func(rf *radioFlags) {},
	} {
		rig := startFakeRigctld(t)
		rf := defaultRadioFlags(t)
		rf.backend, rf.rigAddr = "null", rig.ln.Addr().String()
		set(&rf)
		r, err := rf.open(logger, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r.Close()
		if keys, unkeys := rig.releases(); keys != 0 || unkeys != 0 {
			t.Errorf("%s given -rig sent rigctld %d key and %d release commands; it is there to read "+
				"the radio's frequency and mode", name, keys, unkeys)
		}
	}

	// `sterna rig` is the same reading with nothing else around it, and the
	// command an operator runs to see what a working station's radio is
	// doing. It reports whether the radio is keyed; it must not change it.
	rig := startFakeRigctld(t)
	if err := cmdRig([]string{"-rig", rig.ln.Addr().String()}); err != nil {
		t.Fatalf("sterna rig: %v", err)
	}
	if keys, unkeys := rig.releases(); keys != 0 || unkeys != 0 {
		t.Errorf("sterna rig sent rigctld %d key and %d release commands for a look at the radio", keys, unkeys)
	}
}
