//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
)

// run whose capture dies must not exit 0.
//
// rx was made to say so in e82580f, and that commit's message says run needed
// no change because the session already returns an error on the same closed
// channel. Nobody had checked it on the binary, which is where a service
// manager or a harness reads it. This does: the sox backend
// with a stand-in `rec` on PATH that delivers two seconds of silence and
// exits, which is what arecord or rec does when its device goes away.
//
// -monitor, so nothing here can key anything, no PTT device is opened, and
// `play` is only looked up, never run. No sound card is opened: the stand-in
// is the whole capture.
func TestRunExitsNonZeroWhenTheCaptureDies(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := buildSterna(t)
	tools := filepath.Join(t.TempDir(), "tools")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := "#!/bin/sh\nhead -c 192000 /dev/zero\n"
	for name, script := range map[string]string{"rec": rec, "play": "#!/bin/sh\ncat >/dev/null\n"} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0o755); err != nil { //nolint:gosec // a test's stand-in tool has to be executable
			t.Fatal(err)
		}
	}
	// Retried on a lost port, for the reason startOnFreePorts gives.
	var out []byte
	var err error
	for attempt := 1; attempt <= 5; attempt++ {
		cmd := exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "sox", "-ptt", "none", "-monitor",
			"-port", strconv.Itoa(freePortPair(t)))
		cmd.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err = cmd.CombinedOutput()
		if !strings.Contains(string(out), "already in use") {
			break
		}
	}
	text := string(out)
	if !strings.Contains(text, `msg="modem running"`) {
		t.Fatalf("run never got as far as running, so this says nothing about a capture that dies: %v\n%s", err, text)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("run with a capture that died: err = %v, want exit status 1\n%s", err, text)
	}
	// And says what happened, in rx's words for the same event. It said
	// "arq: receiver stopped", which names the link layer and not the audio
	// device that went away.
	want := "sterna: the audio capture ended with nobody stopping it: the audio device is no longer " +
		"delivering samples (sox)"
	if !strings.Contains(text, want) {
		t.Errorf("run did not say that its audio device stopped:\n%s", text)
	}
	if strings.Contains(text, "receiver stopped") {
		t.Errorf("run still names the link layer's receiver for a dead audio device:\n%s", text)
	}
}

// run over a recording ends when the recording does, with exit status 0 and
// a line that says so: what rx does at the end of a file, and what a script
// replaying a capture expects of a run that finished. It exited 1 with
// "arq: receiver stopped", the same as a sound card that went away.
func TestRunExitsZeroAtTheEndOfARecording(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := buildSterna(t)
	in := filepath.Join(t.TempDir(), "silence.wav")
	if err := audio.WriteWAV(in, make([]int16, audio.SampleRate)); err != nil {
		t.Fatal(err)
	}
	var out []byte
	var err error
	for attempt := 1; attempt <= 5; attempt++ {
		out, err = exec.Command(bin, "run", "-mycall", "N0CALL", "-audio", "wav", "-in", in, "-monitor",
			"-port", strconv.Itoa(freePortPair(t))).CombinedOutput()
		if !strings.Contains(string(out), "already in use") {
			break
		}
	}
	text := string(out)
	if err != nil {
		t.Fatalf("run over a recording: %v, want exit status 0\n%s", err, text)
	}
	if !strings.Contains(text, `msg="stopped: the audio file ended"`) {
		t.Errorf("run did not say that it stopped because the file ended:\n%s", text)
	}
	if strings.Contains(text, "receiver stopped") || strings.Contains(text, "no longer delivering") {
		t.Errorf("run reported the end of a recording as a failure:\n%s", text)
	}
}
