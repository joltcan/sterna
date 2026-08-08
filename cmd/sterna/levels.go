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
//     squelch open. On FM that is loud by design -- muting it is the entire
//     job of the squelch -- so it sits within a few dB of where a received
//     signal will sit, and it is a usable stand-in when nobody is talking.
//   - With a station transmitting, the reading is the signal. FM capture
//     quiets the hiss, so this is what to set against the clipping point.
//
// Aim for a PEAK of about -15 dBFS either way, but do not work at it: the
// usable range is enormous. Replaying a real on-air QAM16-3/4 recording at
// gains from +12 to -50 dB decoded all seven frames at every level from -1
// down to -63 dBFS peak -- 62 dB with no degradation at all. It first lost a
// frame at 0 dBFS, where the samples clip, and again at -72 dBFS (4 of 7),
// and died at -78. Those are the guard rails, and they are the only two
// numbers here that were not guessed.
//
// The range is that wide because nothing downstream depends on level: the
// Schmidl & Cox timing metric is power-normalised, the reference pair divides
// out the channel's gain, and the LLRs are weighted by an estimated noise
// variance in which a constant scale factor cancels. Level is not a tuning
// parameter, it is a pair of guard rails 62 dB apart.
//
// This function first shipped telling operators to aim for a -50 dBFS noise
// floor, which was wrong and cost an evening of knob-turning. The figure came
// from comparing a real receiver's open-squelch hiss against the -63 dBFS of
// the virtual cable the bench tests run over -- a synthetic endpoint noise
// floor, not a radio, and not a comparable quantity. The correction matters
// beyond one bad constant: the audio gain cannot change signal-to-noise at
// all, because hiss and signal leave the receiver through the same amplifier
// and the knob scales both together. Only the RF link sets SNR. Every
// on-air recording that decoded here peaked at -13 to -15 dBFS.
//
// It also reports crest factor, the peak-to-RMS ratio, because a level alone
// cannot tell you whether you are looking at the right thing. Hiss is random,
// so over a second of samples its peak lands 12-13 dB above its RMS; a pure
// tone sits at 3.01 dB by definition, and a DC offset at 0. A reading of
// -50 dBFS looks like a correctly set floor and is one of the two things this
// tool exists to confirm -- but at 3 dB crest it is not hiss at all, it is a
// tone, and the usual cause is a squelch that is closed, which mutes exactly
// the noise you were trying to measure. That happened during bring-up: an
// operator read -50.2 dBFS at 3.1 dB crest and reasonably concluded the level
// was set, while the same device minutes later read -22.4 dBFS at 11.9 dB.
// The number was plausible, the waveform was not, and only the second of
// those is hard to fake.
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

	fmt.Fprintf(os.Stderr, "%s — open the squelch and aim for a peak near -15 dBFS, "+
		"but do not fuss: anything from -6 to -55 decodes identically. The crest column "+
		"reads 10-13 dB for hiss; near 3 dB means a tone, not a floor. Ctrl-C to stop.\n", dev)

	tick := time.NewTicker(*every)
	defer tick.Stop()

	// Everything below is accumulated between ticks and reset after each
	// print, so a reading describes its own interval rather than all of
	// history — which is the whole point when someone is turning a knob.
	var peak float64
	var sumSq float64
	var n int
	// A rolling floor over recent intervals, so the quietest moments stand
	// out from a channel that is busy part of the time -- and so that a knob
	// turned mid-session does not leave the meter comparing against a radio
	// that no longer exists.
	var floors floorTracker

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
			floor := floors.observe(rms)

			line := fmt.Sprintf("peak %s  rms %s  floor %s dBFS  crest %s  %s  %s",
				meterDB(peak), meterDB(rms), meterDB(floor), crestDB(peak, rms),
				bar(peak), verdict(peak, floor, rms))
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
		return "  -inf"
	}
	return fmt.Sprintf("%6.1f", 20*math.Log10(v/32768))
}

const (
	// floorWindow is how many intervals the rolling floor remembers.
	floorWindow = 30
	// stepRatio is how far above the floor counts as "not the floor": 4x in
	// amplitude, 12 dB, comfortably above hiss's own 10-13 dB crest.
	stepRatio = 4
	// staleAfter is how many consecutive elevated intervals mean the level
	// itself changed rather than a station transmitting.
	staleAfter = 5
)

// lowPercentile is the floor estimate: roughly the tenth percentile of recent
// interval RMS values, so an occasional transmission does not drag the floor
// up with it.
func lowPercentile(recent []float64) float64 {
	sorted := append([]float64(nil), recent...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/10]
}

// floorTracker holds the rolling noise floor and, more importantly, decides
// when to throw it away. A floor is only meaningful while it describes the
// radio in front of you, and the moment an operator turns the volume knob it
// stops doing that.
type floorTracker struct {
	recent   []float64
	elevated int
}

// observe folds in one interval's RMS and returns the current floor.
//
// A reading far above the floor is a transmission if it passes and a new
// level if it persists, and those need opposite responses: report the first
// as a signal, forget the floor for the second. Telling them apart by how
// long the elevation lasts is crude but it is the only distinction available
// from level alone -- crest factor does not separate them, since louder hiss
// is still hiss and an OFDM burst has much the same peak-to-RMS ratio as
// noise does.
func (f *floorTracker) observe(rms float64) float64 {
	f.recent = append(f.recent, rms)
	if len(f.recent) > floorWindow {
		f.recent = f.recent[1:]
	}
	floor := lowPercentile(f.recent)

	if rms > floor*stepRatio {
		f.elevated++
	} else {
		f.elevated = 0
	}
	if f.elevated >= staleAfter {
		f.recent = []float64{rms}
		f.elevated = 0
		return rms
	}
	return floor
}

// crestDB is the peak-to-RMS ratio, in dB. It is scale-free, which is the
// point: it says what kind of waveform this is regardless of how loud it is,
// and so it catches the case where the level is right but the source is wrong.
func crestDB(peak, rms float64) string {
	if peak <= 0 || rms <= 0 {
		return "  n/a"
	}
	return fmt.Sprintf("%4.1f", 20*math.Log10(peak/rms))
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
//
// The order of these cases is deliberate. Clipping comes first because it
// destroys the samples outright. The crest-factor check comes next, ahead of
// every level check, because if the audio is not noise then no statement about
// the noise floor means anything -- reporting a tone's level as a well-set
// floor is the one wrong answer this tool must not give.
//
// Everything is judged on PEAK, not on the noise floor. The floor is reported
// because it is interesting, but it is not a target: see the note above on why
// the audio gain cannot change signal-to-noise. Judging on peak also keeps the
// advice honest about the only two things the knob can actually break, which
// are clipping at the top and lost resolution at the bottom.
func verdict(peak, floor, rms float64) string {
	pd, fd := -99.0, -99.0
	if peak > 0 {
		pd = 20 * math.Log10(peak/32768)
	}
	if floor > 0 {
		fd = 20 * math.Log10(floor/32768)
	}
	crest := 0.0
	if peak > 0 && rms > 0 {
		crest = 20 * math.Log10(peak/rms)
	}
	switch {
	case peak <= 0:
		return "digital silence — wrong device, or the OS is denying microphone access"
	case pd > -1:
		return "CLIPPING — the one setting that actually costs frames"
	case pd > -6:
		return "close to clipping — a few dB down for safety"
	case crest < 6:
		return "a tone, not hiss — open the squelch; this level means nothing yet"
	case pd-fd > 20:
		return fmt.Sprintf("signal %.0f dB over the floor", pd-fd)
	case pd > -55:
		return "good — leave it here"
	case pd > -70:
		return "quiet, and still decoding, but nearly out of room"
	default:
		return "too quiet — turn the radio up, or check it is connected"
	}
}
