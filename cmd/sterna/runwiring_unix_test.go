//go:build !windows

package main

import (
	"math/rand"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
)

// run's own wiring, radio, session and host interface together, in this
// process, where the race detector can see it. Every other test of run
// drives a binary built without -race, and the link tests compose stations
// without run's callbacks, so the one path every operator takes was invisible
// to the detector: the busy callback, which the capture goroutine calls from
// the first chunk of audio, read the host interface's handle before run had
// written it.
//
// The audio is a WAV file, so the capture delivers real chunks and then ends,
// and run stops by itself when it does: no signal and no sleep. -monitor, and
// nothing here can key a radio.
func TestRunWiringEndsCleanlyAtTheEndOfItsAudio(t *testing.T) {
	in := filepath.Join(t.TempDir(), "hiss.wav")
	rng := rand.New(rand.NewSource(1))
	hiss := make([]int16, audio.SampleRate) // one second of low hiss
	for i := range hiss {
		hiss[i] = int16(rng.NormFloat64() * 300)
	}
	if err := audio.WriteWAV(in, hiss); err != nil {
		t.Fatal(err)
	}
	// Retried on a lost port, for the reason startOnFreePorts gives.
	var err error
	for attempt := 1; attempt <= 5; attempt++ {
		err = cmdRun([]string{"-mycall", "N0CALL", "-audio", "wav", "-in", in, "-monitor",
			"-port", strconv.Itoa(freePortPair(t))})
		if err == nil || !strings.Contains(err.Error(), "already in use") {
			break
		}
	}
	// The file ran out, which is the run finishing, as it is for rx: no
	// error, so exit status 0. It used to end with "arq: receiver stopped"
	// and status 1, the same as a sound card that was unplugged.
	if err != nil {
		t.Fatalf("run over a one-second file ended with %v, want it to end cleanly with the file", err)
	}
}

// hissWAV writes a second of low hiss for a command to read as its capture.
// A command given it ends by itself when the file does, whatever else it was
// told, so a test that expects a refusal cannot be left running a station if
// the refusal is ever lost.
func hissWAV(t *testing.T) string {
	t.Helper()
	in := filepath.Join(t.TempDir(), "hiss.wav")
	rng := rand.New(rand.NewSource(1))
	hiss := make([]int16, audio.SampleRate)
	for i := range hiss {
		hiss[i] = int16(rng.NormFloat64() * 300)
	}
	if err := audio.WriteWAV(in, hiss); err != nil {
		t.Fatal(err)
	}
	return in
}

// run refuses a -probe-budget outside the range, where the operator can see
// it. checkProbeBudget is tested by itself; that run calls it was not, and
// without the call -probe-budget 1ms starts a station whose link layer takes
// the figure as given: it answers forged probes as fast as they come.
func TestRunRefusesAProbeBudgetOutsideTheRange(t *testing.T) {
	in := hissWAV(t)
	for _, budget := range []string{"1ms", "0s", "48h"} {
		err := cmdRun([]string{"-mycall", "N0CALL", "-audio", "wav", "-in", in, "-monitor",
			"-port", strconv.Itoa(freePortPair(t)), "-probe-budget", budget})
		if err == nil || !strings.Contains(err.Error(), "-probe-budget") {
			t.Errorf("run -probe-budget %s: %v, want a refusal that names the flag", budget, err)
		}
	}
}

// rx is the command that sets receiveOnly, and so the one that must never
// reach for the PTT device whatever -ptt says. The flag's effect on open is
// tested with the flag set by the test; this is the command setting it. The
// harnesses pass rx a -ptt, and a serial port opened raises its control
// lines, which on an RTS-keyed interface is a keyup.
func TestRXCommandNeverOpensThePTTDevice(t *testing.T) {
	err := cmdRX([]string{"-audio", "wav", "-in", hissWAV(t), "-ptt", "serial:/dev/sterna-no-such-port:rts"})
	if err != nil {
		t.Fatalf("rx given a PTT port that does not exist: %v; it must never look at it", err)
	}
}
