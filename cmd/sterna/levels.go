package main

import (
	"context"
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

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/hum"
	"github.com/joltcan/sterna/phy/ofdm"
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
//     job of the squelch -- so it is a usable stand-in when nobody is
//     talking, but only a stand-in: where a signal lands against it is set
//     by how hard the far station drives its transmitter, and it has been
//     measured both above the hiss and well below it (see hissTarget).
//   - With a station transmitting, the reading is the signal. FM capture
//     quiets the hiss, so this is what to set against the clipping point.
//
// Aim a received signal's PEAK at about -15 dBFS, and until one has been
// heard, idle hiss's at about -25 (hissTarget says why the two differ); the
// gauge centres on whichever it is showing. But do not work at it: the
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
// on-air recording that had decoded when this was written peaked at -13 to
// -15 dBFS.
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
	fs := newFlagSet("levels")
	backend := fs.String("audio", "", "audio backend (default: this platform's native one)")
	in := fs.String("in", "", levelsInHelp())
	every := fs.Duration("interval", 250*time.Millisecond, "how often to print a reading")
	plain := fs.Bool("plain", false, "one line per reading instead of a redrawn meter, for logging")
	detail := fs.Bool("detail", false,
		"show the converter peak, the noise floor and the crest factor as well, and "+
			"report hum (a mains or a generator's comb) every 10 s while it is heard. Useful when something is "+
			"wrong and the verdict alone does not explain it")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	// The same conditioning the demodulator applies, so the meter reports what
	// the modem sees rather than what the converter received. Without this the
	// two disagreed by 33 dB on a handheld: -21 dBFS at the converter, -54 in
	// the band, the difference being sub-audible rumble that no carrier of
	// ours occupies. The meter called that healthy and it was not, and the
	// link failed for an afternoon underneath a reassuring number.
	band := ofdm.NewReceiveFilter(ofdm.AnyRadio)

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

	fmt.Fprintf(os.Stderr, "%s — turn the radio's volume until the marker is centred. "+
		"The number is what the modem hears, in dBFS. -detail adds the converter "+
		"peak, floor and crest factor. The centre is where hiss belongs until a "+
		"signal is heard, then where the signal belongs. With the squelch closed "+
		"there is nothing to measure between transmissions: key the far station "+
		"and centre its signal instead. Ctrl-C to stop.\n", dev)

	tick := time.NewTicker(*every)
	defer tick.Stop()

	// Everything below is accumulated between ticks and reset after each
	// print, so a reading describes its own interval rather than all of
	// history — which is the whole point when someone is turning a knob.
	var peak, sumSq float64
	var bandPeak, bandSumSq float64
	var n int
	// The last couple of seconds of in-band peaks, so a knob mid-turn reads
	// as a spread on the gauge instead of a number that will not settle. Held
	// as wall time so a faster -interval does not shrink what it remembers.
	var recent []float64
	spanIntervals := max(1, int(gaugeSpanTime / *every))
	// The signal marker is live. While something is arriving it shows THIS
	// interval's peak, so it follows the volume knob in both directions at
	// the tick rate; when the burst ends, the last reading stays on the
	// gauge for a few seconds so it can be read, then the meter returns to
	// hiss. This replaces a loudest-in-the-last-minute figure, which sat on
	// a stale maximum for up to sixty seconds after the knob moved — found
	// by the first operator to calibrate against it, which is the only
	// benchmark a meter has.
	var sig signalTracker
	// A rolling floor over recent intervals, so the quietest moments stand
	// out from a channel that is busy part of the time -- and so that a knob
	// turned mid-session does not leave the meter comparing against a radio
	// that no longer exists. Windows derived from wall time so the -interval
	// flag changes resolution, not memory.
	floors := floorTracker{
		window:     max(2, int(floorTime / *every)),
		staleAfter: max(2, int(floorStaleTime / *every)),
	}

	// perInterval is how many samples make one reading's worth of audio.
	perInterval := max(1, int(float64(audio.SampleRate)*every.Seconds()))

	// Mains hum is diagnosis, not a knob: one line at the end of the audio,
	// and with -detail a line every humEvery of audio while it lasts, judged
	// on the last humSpan, so an operator unplugging chargers one at a time
	// sees the line change and then go.
	mains := hum.New()
	humSamples, humShown := 0, false
	humSummary := func() {
		if rep, ok := mains.Report(0); ok {
			if !*plain {
				fmt.Println() // below the last reading, not over it
			}
			fmt.Println(rep)
		}
	}
	humLive := func() {
		var l string
		if rep, ok := mains.Report(mains.Since(humSpan)); ok {
			l = rep.String()
		} else if humShown {
			l = fmt.Sprintf("hum: none in the last %s", humSpan)
		}
		humShown = l != "" && !strings.HasPrefix(l, "hum: none")
		if l == "" {
			return
		}
		if !*plain {
			fmt.Print("\r\033[K")
		}
		fmt.Println(l)
	}

	// emit prints one reading and resets the interval. Shared by the wall
	// clock and the audio-time trigger so the two cannot drift apart.
	emit := func() {
		bandRMS := math.Sqrt(bandSumSq / float64(n))
		floor := floors.observe(bandRMS)

		recent = append(recent, bandPeak)
		if len(recent) > spanIntervals {
			recent = recent[1:]
		}
		heardPeak := sig.observe(bandPeak, floor, time.Now())
		spanLo, spanHi := recent[0], recent[0]
		for _, v := range recent {
			spanLo, spanHi = math.Min(spanLo, v), math.Max(spanHi, v)
		}

		// One number, one picture, one instruction. Everything else is
		// diagnosis and lives behind -detail: an operator turning a knob
		// needs to know where they are and which way to go, and a line
		// with five figures on it makes them hunt for that. The figures
		// that were there — converter peak, floor, crest — matter when
		// something is wrong, and the verdict says so in words when it is.
		// Point the gauge at whichever thing is being set. With a signal
		// heard, the marker is that signal and the centre is where a
		// signal belongs; with only hiss, the marker is the hiss and the
		// centre is hissTarget.
		mark, ideal := smoothed(recent), hissTarget
		if heardPeak > 0 {
			mark, ideal = heardPeak, gaugeIdeal
		}
		g := gauge(dbfsOf(mark), ideal)

		line := fmt.Sprintf("%s dBFS  %s | %s", meterDB(mark), g,
			verdict(peak, bandPeak, floor, bandRMS, heardPeak))
		if *detail {
			line = fmt.Sprintf("%s dBFS  peak %s  floor %s  crest %s  %s | %s",
				meterDB(mark), meterDB(peak), meterDB(floor),
				crestDB(bandPeak, bandRMS), g,
				verdict(peak, bandPeak, floor, bandRMS, heardPeak))
		}
		if *plain {
			fmt.Println(line)
		} else {
			fmt.Printf("\r\033[K%s", line)
		}
		peak, sumSq, bandPeak, bandSumSq, n = 0, 0, 0, 0, 0
	}

	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr)
			humSummary()
			return nil
		case chunk, ok := <-stream:
			if !ok {
				// Flush whatever the last partial interval holds before
				// leaving, or a recording shorter than one interval reports
				// nothing at all -- which is what it used to do. A capture is
				// the only evidence a hardware fault leaves behind, and the
				// tool that reads levels could not read one.
				if n > 0 {
					emit()
				}
				humSummary()
				fmt.Fprintln(os.Stderr, "\naudio device closed")
				return nil
			}
			for _, s := range chunk {
				v := math.Abs(float64(s))
				if v > peak {
					peak = v
				}
				sumSq += v * v
				// The in-band figure, filtered exactly as the receiver
				// filters. Judged on separately below, because the two
				// answer different questions: the converter's level says
				// whether samples are being destroyed, and this one says
				// whether there is anything in them worth decoding.
				b := math.Abs(band.Step(float64(s)))
				if b > bandPeak {
					bandPeak = b
				}
				bandSumSq += b * b
				n++
				mains.Add(s)
			}
			if humSamples += len(chunk); *detail && humSamples >= int(humEvery.Seconds()*audio.SampleRate) {
				humSamples = 0
				humLive()
			}
			// Tick on AUDIO time, not only on the wall clock. Live they are
			// the same thing and nothing changes; reading a file they are not,
			// and a file streams through faster than any wall tick, so every
			// reading was lost and the device simply closed. One reading per
			// interval of audio is what a recording deserves.
			if n >= perInterval {
				emit()
			}
		case <-tick.C:
			if n == 0 {
				continue
			}
			emit()
		}
	}
}

// levelsInHelp is the -in help, which says what leaving -in off means with
// this binary's default backend.
func levelsInHelp() string {
	return "capture device; left off, " + levelsCaptureDefault(audio.DefaultBackend())
}

// levelsCaptureDefault says which device an unnamed -in captures from. It
// differs by backend, and the help once said "the one that looks like a
// radio" on every platform, which on Windows is false: winmm takes the
// system default, and with a radio attached that is usually not the radio. A
// meter reading the wrong device has the operator turning a knob it cannot
// see. The backend is named, so the sentence stays true for an operator who
// chooses another with -audio.
func levelsCaptureDefault(backend string) string {
	switch backend {
	case "alsa":
		return "alsa takes the only card that looks like a radio interface, refuses to guess " +
			"between two, and with none takes the first card that can do 48 kHz 16-bit"
	case "coreaudio":
		return "coreaudio takes the only device that looks like a radio interface, refuses to " +
			"guess between two, and with none takes this Mac's default input"
	case "winmm":
		return "winmm takes Windows' default recording device, which with a radio attached is " +
			"usually not the radio; name it"
	case "sox":
		return "sox takes this machine's default input"
	default:
		return backend + " takes its own default"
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
	// window and staleAfter override floorWindow and staleAfter when set,
	// so the caller can derive them from wall time and the -interval flag.
	// Zero values keep the historical defaults, which is what the tests and
	// any other caller get.
	window     int
	staleAfter int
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
	w, stale := f.window, f.staleAfter
	if w <= 0 {
		w = floorWindow
	}
	if stale <= 0 {
		stale = staleAfter
	}
	f.recent = append(f.recent, rms)
	if len(f.recent) > w {
		f.recent = f.recent[1:]
	}
	floor := lowPercentile(f.recent)

	if rms > floor*stepRatio {
		f.elevated++
	} else {
		f.elevated = 0
	}
	if f.elevated >= stale {
		f.recent = []float64{rms}
		f.elevated = 0
		return rms
	}
	return floor
}

// crestDB is the peak-to-RMS ratio, in dB. It is scale-free, which is the
// point: it says what kind of waveform this is regardless of how loud it is,
// and so it catches the case where the level is right but the source is wrong.
// smoothed is the median of the last few readings, so the marker settles
// rather than twitching. The reading itself is honest to its own interval;
// what is smoothed is only where the marker is drawn, because a display that
// jumps while a knob is being turned is harder to aim than one that lags
// slightly.
func smoothed(recent []float64) float64 {
	if len(recent) == 0 {
		return 0
	}
	sorted := append([]float64(nil), recent...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/2]
}

// signalTracker decides what the signal marker shows, and its contract is
// what makes the meter usable while a knob is being turned: while a signal is
// present, the reading is the CURRENT interval's peak — following the knob in
// both directions at the tick rate — and when the signal stops, the last
// reading is held just long enough to be read before the meter returns to
// hiss.
//
// Its predecessor reported the loudest peak of the last sixty seconds, which
// meant a knob turned down read as its old maximum for up to a minute. That
// is the opposite of what a level meter is for.
type signalTracker struct {
	val float64   // the last qualifying in-band peak
	at  time.Time // when it qualified
}

// observe folds in one interval and returns the signal level the gauge should
// mark, or zero when there is no signal to mark and the meter should show
// hiss.
func (t *signalTracker) observe(bandPeak, floor float64, now time.Time) float64 {
	// Both tests have to pass. The ratio alone is not enough: with the radio's
	// squelch closed the floor collapses toward digital silence, and then
	// "16 dB above the floor" is a bar that ordinary converter noise clears
	// several times a second. Each crossing flipped the gauge onto its other
	// scale — the centre means -15 dBFS for a signal and hissTarget for hiss —
	// so the whole scale shifted by gaugeIdeal - hissTarget (10 dB now, 16
	// while the hiss centre was -31) and back while nothing had changed in the
	// room. An absolute bar fixes it. It was set at -45 against a real signal
	// at -21 dBFS, alder's frames at cedar on 2026-08-18, which left 24 dB of
	// room under it. Another path leaves far less: on 2026-09-28 this meter
	// read alder's frames at birch at -40.3 to -43.0, 2.0 to 4.7 dB clear of
	// the bar, under hiss at -19.9 to -20.7. Turning birch down to centre that
	// hiss on hissTarget moves those frames toward the bar, and a frame under
	// it is no signal to this meter: the gauge goes on showing hiss while the
	// far station keys. Where real signals land against the bar on both
	// stations is still to be measured.
	if floor > 0 && bandPeak > 0 &&
		dbfsOf(bandPeak) > signalFloorDBFS &&
		dbfsOf(bandPeak)-dbfsOf(floor) > signalOverHiss {
		t.val, t.at = bandPeak, now
		return bandPeak
	}
	if t.val > 0 && now.Sub(t.at) <= signalHold {
		return t.val
	}
	return 0
}

// signalHold is how long the last burst's reading stays on the gauge after
// the burst ends: long enough to read, short enough that the meter is back on
// hiss before the next transmission matters.
const signalHold = 3 * time.Second

// humEvery is how often -detail reports hum, in audio time, and humSpan
// the stretch each report judges.
const (
	humEvery = 10 * time.Second
	humSpan  = time.Minute
)

// gaugeSpanTime is how much history the gauge's spread remembers, in wall
// time — a knob being turned shows as a spread, and one that has stopped
// settles within a couple of seconds regardless of the tick rate.
const gaugeSpanTime = 2 * time.Second

// floorTime and floorStaleTime are the floor tracker's memory and its
// rebaseline patience, in wall time. They used to be interval counts, which
// silently changed meaning with the -interval flag.
const (
	floorTime      = 30 * time.Second
	floorStaleTime = 5 * time.Second
)

// signalOverHiss is how far above the floor a peak must sit to be a signal
// rather than the hiss's own variation. Hiss peaks about 10-13 dB above its
// own RMS, so anything beyond that is something else arriving.
//
// It is a detection threshold, measured from an RMS floor, and it says
// nothing about where a signal's peak lands against the hiss's peak.
// hissTarget borrowed it for that once and centred hiss 6 dB under where the
// meter was designed to put it.
const signalOverHiss = 16.0

// signalFloorDBFS is the absolute level below which nothing counts as a
// signal, however far above the noise floor it sits. See signalTracker.observe.
const signalFloorDBFS = -45.0

// dbfsOf is the plain number, for callers that do their own formatting.
func dbfsOf(v float64) float64 {
	if v <= 0 {
		return -99
	}
	return 20 * math.Log10(v/32768)
}

func crestDB(peak, rms float64) string {
	if peak <= 0 || rms <= 0 {
		return "  n/a"
	}
	return fmt.Sprintf("%4.1f", 20*math.Log10(peak/rms))
}

// gauge is a line with the ideal level in the middle and the two ways of
// being wrong at its ends.
//
// Earlier versions ran 0 to full scale with nothing marked, which was the
// wrong shape twice over. It implied a target to hit when the acceptable range
// is 49 dB wide, and it spent most of its width on levels nobody will ever
// see, so on a handheld whose volume control crosses everything in a
// millimetre of travel the marker appeared to teleport from "quiet" to "good"
// with nothing in between.
//
// So the line spans only the decision. Dead centre is the level to aim for:
// -15 dBFS for a signal, and hissTarget for hiss until a signal has been
// heard. The left end is where the signal gets too quiet to decode and the
// right end is where the converter starts clipping. Both ends are failures and
// the middle is right, which is what a centred display should mean.
//
// The two halves are not the same number of dB per cell — on a signal's
// scale there is 40 dB of room below the ideal and 9 above it, on hiss's 30
// and 19 — and that is deliberate. The scale shows how much margin remains in
// each direction, not how many decibels have been travelled, because margin
// is the thing being set.
func gauge(now, ideal float64) string {
	// Odd, so there is a true centre. Kept narrow on purpose: the whole line
	// is the level, this gauge and a verdict, and it has to fit an 80-column
	// terminal without wrapping — a meter that line-breaks four times a second
	// is unreadable, which is what 41 cells plus a sentence produced.
	const cells = 25
	half := (cells - 1) / 2

	at := func(db float64) int {
		var i int
		switch {
		case db <= ideal:
			i = int(math.Round((db - gaugeWorksFrom) / (ideal - gaugeWorksFrom) * float64(half)))
		default:
			i = half + int(math.Round((db-ideal)/(gaugeWorksTo-ideal)*float64(half)))
		}
		return min(max(i, 0), cells-1)
	}

	out := make([]rune, cells)
	for i := range out {
		out[i] = '-'
	}
	// A band, not a point. The acceptable range is 49 dB wide and the middle
	// is not a target to balance on, so the cells within gaugeBandDB of the
	// ideal are drawn as the zone they are. Without this a volume control that
	// crosses ten decibels in a millimetre of travel looks like it is failing
	// to hit something, when in fact anywhere in here is right.
	//
	// Symmetric in cells rather than in decibels, deliberately. The two halves
	// of this line are not the same scale — on a signal's scale there is 40 dB
	// of room below the ideal and 9 above it — so a band drawn at a fixed
	// number of decibels comes out three cells wide on one side and thirteen
	// on the other, which reads as a mistake rather than as the asymmetry it
	// is.
	for i := max(half-gaugeBandCells, 0); i <= min(half+gaugeBandCells, cells-1); i++ {
		out[i] = '='
	}
	out[half] = '|' // the ideal itself, visible even when the marker is elsewhere
	out[at(now)] = '#'
	return "quiet [" + string(out) + "] clip"
}

const (
	// The measured window, and the only numbers here that were not chosen:
	// replaying a real on-air recording decoded every frame from -1 down to
	// -63 dBFS peak, lost one at 0 where the samples clip, three at -72 and
	// everything by -78. The ends sit inside that with margin.
	gaugeWorksFrom = -55.0
	gaugeWorksTo   = -6.0
	// gaugeBandCells is how wide the "this is right" zone is drawn, either
	// side of centre: four of the twelve cells, a third of the room each way.
	// On a signal's scale that draws -30 to -11.625 dBFS, on hiss's -36.25 to
	// -17.875, both well inside the -1 to -63 the replay decoded cleanly —
	// wide enough that an operator stops chasing a single cell, narrow enough
	// to still mean something.
	gaugeBandCells = 4
	// gaugeIdeal is where a received *signal* should land: comfortably clear
	// of the converter and far above where resolution starts to matter.
	gaugeIdeal = -15.0
	// hissTarget is where the gauge centres idle hiss until a signal has been
	// heard: ten decibels under gaugeIdeal, where the meter was designed to
	// put it ("hiss at -25, a signal at -15", a40d0e6). It was designed on a
	// radio where a signal arrived above the hiss it replaced, and an
	// operator there who had set the hiss on the signal's own target saw
	// signals peak at -0.7 dBFS.
	//
	// That offset was chosen on one radio; it is not a property of FM. Where a
	// signal lands against the hiss is set by how hard the far station drives
	// its transmitter, and the volume knob here scales both together, so no
	// setting of it changes the gap. Read by this meter, the 2026-09-28
	// captures in debug/ have it the other way round: at alder
	// (carrier-sense-frames-at-hiss-level) the hiss read -26.1 to -26.4 dBFS
	// and birch's frames -28.1 to -30.5; at birch (the two
	// ofdm-first-keyup-over-hiss captures) the hiss read -19.9 to -20.7 and
	// alder's ID and CONNECT -40.3 to -43.0. So centring the hiss is where to
	// start, not where to stop: the verdict for hiss sends the operator on to
	// a signal, and the signal's own reading is the one that decides.
	//
	// From a40d0e6 until 2026-11-05 this read gaugeIdeal - signalOverHiss,
	// which is -31, though the commit that wrote it, its own comment and the
	// test covering it all aimed hiss at -25. signalOverHiss is a detection
	// threshold against an RMS floor, not where a signal lands against the
	// hiss. An operator who centred hiss on -31 left every signal 6 dB lower
	// than the designed centre would have.
	//
	// The centre of the line moves to whichever of the two the meter is
	// currently looking at, so that "centre the marker" is literally the
	// instruction in both cases rather than something to adjust by hand. An
	// operator reading -25 against a line centred on -15 has to know the
	// offset and apply it, which is exactly the arithmetic this display exists
	// to remove — and they asked why -25 was not in the middle, which is how
	// it was found.
	hissTarget = -25.0
)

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
func verdict(raw, peak, floor, rms, heardPeak float64) string {
	pd, fd, rawd := -99.0, -99.0, -99.0
	if peak > 0 {
		pd = 20 * math.Log10(peak/32768)
	}
	if raw > 0 {
		rawd = 20 * math.Log10(raw/32768)
	}
	if floor > 0 {
		fd = 20 * math.Log10(floor/32768)
	}
	crest := 0.0
	if peak > 0 && rms > 0 {
		crest = 20 * math.Log10(peak/rms)
	}
	hd := -99.0
	if heardPeak > 0 {
		hd = 20 * math.Log10(heardPeak/32768)
	}
	switch {
	case raw <= 0:
		return "silence — wrong device?"
	case rawd > -1:
		return "CLIPPING — turn down"
	case rawd > -6:
		// Judged on the converter, not the band, and ahead of the rumble note:
		// clipping happens at the converter before any filtering, so an
		// in-band figure cannot see it, and destroyed samples outrank an
		// explanation of where the level went. A reading of peak -6.7 with
		// in-band -8.1 was called "good" until this used the right one of the
		// two.
		return "near clipping — back off"
	case rawd-pd > 12:
		return fmt.Sprintf("rumble below band %.0f dB", rawd-pd)
	case peak <= 0:
		return "nothing in the band"
	case crest < 6:
		return "a tone — open the squelch"
	case pd-fd > 20:
		return fmt.Sprintf("signal %.0f dB over floor", pd-fd)
	case hd > -90:
		// A signal is arriving now, or ended moments ago and is still held on
		// the gauge. Either way it is the level that has to clear the
		// converter, so it is the level to judge.
		switch {
		case hd > -6:
			return fmt.Sprintf("%.0f dBFS — turn down %.0f dB", hd, hd-gaugeIdeal)
		case hd < -45:
			return fmt.Sprintf("%.0f dBFS — turn up %.0f dB", hd, gaugeIdeal-hd)
		default:
			return fmt.Sprintf("good — %.0f dBFS", hd)
		}
	case pd > -55:
		// Hiss is the stand-in, not the thing being set, so approving it
		// outright would let the operator stop early. This used to say a
		// signal "lands higher", and on both stations of 2026-09-28 it
		// landed lower (see hissTarget); either way, the next step is a
		// signal to centre.
		return "hiss — key the far station"
	case pd > -70:
		return "quiet — squelch closed?"
	default:
		return "too quiet — squelch?"
	}
}
