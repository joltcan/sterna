package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"sterna/internal/audio"
)

// cmdLevels is a receive level meter, and it exists because setting audio
// levels on a radio is a knob-turning job and every other tool here reports
// too slowly to turn a knob against.
//
// It answers the two questions that decide whether a link will work, and it
// separates them, because on an FM receiver they move in opposite directions:
//
//   - With the channel idle, the reading is the receiver's own hiss with the
//     squelch open. That is the noise floor, and it is what the audio gain
//     sets. Measured on two handhelds it read -13 dBFS, some 45 dB hotter
//     than the cabled bench's -63, and no amount of transmit power recovers
//     signal-to-noise the receive gain has already thrown away.
//   - With a station transmitting, the reading is the signal. FM capture
//     quiets the hiss, so this is what to set against the clipping point.
//
// Aim for an idle floor near -50 dBFS and a signal peak of -15 to -25.
// Above about -6 dBFS the converter is clipping.
func cmdLevels(args []string) error {
	fs := flag.NewFlagSet("levels", flag.ExitOnError)
	backend := fs.String("audio", "", "audio backend (default: this platform's native one)")
	in := fs.String("in", "", "capture device (default: the one that looks like a radio)")
	every := fs.Duration("interval", time.Second, "how often to print a reading")
	plain := fs.Bool("plain", false, "one line per reading instead of a redrawn meter, for logging")
	if err := fs.Parse(args); err != nil {
		return err
	}

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, err := audio.Open(audio.Config{Backend: *backend, Capture: *in, Logger: quiet})
	if err != nil {
		return err
	}
	defer dev.Close() //nolint:errcheck // closing on the way out

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stream, err := dev.Capture(ctx)
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "%s — idle reading is the noise floor, aim near -50 dBFS; "+
		"a signal should peak at -15 to -25. Ctrl-C to stop.\n", dev)

	tick := time.NewTicker(*every)
	defer tick.Stop()

	// Everything below is accumulated between ticks and reset after each
	// print, so a reading describes its own interval rather than all of
	// history — which is the whole point when someone is turning a knob.
	var peak float64
	var sumSq float64
	var n int
	// A rolling floor over recent intervals, so the quietest moments stand
	// out from a channel that is busy part of the time.
	var recent []float64

	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr)
			return nil
		case chunk, ok := <-stream:
			if !ok {
				fmt.Fprintln(os.Stderr, "\naudio device closed")
				return nil
			}
			for _, s := range chunk {
				v := math.Abs(float64(s))
				if v > peak {
					peak = v
				}
				sumSq += v * v
				n++
			}
		case <-tick.C:
			if n == 0 {
				continue
			}
			rms := math.Sqrt(sumSq / float64(n))
			recent = append(recent, rms)
			if len(recent) > 30 {
				recent = recent[1:]
			}
			sorted := append([]float64(nil), recent...)
			sort.Float64s(sorted)
			floor := sorted[len(sorted)/10]

			line := fmt.Sprintf("peak %s  rms %s  floor %s  %s  %s",
				meterDB(peak), meterDB(rms), meterDB(floor), bar(peak), verdict(peak, floor))
			if *plain {
				fmt.Println(line)
			} else {
				fmt.Printf("\r\033[K%s", line)
			}
			peak, sumSq, n = 0, 0, 0
		}
	}
}

// meterDB renders a linear int16 amplitude as dBFS in a fixed width, so the
// numbers do not jitter sideways while someone is watching them move. The
// package's own dbfs() takes an already-normalised level; this one does the
// scaling, and keeping them apart avoids a unit confusion in the one tool
// whose entire job is reporting units correctly.
func meterDB(v float64) string {
	if v <= 0 {
		return "  -inf dB"
	}
	return fmt.Sprintf("%6.1f dB", 20*math.Log10(v/32768))
}

// bar is a 20-cell meter spanning -60 to 0 dBFS.
func bar(peak float64) string {
	const cells = 20
	d := -60.0
	if peak > 0 {
		d = 20 * math.Log10(peak/32768)
	}
	filled := int(math.Round((d + 60) / 60 * cells))
	if filled < 0 {
		filled = 0
	}
	if filled > cells {
		filled = cells
	}
	return "[" + strings.Repeat("#", filled) + strings.Repeat(".", cells-filled) + "]"
}

// verdict names what the numbers mean, because "-13 dBFS" is only actionable
// if you already know what to compare it against.
func verdict(peak, floor float64) string {
	pd, fd := -99.0, -99.0
	if peak > 0 {
		pd = 20 * math.Log10(peak/32768)
	}
	if floor > 0 {
		fd = 20 * math.Log10(floor/32768)
	}
	switch {
	case pd > -6:
		return "CLIPPING — turn the receive audio down"
	case fd > -30:
		return "floor very hot — turn the radio's volume down"
	case fd > -45:
		return "floor high — a little lower would help"
	case pd > -30 && pd-fd > 20:
		return fmt.Sprintf("signal %.0f dB over the floor", pd-fd)
	default:
		return "idle"
	}
}
