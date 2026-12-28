//go:build !windows

package audio

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The alsa-exec and sox backends are one piece of plumbing around two helper
// programs, and none of the plumbing was run by a test: not the capture
// stream, not Play, not Close (audit 2026-12-27, radio-audio-16). The helpers
// here are sh and cat standing in for arecord, aplay, rec and play, so no
// sound card is opened and nothing is installed.

// lockedBuffer is a log a helper's stderr relay can write while a test reads
// it: the relay is a goroutine of its own.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// shDevice is an exec backend whose capture and playback helpers are the
// given sh scripts. $0 in a script is arg.
func shDevice(t *testing.T, capture, play, arg string) (*execDevice, *lockedBuffer) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on this machine")
	}
	out := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &execDevice{
		cfg: Config{ChunkSamples: 100},
		cmds: commandSet{
			name:    "test",
			capture: func(string) *exec.Cmd { return exec.Command("sh", "-c", capture, arg) },
			play:    func(string) *exec.Cmd { return exec.Command("sh", "-c", play, arg) },
		},
		log: log,
	}, out
}

// ramp is n samples that are each their own index, so a chunk out of place
// or a byte out of step shows.
func ramp(n int) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(i*7 - 900)
	}
	return s
}

// next takes one chunk from a capture stream, or reports that it closed.
func next(t *testing.T, stream <-chan []int16) ([]int16, bool) {
	t.Helper()
	select {
	case c, ok := <-stream:
		return c, ok
	case <-time.After(20 * time.Second):
		t.Fatal("the capture stream neither delivered nor closed")
		return nil, false
	}
}

// What the helper writes arrives as chunks of the configured size, in order,
// and when the helper exits the stream closes: that close is how the radio
// learns its capture has died, and the station exits on it.
func TestAHelpersCaptureArrivesInChunksAndEndsWithIt(t *testing.T) {
	raw := filepath.Join(t.TempDir(), "capture.raw")
	want := ramp(250)
	// An odd byte at the end, as a helper killed mid-sample leaves.
	if err := os.WriteFile(raw, append(samplesToBytes(want), 0x55), 0o600); err != nil {
		t.Fatal(err)
	}
	d, _ := shDevice(t, `cat "$0"`, `exit 1`, raw)
	defer d.Close()
	stream, err := d.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []int16
	var sizes []int
	for {
		c, ok := next(t, stream)
		if !ok {
			break
		}
		sizes = append(sizes, len(c))
		got = append(got, c...)
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) {
		t.Errorf("chunks of %v samples; want 100, 100 and the 50 left when the helper exited", sizes)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the samples captured are not the ones the helper wrote")
	}
}

// Close stops a capture whose helper would run for ever, which arecord does.
// The helper is killed and the stream closes; without the kill the process
// outlives the station and keeps the sound card.
func TestCloseStopsACaptureHelperThatWouldRunForEver(t *testing.T) {
	raw := filepath.Join(t.TempDir(), "capture.raw")
	if err := os.WriteFile(raw, samplesToBytes(ramp(100)), 0o600); err != nil {
		t.Fatal(err)
	}
	// exec, so the process the backend holds is the one that would not end.
	d, _ := shDevice(t, `cat "$0"; exec sleep 600`, `exit 1`, raw)
	stream, err := d.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if d.captured != nil && d.captured.Process != nil {
			_ = d.captured.Process.Kill()
		}
	})
	if c, ok := next(t, stream); !ok || len(c) != 100 {
		t.Fatalf("the first chunk: %d samples, stream open %v", len(c), ok)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if c, ok := next(t, stream); ok {
		t.Fatalf("after Close the stream delivered %d more samples and stayed open", len(c))
	}
}

// What a capture helper says on stderr reaches the log, to its last line. It
// used to be collected and never read, so every overrun the card reported
// was thrown away.
//
// The last line is the one that matters most and the one that was still
// being lost: a helper that gives up says why and exits ("rec FAIL sox:
// Sorry, there is no default audio device configured"), its stdout ends, and
// the capture goroutine called cmd.Wait, which closes the stderr pipe under
// a relay that had not read to the end of it. With one line the loss needed
// an unlucky schedule. Here the helper says a thousand lines in one write
// and exits, so the relay is still reading when the helper has gone.
func TestACaptureHelpersStderrReachesTheLogToItsLastLine(t *testing.T) {
	const lines = 1000
	var said strings.Builder
	for i := 1; i <= lines; i++ {
		said.WriteString("overrun!!! number " + strconv.Itoa(i) + "\n")
	}
	// Well inside what a pipe holds, so cat is not kept waiting for a reader.
	if said.Len() > 32<<10 {
		t.Fatalf("%d bytes of stderr may not fit a pipe", said.Len())
	}
	file := filepath.Join(t.TempDir(), "stderr.txt")
	if err := os.WriteFile(file, []byte(said.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not exec: sh keeps the helper's stdout open until cat has written, as
	// a real helper's stays open until it exits. With exec the redirection
	// closes stdout before a byte is written, the capture loop takes that
	// for the helper's end and kills it, and the test shows nothing.
	d, out := shDevice(t, `cat "$0" >&2`, `exit 1`, file)
	defer d.Close()
	stream, err := d.Capture(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, ok := next(t, stream); !ok {
			break
		}
	}
	// The stream has closed, and it closes after the helper has been waited
	// for: everything the helper said is in the log by now or never will be.
	got := out.String()
	if n := strings.Count(got, "dropped samples"); n != lines {
		t.Errorf("%d of the helper's %d overrun lines reached the log", n, lines)
	}
	if !strings.Contains(got, "number "+strconv.Itoa(lines)+"\"") {
		t.Errorf("the last thing the helper said is not in the log")
	}
}

// A capture stopped by its context kills its helper and waits for it. Close
// has a kill of its own, which is the one the test above reaches; a station
// that cancels its capture and keeps the device, as a restart of the receiver
// does, has only this one, and without it the helper runs on holding the
// sound card (review 2026-12-28).
//
// The helper never ends by itself and never stops writing. That it was
// reaped shows in its ProcessState, which Wait fills in before the stream
// closes.
func TestACancelledCaptureKillsItsHelper(t *testing.T) {
	d, _ := shDevice(t, `exec cat /dev/zero`, `exit 1`, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := d.Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Whatever else happens, the test leaves no cat behind it.
	t.Cleanup(func() { _ = d.captured.Process.Kill() })
	if c, ok := next(t, stream); !ok || len(c) != 100 {
		t.Fatalf("the first chunk: %d samples, stream open %v", len(c), ok)
	}
	cancel()
	for {
		if _, ok := next(t, stream); !ok {
			break
		}
	}
	if d.captured.ProcessState == nil {
		t.Fatal("the stream closed with the helper not waited for")
	}
}

// Play hands the helper the samples as S16LE and returns only when the
// helper has exited. That wait is PTT timing: the radio unkeys when Play
// returns, and a Play that returned once the samples were in the pipe would
// unkey with the audio still to come.
//
// The helper here finishes its work a moment after it has read everything,
// and leaves a marker when it has. The marker is looked for the instant Play
// returns: the test does not wait for it.
func TestPlayReturnsWhenTheHelperHasFinished(t *testing.T) {
	dir := t.TempDir()
	d, _ := shDevice(t, `exit 1`, `cat > "$0/played.raw"; sleep 0.3; : > "$0/finished"`, dir)
	want := ramp(3000)
	if err := d.Play(want); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "finished")); err != nil {
		t.Fatal("Play returned before the helper had finished playing")
	}
	got, err := os.ReadFile(filepath.Join(dir, "played.raw"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, samplesToBytes(want)) {
		t.Errorf("the helper was given %d bytes that are not the samples as S16LE (%d bytes)", len(got), 2*len(want))
	}
}

// A transmission the helper did not play is an error, with what the helper
// said: it is the only sign the station gets that it keyed a silent carrier.
func TestAPlaybackThatFailsIsAnError(t *testing.T) {
	for _, tc := range []struct {
		name, play string
		say        []string
	}{
		{"the helper exits non-zero after reading", `cat > /dev/null; echo "aplay: audio open error: Device or resource busy" >&2; exit 3`,
			[]string{"playback failed", "Device or resource busy"}},
		{"the helper exits without reading", `exit 1`, nil},
		// The same with nothing wrong in its exit status: the write that
		// could not be made is then the only sign, and it could be ignored
		// with the row above passing on its status alone.
		{"the helper exits without reading and reports success", `exit 0`, []string{"writing playback samples"}},
	} {
		d, _ := shDevice(t, `exit 1`, tc.play, "")
		// More than a pipe holds, so a helper that reads nothing is noticed
		// in the write as well as in the exit status.
		err := d.Play(ramp(200000))
		if err == nil {
			t.Errorf("%s: Play reported success", tc.name)
			continue
		}
		for _, say := range tc.say {
			if !strings.Contains(err.Error(), say) {
				t.Errorf("%s: the error does not say %q: %v", tc.name, say, err)
			}
		}
	}

	// And one that cannot be started at all.
	d, _ := shDevice(t, `exit 1`, `exit 0`, "")
	d.cmds.play = func(string) *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "no-such-player")) }
	if err := d.Play(ramp(10)); err == nil || !strings.Contains(err.Error(), "starting playback") {
		t.Errorf("a player that does not exist: Play returned %v", err)
	}
}

// A player that underran exits zero and says so only on stderr. Play is a
// success, since the audio went out, and the line is in the log as the
// dropped samples it reports.
func TestAnUnderrunAPlayerReportsIsLogged(t *testing.T) {
	d, out := shDevice(t, `exit 1`, `cat > /dev/null; echo "underrun!!! (at least 3.210 ms long)" >&2`, "")
	if err := d.Play(ramp(100)); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "underrun!!!") {
		t.Errorf("the player's underrun is not in the log as a warning: %q", got)
	}
}

// A closed device plays nothing: no helper is started for it.
func TestPlayOnAClosedExecDeviceStartsNothing(t *testing.T) {
	dir := t.TempDir()
	d, _ := shDevice(t, `exit 1`, `: > "$0/started"; cat > /dev/null`, dir)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Play(ramp(10)); err == nil {
		t.Error("Play on a closed device reported success")
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Error("a player was started for a device that had been closed")
	}
}

// The backend is refused at startup when its player is not installed, with
// the line that says what to install, and not at the first transmission.
func TestAnExecBackendWithoutItsPlayerIsRefusedAtOpen(t *testing.T) {
	missing := commandSet{
		name: "alsa",
		play: func(string) *exec.Cmd { return exec.Command("sterna-test-no-such-player") },
		hint: "install alsa-utils",
	}
	if _, err := openExec(Config{}, missing); err == nil || !strings.Contains(err.Error(), "install alsa-utils") ||
		!strings.Contains(err.Error(), "sterna-test-no-such-player") {
		t.Errorf("a backend whose player is missing: %v; want it refused, naming the tool and the fix", err)
	}
	present := commandSet{name: "test", play: func(string) *exec.Cmd { return exec.Command("sh") }}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on this machine")
	}
	if _, err := openExec(Config{}, present); err != nil {
		t.Errorf("a backend whose player is installed was refused: %v", err)
	}
}
