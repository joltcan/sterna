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
	// The session ends because its receiver did: the file ran out.
	if err == nil || !strings.Contains(err.Error(), "receiver stopped") {
		t.Fatalf("run over a one-second file ended with %v, want the receiver stopping", err)
	}
}
