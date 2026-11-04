package audio

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
)

// commandSet builds the capture and playback command lines for one host audio
// system. Keeping this as data rather than code makes it easy to add backends
// (pipewire's pw-cat, ffmpeg, a Windows tool) without touching the plumbing.
type commandSet struct {
	name string
	// capture returns a command that writes raw S16LE mono to stdout forever.
	capture func(device string) *exec.Cmd
	// play returns a command that reads raw S16LE mono from stdin and exits
	// once it has been played.
	play func(device string) *exec.Cmd
	// hint is shown when the tool is missing.
	hint string
}

var alsaCommands = commandSet{
	name: "alsa",
	// Deliberately not -q. Quiet mode is what a shell user wants and exactly
	// what a program does not: alsa-utils reports a dropped-sample event only
	// on stderr, and suppressing it leaves a hole in the audio with nothing to
	// explain it. The banner it prints instead is one Debug line per stream,
	// and it usefully states the format the card actually accepted.
	capture: func(device string) *exec.Cmd {
		args := []string{"-t", "raw", "-f", "S16_LE", "-r", fmt.Sprint(SampleRate), "-c", "1"}
		if device != "" {
			args = append(args, "-D", device)
		}
		return exec.Command("arecord", args...)
	},
	play: func(device string) *exec.Cmd {
		args := []string{"-t", "raw", "-f", "S16_LE", "-r", fmt.Sprint(SampleRate), "-c", "1"}
		if device != "" {
			args = append(args, "-D", device)
		}
		return exec.Command("aplay", args...)
	},
	hint: "install alsa-utils (Debian/Raspberry Pi OS: apt install alsa-utils)",
}

var soxCommands = commandSet{
	name: "sox",
	capture: func(device string) *exec.Cmd {
		// No -d, and that omission is the whole point. `rec` already means
		// `sox -d`, so an explicit -d adds a *second* default-device input and
		// the invocation stalls producing nothing whatsoever — not less audio,
		// no audio, indefinitely. sox is the default backend on macOS, so
		// capture there had never worked at all: sterna reported an -Inf level
		// and hundreds of overruns while sox on its own, given the same
		// AUDIODEV, recorded the same signal perfectly.
		args := []string{"-q", "-t", "raw", "-b", "16", "-e", "signed-integer",
			"-r", fmt.Sprint(SampleRate), "-c", "1", "-"}
		cmd := exec.Command("rec", args...)
		if device != "" {
			cmd.Env = append(cmd.Environ(), "AUDIODEV="+device)
		}
		return cmd
	},
	play: func(device string) *exec.Cmd {
		args := []string{"-q", "-t", "raw", "-b", "16", "-e", "signed-integer",
			"-r", fmt.Sprint(SampleRate), "-c", "1", "-"}
		cmd := exec.Command("play", args...)
		if device != "" {
			cmd.Env = append(cmd.Environ(), "AUDIODEV="+device)
		}
		return cmd
	},
	hint: "install sox (macOS: brew install sox, Debian: apt install sox)",
}

type execDevice struct {
	cfg  Config
	cmds commandSet
	log  *slog.Logger

	mu       sync.Mutex
	captured *exec.Cmd
	closed   bool
}

func openExec(cfg Config, cmds commandSet) (Device, error) {
	// Fail at startup rather than at the first transmission.
	probe := cmds.play("").Path
	if probe == "" {
		return nil, fmt.Errorf("audio: %s backend unavailable: %s", cmds.name, cmds.hint)
	}
	if _, err := exec.LookPath(cmds.play("").Args[0]); err != nil {
		return nil, fmt.Errorf("audio: %s backend needs %q: %s", cmds.name, cmds.play("").Args[0], cmds.hint)
	}
	return &execDevice{cfg: cfg, cmds: cmds, log: cfg.Logger}, nil
}

func (d *execDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	cmd := d.cmds.capture(d.cfg.Capture)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Read, do not collect. This used to be a strings.Builder that nothing
	// ever looked at, which meant every "overrun!!!" the sound card reported
	// went into a buffer and died there — audio disappeared and the one line
	// that said why was thrown away by the program complaining about it.
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("audio: starting capture: %w", err)
	}
	go relayStderr(stderr, d.log, "capture")
	d.mu.Lock()
	d.captured = cmd
	d.mu.Unlock()

	out := make(chan []int16, 8)
	go func() {
		defer close(out)
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()
		buf := make([]byte, d.cfg.ChunkSamples*2)
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := io.ReadFull(stdout, buf)
			if n > 0 {
				chunk := bytesToSamples(buf[:n&^1])
				select {
				case out <- chunk:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return out, nil
}

func (d *execDevice) Play(samples []int16) error {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return fmt.Errorf("audio: device closed")
	}
	cmd := d.cmds.play(d.cfg.Playback)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("audio: starting playback: %w", err)
	}
	if _, err := stdin.Write(samplesToBytes(samples)); err != nil {
		stdin.Close()
		_ = cmd.Wait()
		return fmt.Errorf("audio: writing playback samples: %w", err)
	}
	// Closing stdin lets the player drain and exit; Wait then gives us an
	// honest "the audio has been played" signal, which is what PTT timing
	// depends on.
	if err := stdin.Close(); err != nil {
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("audio: playback failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	// A player that underran still exits successfully; it only says so on
	// stderr. That is a transmission the other end could not decode, so it
	// belongs in the log rather than in the discarded output of a call that
	// "succeeded".
	for _, line := range strings.Split(stderr.String(), "\n") {
		reportAudioToolLine(d.log, "playback", line)
	}
	return nil
}

// relayStderr forwards a helper process's diagnostics to the log as they
// happen, promoting the ones that mean lost audio.
func relayStderr(r io.Reader, log *slog.Logger, stream string) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		reportAudioToolLine(log, stream, sc.Text())
	}
}

// reportAudioToolLine classifies one line from arecord, aplay or sox.
//
// "overrun!!!" (capture) and "underrun!!!" (playback) are the sound card
// telling us samples were lost. Everything else is startup chatter, which is
// worth Debug because it states the format the card actually accepted.
func reportAudioToolLine(log *slog.Logger, stream, line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	l := strings.ToLower(line)
	if strings.Contains(l, "overrun") || strings.Contains(l, "underrun") || strings.Contains(l, "xrun") {
		log.Warn("audio: the sound card dropped samples — expect a corrupted or missing frame",
			"stream", stream, "detail", line)
		return
	}
	log.Debug("audio helper", "stream", stream, "detail", line)
}

func (d *execDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	if d.captured != nil && d.captured.Process != nil {
		_ = d.captured.Process.Kill()
	}
	return nil
}

func (d *execDevice) logger() *slog.Logger { return d.log }

func (d *execDevice) String() string {
	capture, playback := d.cfg.Capture, d.cfg.Playback
	if capture == "" {
		capture = "default"
	}
	if playback == "" {
		playback = "default"
	}
	return fmt.Sprintf("%s in=%s out=%s @%d Hz", d.cmds.name, capture, playback, SampleRate)
}
