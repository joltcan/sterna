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
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// cmdLevels is a receive level meter, and it exists because setting audio
// levels on a radio is a knob-turning job and every other tool here reports
// too slowly to turn a knob against.
//
// It reads a channel that is in one of three states, and it tells them apart,
// because on an FM receiver they do not line up by loudness:
//
//   - Idle, the reading is the receiver's own hiss with the squelch open. On
//     FM that is loud by design -- muting it is the entire job of the squelch
//     -- so it is a usable stand-in when nobody is talking, but only a
//     stand-in: where a signal lands against it is set by how hard the far
//     station drives its transmitter, and it has been measured both above the
//     hiss and well below it (see hissTarget).
//   - With a far carrier and nothing on it, FM capture quiets the hiss and
//     nothing replaces it. That is not a level to set anything by. The meter
//     names it and keeps its floor on the hiss, because a floor that follows
//     the receiver down makes the returning hiss the loudest thing heard and
//     reports it as the signal (see idleChannel).
//   - With a frame on that carrier, the reading is the signal, and this is
//     what to set against the clipping point. It need not be louder than the
//     hiss it replaced, so a frame is told from hiss by its shape as well as
//     by its level (see idleChannel.observe).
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
	// Refused by name, before anything is opened. Zero used to end in a
	// panic, newMeter dividing by it, which is no way to be told about a
	// mistyped flag.
	if *every <= 0 {
		return fmt.Errorf("-interval %s: the time between readings must be a positive duration", *every)
	}

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The chunk is asked for by name although it is the default, so the
	// backend hands audio over in the pieces the meter measures. The meter
	// does not rely on getting them: it cuts the stream to this length
	// itself (see levelsChunk).
	dev, err := audio.Open(audio.Config{Backend: *backend, Capture: *in, ChunkSamples: levelsChunk, Logger: quiet})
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

	m := newMeter(*every)
	tick, stopTick := levelsTick(*backend, *every)
	defer stopTick()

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

	// show prints one reading. Shared by the wall clock and the audio-time
	// trigger so the two cannot drift apart.
	show := func(rd reading) {
		if *plain {
			fmt.Println(rd.line(*detail))
		} else {
			fmt.Printf("\r\033[K%s", rd.line(*detail))
		}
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
				if rd, ok := m.end(); ok {
					show(rd)
				}
				humSummary()
				fmt.Fprintln(os.Stderr, "\naudio device closed")
				return nil
			}
			for _, s := range chunk {
				mains.Add(s)
			}
			// Readings cut on AUDIO time come back from add. Live that and
			// the wall clock are the same thing; reading a file they are not,
			// and a file streams through faster than any wall tick, so before
			// the meter counted audio every reading was lost and the device
			// simply closed. One reading per interval of audio is what a
			// recording deserves. The hum line, due on audio time as well,
			// goes ahead of the reading its chunk closed, as it always has.
			closed := m.add(chunk)
			if humSamples += len(chunk); *detail && humSamples >= int(humEvery.Seconds()*audio.SampleRate) {
				humSamples = 0
				humLive()
			}
			for _, rd := range closed {
				show(rd)
			}
		case <-tick:
			if rd, ok := m.cut(); ok {
				show(rd)
			}
		}
	}
}

// levelsTick is the wall clock a live meter prints on as well as on audio
// time, so that a card delivering late still moves the display; stop releases
// it. For a recording it is nil, which a select never takes.
//
// A recording is cut on audio time alone. It used to share the ticker, and a
// tick that landed while a long file streamed through split a reading in two:
// read six times over, one 238 s recording gave 794 readings three times and
// 795 three times, and every boundary after the split moved with it. A file
// has to read the same way twice, or a line number in one run means nothing
// in the next.
func levelsTick(backend string, every time.Duration) (tick <-chan time.Time, stop func()) {
	if strings.EqualFold(backend, "wav") {
		return nil, func() {}
	}
	t := time.NewTicker(every)
	return t.C, t.Stop
}

// levelsChunk is the piece of audio the meter measures at a time: a tenth of
// a second, the granularity carrier sense reads the channel at. Two things
// hang on the length. The click-free peak (radio.HeldPeak) was measured on
// chunks this long, and the channel's patience is counted in them, so that
// five seconds is five seconds at any -interval. The meter therefore cuts the
// stream to this length itself rather than trusting the backend to deliver
// it: ALSA settles for a smaller period where a driver will not grant the one
// asked for.
const levelsChunk = audio.SampleRate / 10

// clipLine and hotLine are the converter levels the two clipping verdicts
// count samples over, as int16 magnitudes: -1 and -6 dBFS.
var (
	clipLine = 32768 * math.Pow(10, -1.0/20)
	hotLine  = 32768 * math.Pow(10, -6.0/20)
)

// meter is the level meter without its device, its clock and its terminal:
// audio in, readings out. cmdLevels owns the rest, and the tests drive this.
type meter struct {
	// The same conditioning the demodulator applies, so the meter reports what
	// the modem sees rather than what the converter received. Without this the
	// two disagreed by 33 dB on a handheld: -21 dBFS at the converter, -54 in
	// the band, the difference being sub-audible rumble that no carrier of
	// ours occupies. The meter called that healthy and it was not, and the
	// link failed for an afternoon underneath a reassuring number.
	band *ofdm.ReceiveFilter
	// The band the default profile leaves empty, which is what tells a frame
	// from hiss; see idleChannel.
	noise *radio.NoiseBand
	ch    idleChannel
	// The signal marker is live. While something is arriving it shows THIS
	// interval's peak, so it follows the volume knob in both directions at
	// the tick rate; when the burst ends, the last reading stays on the
	// gauge for a few seconds so it can be read, then the meter returns to
	// hiss. This replaces a loudest-in-the-last-minute figure, which sat on
	// a stale maximum for up to sixty seconds after the knob moved — found
	// by the first operator to calibrate against it, which is the only
	// benchmark a meter has.
	sig signalTracker
	// rd is the reading being filled. Everything in it is accumulated since
	// the last one closed, so a reading describes its own interval rather
	// than all of history — which is the whole point when someone is turning
	// a knob.
	rd reading
	// The last couple of seconds of in-band peaks, so a knob mid-turn reads
	// as a spread on the gauge instead of a number that will not settle. Held
	// as wall time so a faster -interval does not shrink what it remembers.
	recent        []float64
	spanIntervals int
	// perInterval is how many samples make one reading's worth of audio.
	perInterval int
	// taken counts the samples measured so far, and is the meter's clock:
	// see audioTime.
	taken int64
	// rumbleBefore is whether the reading before this one showed rumble; see
	// close.
	rumbleBefore bool
	pending      []int16   // audio not yet a whole chunk
	mag          []float64 // one chunk's in-band magnitudes, reused
}

func newMeter(every time.Duration) *meter {
	return &meter{
		band:          ofdm.NewReceiveFilter(ofdm.AnyRadio),
		noise:         radio.NoiseBandOf(ofdm.AnyRadio, audio.SampleRate),
		spanIntervals: max(1, int(gaugeSpanTime/every)),
		perInterval:   max(1, int(float64(audio.SampleRate)*every.Seconds())),
		mag:           make([]float64, 0, levelsChunk),
	}
}

// add takes captured audio in whatever pieces the backend delivers, measures
// it a chunk at a time, and returns the readings that closed on audio time:
// one each time a chunk brings the open reading to an interval's worth.
func (m *meter) add(samples []int16) []reading {
	var closed []reading
	m.pending = append(m.pending, samples...)
	at := 0
	for ; len(m.pending)-at >= levelsChunk; at += levelsChunk {
		m.measure(m.pending[at : at+levelsChunk])
		if m.rd.n >= m.perInterval {
			closed = append(closed, m.close())
		}
	}
	m.pending = append(m.pending[:0], m.pending[at:]...)
	return closed
}

// cut closes the open reading where it stands, for the wall clock of a live
// meter; false when there is nothing in it.
func (m *meter) cut() (reading, bool) {
	if m.rd.n == 0 {
		return reading{}, false
	}
	return m.close(), true
}

// end closes the last reading; false when there is none open.
//
// Audio left over short of a whole chunk is not measured as one. The
// click-free peak and the channel's rules were measured on tenths of a
// second, and a few samples are not a tenth of a second to either: hiss that
// ran 54 samples past its last reading closed on a reading of its own that
// said "a tone — open the squelch", and one sample past a chunk turned an
// open reading of hiss into "hiss down N dB — carrier?". So the reading that
// is open takes from the tail what is true of any sample — the count, the
// converter's peak and the two clipping counts — and nothing else, and with
// no reading open the tail is dropped. Audio that never reached one chunk is
// measured as it is, since it is all there is.
func (m *meter) end() (reading, bool) {
	tail := m.pending
	m.pending = m.pending[:0]
	if len(tail) > 0 && m.taken == 0 {
		m.measure(tail)
		tail = nil
	}
	rd, ok := m.cut()
	if !ok {
		return reading{}, false
	}
	for _, s := range tail {
		v := math.Abs(float64(s))
		rd.raw = math.Max(rd.raw, v)
		if v > clipLine {
			rd.clipped++
		}
		if v > hotLine {
			rd.hot++
		}
	}
	rd.n += len(tail)
	return rd, true
}

// measure folds one chunk into the open reading.
func (m *meter) measure(chunk []int16) {
	m.mag = m.mag[:0]
	var raw, plain, sumSq float64
	clipped, hot := 0, 0
	for _, s := range chunk {
		v := math.Abs(float64(s))
		raw = math.Max(raw, v)
		if v > clipLine {
			clipped++
		}
		if v > hotLine {
			hot++
		}
		// The in-band figure, filtered exactly as the receiver filters.
		// Judged on separately below, because the two answer different
		// questions: the converter's level says whether samples are being
		// destroyed, and this one says whether there is anything in them
		// worth decoding.
		b := math.Abs(m.band.Step(float64(s)))
		m.mag = append(m.mag, b)
		plain = math.Max(plain, b)
		sumSq += b * b
	}
	// After the sums: HeldPeak zeroes the clicks it sets aside, and the RMS
	// is of the chunk as it arrived.
	held := radio.HeldPeak(m.mag)
	ms := sumSq / float64(len(chunk))
	// Power is against a full scale of 1 and the band against 32768. A chunk
	// with nothing at all in the noise band has no shape to compare; observe
	// does not take an infinite one for a frame's.
	shape := math.Inf(1)
	if nb := m.noise.Power(chunk) * 32768 * 32768; nb > 0 {
		shape = ms / nb
	}
	kind, sigPeak := m.ch.observe(math.Sqrt(ms), held, plain, shape)

	rd := &m.rd
	rd.n += len(chunk)
	rd.raw = math.Max(rd.raw, raw)
	rd.clipped, rd.hot = rd.clipped+clipped, rd.hot+hot
	rd.plain, rd.held = math.Max(rd.plain, plain), math.Max(rd.held, held)
	rd.sumSq += sumSq
	rd.signal = math.Max(rd.signal, sigPeak)
	rd.last, rd.lastRMS = kind, math.Sqrt(ms)
	// Rumble is judged where the channel is itself and nothing was set aside
	// as a click: see rumbleOver.
	if (kind == chunkIdle || kind == chunkSignal) && held == plain {
		rd.elRaw, rd.elHeld = math.Max(rd.elRaw, raw), math.Max(rd.elHeld, held)
	}
	m.taken += int64(len(chunk))
}

// close ends the open reading, fills in what is only known at its end, and
// starts the next.
func (m *meter) close() reading {
	rd := m.rd
	m.rd = reading{}
	if rd.n > 0 {
		rd.rms = math.Sqrt(rd.sumSq / float64(rd.n))
	}
	rd.floor = m.ch.floor

	m.recent = append(m.recent, rd.held)
	if len(m.recent) > m.spanIntervals {
		m.recent = m.recent[1:]
	}
	rd.heard = m.sig.observe(rd.signal, audioTime(m.taken))

	// Point the gauge at whichever thing is being set. With a signal
	// heard, the marker is that signal and the centre is where a
	// signal belongs; with only hiss, the marker is the hiss and the
	// centre is hissTarget.
	rd.mark, rd.ideal = smoothed(m.recent), hissTarget
	if rd.heard > 0 {
		rd.mark, rd.ideal = rd.heard, gaugeIdeal
	}

	// Said from the second reading running that shows it: see rumbleOver.
	// Both peaks have to be there to be compared. Digital silence that has
	// lasted floorStaleTime is the idle channel, and its chunks leave a
	// converter peak of zero over a band peak that is the receive filter
	// dying away: not zero, but too small to survive the division in dbfsOf.
	// A reading of such chunks and a pop said "rumble below band +Inf dB".
	rumble := rd.elRaw > 0 && rd.elHeld > 0 && dbfsOf(rd.elRaw)-dbfsOf(rd.elHeld) > rumbleOver
	rd.rumble = rumble && m.rumbleBefore
	m.rumbleBefore = rumble
	return rd
}

// audioTime is the meter's clock: how much audio it has measured, as a time.
// The signal hold runs on it, live and from a file alike. On the wall clock a
// file's three seconds never passed — it streams through in milliseconds — so
// a recording held its first signal to the end, and every "good" after it
// described a burst long gone.
//
// Whole seconds and the remainder are converted apart: a sample count times a
// second's nanoseconds overflows after 53 hours of audio, and a meter can be
// left running that long.
func audioTime(samples int64) time.Time {
	return time.Time{}.
		Add(time.Duration(samples/audio.SampleRate) * time.Second).
		Add(time.Duration(samples%audio.SampleRate) * time.Second / audio.SampleRate)
}

// reading is one line of the meter: what was measured since the last one.
type reading struct {
	// Accumulated chunk by chunk.
	n            int     // samples
	raw          float64 // largest sample at the converter
	clipped, hot int     // samples over clipLine and over hotLine
	plain, held  float64 // in-band peak: every sample, and outside clicks
	sumSq        float64 // in-band
	signal       float64 // loudest signal chunk's click-free peak, or zero
	last         chunkKind
	lastRMS      float64 // in-band RMS of the last chunk
	// The converter and in-band peaks over the chunks rumble is judged on.
	elRaw, elHeld float64

	// Filled in when the reading closes.
	rms, floor  float64 // in-band RMS of the reading; the idle channel's
	heard       float64 // the signal to judge: arriving now, or held
	rumble      bool
	mark, ideal float64 // where the gauge's marker goes, and what its centre means
}

// line renders a reading.
//
// One number, one picture, one instruction. Everything else is diagnosis and
// lives behind -detail: an operator turning a knob needs to know where they
// are and which way to go, and a line with five figures on it makes them hunt
// for that. The figures that were there — converter peak, floor, crest —
// matter when something is wrong, and the verdict says so in words when it
// is.
func (r reading) line(detail bool) string {
	g := gauge(dbfsOf(r.mark), r.ideal)
	if detail {
		return fmt.Sprintf("%s dBFS  peak %s  floor %s  crest %s  %s | %s",
			meterDB(r.mark), meterDB(r.raw), meterDB(r.floor),
			crestDB(r.plain, r.rms), g, r.verdict())
	}
	return fmt.Sprintf("%s dBFS  %s | %s", meterDB(r.mark), g, r.verdict())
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
	// stepRatio is how far above the floor counts as "not the floor": 4x in
	// amplitude, 12 dB, comfortably above hiss's own 10-13 dB crest.
	stepRatio = 4
	// quietRatio is how far under the idle level counts as a quieted
	// receiver: half the amplitude, 6 dB, the margin carrier sense keeps
	// (squelchMarginDB, internal/radio). In five recordings of the two bench
	// stations no chunk of idle hiss fell more than 2.0 dB under the median
	// of its recording, and a far carrier took the hiss down by 16 dB at the
	// shallowest and by 22 to 31 in the rest.
	quietRatio = 2.0
	// shapeStep is how far over the idle channel's shape a chunk's has to be
	// to be a modem's signal: 2x in power, 3 dB. In five recordings of the
	// two bench stations the chunks of idle hiss ran 3.8 to 7.3 dB, medians
	// 5.2 to 5.6, so the highest stood 2.1 dB over the median of its
	// recording, and what a carrier left of the hiss had medians of 4.2 to
	// 5.8. Chunks that were all frame ran 15.2 to 18.9 dB from a far station
	// driven as usual, and 13.1 to 13.8 from one driven lightly on
	// 2026-09-28.
	//
	// It was 4x, 6 dB, the ratio carrier sense uses on the same band the
	// other way up (squelchBandRatio), until a path was measured that left
	// less. On 2026-11-02, with mains hum on the path into the Digirig
	// station, the chunks of two transfers that stood at their frames' level
	// ran 7.1 to 9.8 dB, 1.5 to 4.2 over an idle shape of 5.6: at 6 dB all
	// 540 read as the carrier or as hiss, and eleven of those frames decoded.
	// Replayed over the 398 recordings kept on 2026-12-27 and the 62 in
	// debug/, at 3 dB against 6:
	//   - those two transfers read 133 and 87 of their 499 and 564 readings
	//     as a signal where they read none, and a third of that day 133
	//     where it read 14;
	//   - no recording lost a signal reading, and the six seconds each of
	//     the 398 starts with, idle hiss in nearly all, gained one only in
	//     four cuts that begin inside a transmission;
	//   - 39 recordings of a far carrier keyed with nothing on it read no
	//     signal either way. One recording did gain a signal that is not a
	//     frame: 300 s of a carrier keyed by hand on 2026-10-06 read one, at
	//     -36 dBFS, held for 11 of its 1000 readings;
	//   - the others that gained are transmissions the meter had read as
	//     their carrier: two transfers and six keyups on the dataport
	//     profile, two VARA FM calls and a CONNACK of 2026-09-26.
	// At 4 dB the two transfers still read as their carrier, and at 2 dB two
	// of the 39 bare carriers read as a signal. Not everything is made out
	// at 3 dB either: a fourth transfer of 2026-11-02 still reads as carrier
	// throughout.
	shapeStep = 2.0
	// signalChunks is how many chunks running have to look like a signal
	// before one is. A pop, a thump and a keying edge are each one chunk. The
	// shortest frame of the default profile is six symbols, 130.5 ms, and
	// lies across two chunks at least.
	signalChunks = 2
	// rumbleOver is how far the converter's peak has to stand over the
	// band's before the level is called rumble: 12 dB, as it always was.
	// What changed is where the two are compared. The verdict names a failing
	// interface input, and that is in every chunk, so the peaks are taken
	// over chunks that are the channel itself with nothing set aside as a
	// click, and rumble is said from the second reading running that shows
	// it. What happens once is thereby left out. At the Digirig bench station
	// every far unkey is a thump of -8.8 to -8.6 dBFS at the converter over a
	// band gone quiet, then the radio's dead output with the thump's tail on
	// it; the old meter read those as 14 to 54 dB of rumble, in 23 of the 128
	// readings of debug/levels-digirig-keyups-20261105.wav.
	rumbleOver = 12.0
)

// chunkKind is what one chunk of audio was, measured against the idle channel
// the meter remembers.
type chunkKind int

const (
	chunkIdle   chunkKind = iota // the channel as remembered, or nothing to say otherwise
	chunkQuiet                   // more than quietRatio under it: a quieted receiver
	chunkLoud                    // more than stepRatio over it, and not a signal
	chunkSignal                  // a modem's frame, or anything that far over the hiss
)

// idleChannel remembers the IDLE channel and says of each chunk of audio what
// it is against that. It remembers two things: the idle channel's in-band
// RMS, which is the meter's floor, and its shape — in-band power over the
// power in the noise band, the 567 to 877 Hz between the receive highpass and
// the default profile's lowest carrier (radio.NoiseBandOf), which carrier
// sense already measures.
//
// Shape is what level cannot give. It is scale-free: hiss has the same shape
// at any volume, and so has what is left of it under a far carrier, but a
// frame has not, because the waveform puts nothing in that band. So a frame
// is recognised under the hiss, at its level or over it — and it has to be,
// because under the hiss is where the bench stations' frames arrive: 12 dB
// under in RMS at the Digirig station on 2026-11-05, 22 on 2026-09-28, and 1
// at the AIOC station. But only where its shape stands shapeStep clear of
// the hiss's. On a weak path or one with hum on it a frame's may not, and
// the frame then reads as its carrier (see shapeStep).
//
// Only chunks that are the idle channel feed the two references: each is the
// median of the last floorStaleTime of them. A chunk that is quieter, louder
// or a signal is judged against them and kept out. Otherwise they move only
// by adoption, when the channel has stayed somewhere else for floorStaleTime:
// a volume that was turned, not a station that keyed.
//
// The predecessor was a rolling tenth percentile of every reading's RMS, and
// a percentile of everything follows a quieted receiver down. Reading the
// Digirig station's recording of eight far keyups
// (debug/levels-digirig-keyups-20261105.wav) it went from -25.5 dBFS to
// -90.7, past the carrier to the radio's own receive mute, and from then on
// the hiss coming back was the loudest thing heard: 47 of the 128 readings
// said "signal N dB over floor", and 38 of those held no frame at all.
type idleChannel struct {
	recent, shapes []float64 // the last idle chunks' RMS and shape
	floor, shape   float64   // their medians: the idle channel
	up, down       int       // chunks running that were louder; quieter
	run            int       // chunks running that looked like a signal
	prevPeak       float64   // the chunk before's click-free peak
	// The reference a downward adoption left behind, and how many chunks ago.
	left, leftShape float64
	leftAge         int
	// first is set while the references rest on one chunk taken from nothing:
	// the meter's first, or the first after digital silence. See observe.
	first bool
}

// floorStaleTime and floorTime in the chunks the channel counts them in.
const (
	staleChunks  = int(floorStaleTime * audio.SampleRate / time.Second / levelsChunk)
	memoryChunks = int(floorTime * audio.SampleRate / time.Second / levelsChunk)
)

// rebase starts the references again from one chunk.
func (c *idleChannel) rebase(rms, shape float64) {
	c.recent, c.shapes = []float64{rms}, []float64{shape}
	c.floor, c.shape = rms, shape
	c.up, c.down = 0, 0
}

// observe takes one chunk — its in-band RMS, its in-band peak outside clicks
// and over every sample, and its shape — and returns what the chunk was and,
// for a signal, the peak to show for it.
func (c *idleChannel) observe(rms, held, plain, shape float64) (chunkKind, float64) {
	// The first chunk is all there is to go on, and so is the first after
	// digital silence.
	if len(c.recent) == 0 || c.floor <= 0 {
		c.rebase(rms, shape)
		c.first = true
		return chunkIdle, 0
	}

	// A chunk the click-free peak set something aside in holds a pop, and a
	// pop is broadband: it fills the band and not the noise band, which is a
	// frame's shape. Such a chunk is judged by level alone. So is one with
	// nothing at all in the noise band, which has no shape to compare.
	clicky := held < plain
	shaped := !clicky && !math.IsInf(shape, 1) && shape > c.shape*shapeStep
	louder := rms > c.floor*stepRatio
	quieter := rms < c.floor/quietRatio
	// One chunk is not a channel. Where the first is louder than what follows
	// it, the second is taken in its place and nothing is said of the first.
	// The first tenth of a second is where a recording's oddities are: three
	// of the bench recordings of August 2026 (the two ofdm-ack cuts and the
	// session of 2026-08-07) sit on a DC offset of about 250 counts, which
	// rings the receive highpass from the first sample, and a pop does the
	// same. With that chunk as the idle channel for the five
	// seconds an adoption takes, the session of 2026-08-07 read "hiss down N
	// dB — carrier?" for its first sixteen readings, and the rumble that its
	// offset is was first said in the eighteenth. The price is a far keyup
	// that arrives within the meter's first tenth of a second: its quieted
	// receiver is learned as the idle channel, as it is by a meter started
	// inside a keyup.
	if c.first {
		c.first = false
		if quieter {
			c.rebase(rms, shape)
			c.run, c.prevPeak = 0, held
			return chunkIdle, 0
		}
	}
	// The other way to be a signal is the one the meter has always had: a
	// peak signalOverHiss over the floor. It asks for the RMS to have stepped
	// as well, because a peak alone is also hiss over a floor a little low.
	// The old meter asked only for the peak, and hiss turned up 8 dB read
	// "good" for the half minute its floor took to follow.
	over := louder && dbfsOf(held)-dbfsOf(c.floor) > signalOverHiss
	// Either way it has to clear an absolute bar. A ratio alone is not
	// enough: with the radio's squelch closed the floor collapses toward
	// digital silence, and then "16 dB above the floor" is a bar that
	// ordinary converter noise clears several times a second. Each crossing
	// flipped the gauge onto its other scale — the centre means -15 dBFS for
	// a signal and hissTarget for hiss — so the whole scale shifted by
	// gaugeIdeal - hissTarget (10 dB now, 16 while the hiss centre was -31)
	// and back while nothing had changed in the room. The bar was set at -45
	// against a real signal at -21 dBFS, alder's frames at cedar on
	// 2026-08-18, which left 24 dB of room under it. Another path leaves far
	// less: on 2026-09-28 alder's frames peaked at -40.3 to -43.0 dBFS at
	// birch, chunk by chunk, 2.0 dB clear of the bar at the least, under hiss
	// peaking at -20. Turning birch down to centre that hiss on hissTarget
	// moves those frames toward the bar, and a frame under it is no signal
	// to this meter: it names the carrier and no more. On 2026-11-05 the
	// frames stood well clear at both stations: -27.3 to -29.9 at birch, and
	// -21.7 to -22.9 on alder's meter.
	//
	// How often that happens was measured on 2026-12-27 (TestLevelsReplay):
	// each of the 398 kept recordings read again with its gain moved to put
	// the idle hiss on hissTarget. Three lose every signal reading, all of
	// that one lightly driven path: the two captures of 2026-09-28 and a
	// CONNACK of 2026-09-26, whose lowest frames peak 19 to 23 dB under the
	// hiss reading. In debug/ the two FSK captures of August do as well, 27
	// and 31 dB under. Every other recording keeps signal readings.
	//
	// Two ways out were tried on the same recordings, while shapeStep was
	// still 6 dB, and neither is taken. A lower absolute bar, -55, brings
	// back what the bar is there against: as recorded, 15 recordings gained
	// signal readings where they had none, 13 of them a station's capture
	// of its own bare carrier. A bar that follows the hiss instead, a chunk
	// with a frame's shape counting down to 13 or 16 dB under the idle RMS
	// where the idle channel is hiss, changes no signal reading of the 398
	// as recorded and gives the captures of 2026-09-28 back once centred
	// (at 20 dB two recordings of a bare carrier read as a signal). But the
	// verdict for a signal under -45 dBFS is "turn up N dB", and on those
	// recordings it said "-46 dBFS — turn up 31 dB" over hiss already
	// centred on -25: advice that would put the hiss through the
	// converter's rail, where the meter now names the carrier and no more.
	// What it should say of a far station that drives lightly is a decision
	// about the verdict, not about the bar, and until it is made the bar
	// stays.
	//
	// The figures in that paragraph cannot be had from the tree. Both
	// candidates were temporary settings that were taken out again, and
	// they were measured at the 6 dB shape step, which is 3 dB since.
	// TestLevelsReplay measures the bar as it is and neither candidate.
	// Before either is taken up, or its figures leaned on, it is to be
	// built again and measured at the step the meter has.
	cand := dbfsOf(held) > signalFloorDBFS && (over || shaped)
	if cand {
		c.run++
	} else {
		c.run = 0
	}
	sig := c.run >= signalChunks
	// The chunk that makes it a signal answers for the one before it too,
	// which may have been the louder.
	peak := held
	if sig && c.run == signalChunks {
		peak = math.Max(held, c.prevPeak)
	}
	c.prevPeak = held

	// The hiss coming back after a carrier that outlasted the patience below
	// and was adopted. Without this it is 12 dB and more over the adopted
	// floor, and reads as a signal for the five seconds an upward adoption
	// takes and the hold after. So the reference an adoption leaves is
	// remembered for floorTime, and a chunk back within quietRatio of its
	// level and a factor of two of its shape, with no click in it, restores
	// it at once. The shape is asked for because the level is not enough:
	// the AIOC station's frames arrive within 6 dB of its hiss.
	if c.left > 0 {
		if c.leftAge++; c.leftAge > memoryChunks {
			c.left = 0
		}
	}
	if c.left > 0 && !clicky && rms > c.left/quietRatio && rms < c.left*quietRatio &&
		shape > c.leftShape/2 && shape < c.leftShape*2 {
		c.rebase(c.left, c.leftShape)
		c.left, c.run = 0, 0
		return chunkIdle, 0
	}

	// A chunk far from the floor is a transmission if it passes and a new
	// level if it stays, and those need opposite responses: judge the first
	// against the floor, move the floor for the second. Telling them apart by
	// how long it lasts is crude, but from level alone it is the only
	// distinction there is — louder hiss is still hiss, and what is left of
	// the hiss under a carrier has hiss's shape. A frame's shape is the one
	// thing that is known not to be a new level, so chunks that have it do
	// not count upward, and a signal does not count downward.
	if louder && !shaped {
		c.up++
	} else {
		c.up = 0
	}
	if quieter && !sig {
		c.down++
	} else {
		c.down = 0
	}
	if c.up >= staleChunks {
		c.left = 0
		c.rebase(rms, shape)
		c.run = 0
		return chunkIdle, 0
	}
	if c.down >= staleChunks {
		c.left, c.leftShape, c.leftAge = c.floor, c.shape, 0
		c.rebase(rms, shape)
		c.run = 0
		return chunkIdle, 0
	}

	switch {
	case sig:
		return chunkSignal, peak
	case quieter:
		return chunkQuiet, 0
	case louder:
		return chunkLoud, 0
	case cand:
		// Perhaps a signal's first chunk, so not the idle channel either.
		return chunkIdle, 0
	}
	c.recent, c.shapes = append(c.recent, rms), append(c.shapes, shape)
	if len(c.recent) > staleChunks {
		c.recent, c.shapes = c.recent[1:], c.shapes[1:]
	}
	c.floor, c.shape = smoothed(c.recent), smoothed(c.shapes)
	return chunkIdle, 0
}

// smoothed is the median of the last few readings, so the marker settles
// rather than twitching. The reading itself is honest to its own interval;
// what is smoothed is only where the marker is drawn, because a display that
// jumps while a knob is being turned is harder to aim than one that lags
// slightly. The channel takes its idle level and shape the same way.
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
	val float64   // the last signal's in-band peak
	at  time.Time // when it arrived, on the meter's audio clock
}

// observe folds in one reading — the peak of the signal that arrived in it,
// or zero for none — and returns the signal level the gauge should mark, or
// zero when there is no signal to mark and the meter should show hiss. What
// counts as a signal is idleChannel.observe's to say; this only holds it.
func (t *signalTracker) observe(peak float64, now time.Time) float64 {
	if peak > 0 {
		t.val, t.at = peak, now
		return peak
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

// floorStaleTime is the channel's patience, both ways: how long the level has
// to stay away from the floor before it is the new floor, and how much idle
// channel the floor is the median of. floorTime is how long a floor that was
// left behind on the way down is remembered. Both are audio time, counted in
// chunks. They used to be interval counts, which silently changed meaning
// with the -interval flag.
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
// signal, however far above the noise floor it sits. See idleChannel.observe.
const signalFloorDBFS = -45.0

// dbfsOf is the plain number, for callers that do their own formatting.
func dbfsOf(v float64) float64 {
	if v <= 0 {
		return -99
	}
	return 20 * math.Log10(v/32768)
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
	// (carrier-sense-frames-at-hiss-level) the hiss reads -25.4 to -26.1 dBFS
	// and birch's frames -28.1 to -28.6; at birch (the two
	// ofdm-first-keyup-over-hiss captures) the hiss reads -19.9 to -20.4 and
	// alder's ID and CONNECT -40.3 to -41.5. So centring the hiss is where to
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
// Clipping is a count, not a sample: a millisecond of the reading's samples
// over the line (radio.ClickSamples), the same test the click-free peak puts
// to a chunk's loudest ones. One sample used to do, and one or two are what
// the Digirig bench station's radio ends its receive mute on, 0.84 to 0.91 s
// after every far unkey. All eight "CLIPPING — turn down" readings of
// debug/levels-digirig-keyups-20261105.wav were that, over frames peaking at
// -28 dBFS; no tenth of a second of that recording holds more than 2 samples
// over -1 dBFS, or 6 over -6.
//
// Everything is judged on PEAK, not on the noise floor. The floor is reported
// because it is interesting, but it is not a target: see the note above on why
// the audio gain cannot change signal-to-noise. Judging on peak also keeps the
// advice honest about the only two things the knob can actually break, which
// are clipping at the top and lost resolution at the bottom.
func (r reading) verdict() string {
	// The in-band peak outside clicks, the idle channel and the signal.
	pd, fd, hd := dbfsOf(r.held), dbfsOf(r.floor), dbfsOf(r.heard)
	crest := 0.0
	if r.plain > 0 && r.rms > 0 {
		crest = 20 * math.Log10(r.plain/r.rms)
	}
	switch {
	case r.raw <= 0:
		return "silence — wrong device?"
	case r.clipped >= radio.ClickSamples:
		return "CLIPPING — turn down"
	case r.hot >= radio.ClickSamples:
		// Judged on the converter, not the band, and ahead of the rumble note:
		// clipping happens at the converter before any filtering, so an
		// in-band figure cannot see it, and destroyed samples outrank an
		// explanation of where the level went. A reading of peak -6.7 with
		// in-band -8.1 was called "good" until this used the right one of the
		// two.
		return "near clipping — back off"
	case r.rumble:
		return fmt.Sprintf("rumble below band %.0f dB", dbfsOf(r.elRaw)-dbfsOf(r.elHeld))
	case r.plain <= 0:
		return "nothing in the band"
	case crest < 6:
		return "a tone — open the squelch"
	case r.heard > 0 && hd > -6:
		// A signal is arriving now, or ended moments ago and is still held on
		// the gauge. Either way it is the level that has to clear the
		// converter, so it is the level to judge — and a hot one is said
		// ahead of how far it stands over the floor, because the count above
		// does not catch it yet. One 179 ms frame of the Digirig station's
		// recording, amplified, first put a millisecond of samples over
		// -6 dBFS when it peaked at -3.6, and over -1 dBFS when its peak
		// would have stood 1.4 dB past full scale.
		return fmt.Sprintf("%.0f dBFS — turn down %.0f dB", hd, hd-gaugeIdeal)
	case r.signal > 0 && pd-fd > 20:
		return fmt.Sprintf("signal %.0f dB over floor", pd-fd)
	case r.heard > 0 && hd < -45:
		return fmt.Sprintf("%.0f dBFS — turn up %.0f dB", hd, gaugeIdeal-hd)
	case r.heard > 0:
		return fmt.Sprintf("good — %.0f dBFS", hd)
	case r.last == chunkQuiet:
		// The receiver has gone quiet and nothing has been made out on what
		// quieted it. That is a far carrier, and it is also a volume just
		// turned down or a squelch just closed, which is why it is a question;
		// idleChannel.observe settles it after floorStaleTime. How far down is
		// taken from the reading's last chunk, which is all carrier, where the
		// reading as a whole may be half hiss. Two digits at most, or the
		// line is 81 columns.
		return fmt.Sprintf("hiss down %.0f dB — carrier?", math.Min(99, fd-dbfsOf(r.lastRMS)))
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
