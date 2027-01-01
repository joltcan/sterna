//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
)

// rx whose capture dies must not exit 0.
//
// A harness, a systemd unit or a shell loop reads rx's exit status, and rx
// returned nil whenever the radio's frames channel closed — which is a WAV
// replay reaching the end of its file, and is also a sound card unplugged
// under a live station. The second left a receiver that had stopped
// receiving reporting success.
//
// The live case here is the sox backend with a stand-in `rec` on PATH that
// delivers half a second of silence and exits, which is what arecord or rec
// does when its device goes away. Nothing here opens a sound card or a PTT
// device: rx never transmits and `play` is only looked up, never run.
func TestRXExitStatusSaysWhetherTheCaptureDied(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := buildSterna(t)
	dir := t.TempDir()

	t.Run("capture dies", func(t *testing.T) {
		tools := filepath.Join(dir, "tools")
		if err := os.Mkdir(tools, 0o755); err != nil {
			t.Fatal(err)
		}
		rec := "#!/bin/sh\nhead -c 48000 /dev/zero\n"
		for name, script := range map[string]string{"rec": rec, "play": "#!/bin/sh\ncat >/dev/null\n"} {
			if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0o755); err != nil { //nolint:gosec // a test's stand-in tool has to be executable
				t.Fatal(err)
			}
		}
		cmd := exec.Command(bin, "rx", "-audio", "sox", "-ptt", "none")
		cmd.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("rx with a capture that died: err = %v, want exit status 1\n%s", err, out)
		}
		text := string(out)
		// The report is still owed: what was heard before the device went
		// is exactly what somebody looking at a dead station wants.
		if !strings.Contains(text, "msg=stopped") {
			t.Errorf("rx did not report before exiting:\n%s", text)
		}
		if !strings.Contains(text, "sterna: the audio capture ended") {
			t.Errorf("rx did not say why it exited:\n%s", text)
		}
	})

	t.Run("replay reaches the end of the file", func(t *testing.T) {
		wav := filepath.Join(dir, "silence.wav")
		if err := audio.WriteWAV(wav, make([]int16, audio.SampleRate/2)); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(bin, "rx", "-audio", "wav", "-in", wav, "-ptt", "none").CombinedOutput()
		if err != nil {
			t.Fatalf("rx replaying a file to its end: %v, want exit status 0\n%s", err, out)
		}
		if !strings.Contains(string(out), "msg=stopped") {
			t.Errorf("rx did not report at the end of the file:\n%s", out)
		}
	})
}
