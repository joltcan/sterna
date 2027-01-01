// Package radio couples an audio device, a PTT keyer and a waveform into one
// half-duplex transceiver.
//
// It owns the transmit timing rules that protect both the channel and the
// hardware: wait for a clear channel, key, wait out the radio's transmit ramp,
// send, then unkey promptly. Those rules live here rather than in the link
// layer so that every frame type — data, acknowledgements, identification —
// gets them for free.
package radio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/gatediag"
	"github.com/joltcan/sterna/internal/hum"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/internal/ptt"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Config describes the local station's radio interface.
type Config struct {
	// TXDelay is how long to hold PTT before sending audio, covering the
	// radio's PLL lock and PA ramp, and the time the far end needs before it
	// can hear. See DefaultTXDelay for why it is what it is; it is the most
	// expensive setting here, charged once per transmission and therefore
	// twice per round trip.
	TXDelay time.Duration
	// TXTail is a short delay after the audio ends, before unkeying.
	TXTail time.Duration
	// TXGainDB scales the transmitted audio, in decibels. Zero is the
	// waveform's own conservative amplitude, -8 dBFS peak, chosen so the test
	// harness's mixers never clip. A real radio's microphone input has its own
	// limiter and typically wants more drive than that — and on narrow FM,
	// where deviation is halved, the difference between "conservative" and
	// "decodable at the far end" was measured to be the whole link. Positive
	// values are clamped where they would clip the samples themselves.
	TXGainDB float64
	// InterFrameGap separates frames sent in one transmission.
	//
	// It used to be 250 ms, and the reason was real at the time: the receiver
	// located one burst per gate cycle and padded the end of each by four
	// symbols before looking for the next, so a following frame that landed
	// inside the padding was skipped past its synchronisation symbol and lost.
	// Measured then, at 100 ms, QAM64-1/2 decoded 1 frame of 4 while
	// BPSK-1/2 decoded all four — the overrun lands differently depending on
	// the frame's exact length.
	//
	// Fused-batch decoding removed that constraint. The receiver now takes
	// every sync candidate in one burst in position order, arbitrates them on
	// CRC, and advances the scan by the frame it actually decoded rather than
	// by a fixed pad. Frames in one key-up no longer need to be told apart by
	// silence, and phy/ofdm's TestFramesInOneKeyUpNeedAlmostNoGap holds it
	// there: 4 of 4 decoded in order through narrow FM at 20 dB, at every gap
	// from 250 ms down to none at all.
	//
	// So this is now pure airtime, and it was costing throughput. Measured on
	// the air between two handhelds, 16 KiB per run, arms interleaved inside
	// one session: 250 ms gave 210 and 161 B/s where 50 ms gave 237 and 176 —
	// the same sign both times and about 11 % faster.
	//
	// 50 rather than 0 because 50 is the figure that was measured on real
	// radios; the bench says zero works, and the bench does not have an AGC.
	InterFrameGap time.Duration
	// BusyThreshold fixes the level above which the channel counts as occupied.
	// Leave it zero — the default — and the threshold is measured from this
	// card's own noise floor instead, which is the only way it can be right:
	// the same signal reads 0.32 on one sound card and 0.0074 on another.
	// Set it only to override that measurement deliberately.
	BusyThreshold float64
	// SlotTime and Persistence implement p-persistent CSMA: on a busy channel,
	// wait a slot, then transmit with probability Persistence. This is what
	// keeps several stations from colliding repeatedly on a shared frequency.
	SlotTime    time.Duration
	Persistence float64
	// MaxTransmit caps a single transmission, protecting the radio's PA and
	// honouring transmit-time limits. Zero disables the software cap, which
	// leaves the radio's own time-out timer as the only backstop — fine on a
	// mobile rig with a fan, unwise on a handheld, whose PA is rated for
	// conversation duty, not for minutes of continuous OFDM at full power.
	MaxTransmit time.Duration
	// Monitor makes this station receive-only, permanently, for as long as the
	// process runs. It is an interlock rather than a configuration: transmission
	// is refused at the one point every frame must pass through, so no caller,
	// stray flag or later code path can key the radio by accident.
	//
	// The case it exists for: sharing one antenna with another modem that owns
	// the PTT line. Leaving PTT merely unconfigured relies on convention, and a
	// station carrying live traffic deserves a guarantee.
	Monitor bool
}

// DefaultTXDelay is how long PTT is held before audio starts.
//
// ###########################################################################
// # THIS VALUE IS NOT CURRENTLY SUPPORTED BY A SOUND MEASUREMENT.           #
// ###########################################################################
//
// Everything below was measured on 2026-09-05 between two stations whose link
// was later found to be badly asymmetric: one radio's audio was distorted
// enough that the return path carried 3 frames for every 12 the forward path
// carried. The two harnesses sat on opposite sides of that fault.
//
//   - The ONE-WAY SWEEP ran in the HEALTHY direction. Its numbers are sound,
//     and they say 150-200 ms delivers 66-85% where 500 ms delivers 23-55%.
//   - The ARQ TRANSFER, which overruled the sweep and chose the 500 ms below,
//     put every acknowledgement across the BROKEN direction. Its winning row
//     is a single completed transfer.
//
// Worse, the comparison was self-contradicting and nobody noticed. It was
// written up as "500 ms is the only value that finishes at all" while the same
// link, the same afternoon, had already produced a 500 ms run that stalled at
// the same 1740 bytes with 6 retries. And the kept harness logs show the arms
// were separated by whether acknowledgements survived the weak direction, not
// by forward delivery: the FORWARD path was healthier in both failing arms
// (12 and 26 frames received, against 9 in the run that "passed"), while the
// sender heard 0 and 2 acknowledgements against 5. The triple discriminated on
// return-path luck.
//
// It remains true that a one-way harness cannot see a turnaround, which is why
// the sweep was distrusted. It is no longer true that the transfer which
// overruled it was measuring a healthy link. So both values have an argument
// and neither has a clean measurement; 500 ms is kept only because it is the
// value that has been shipped and shortening a safety margin on the strength
// of a contaminated comparison is the worse mistake.
//
// TO SETTLE IT: re-run contrib/xfer-link.sh interleaved at 200/500/200 on a
// link whose BOTH directions have been proven with contrib/link-asymmetry.sh
// first -- AND whose forward path stays quiet for the whole run. That last
// clause is the second thing nobody checked, learned 2026-09-08 by trying it:
// an interleaved 500/350/500/350 run on the repaired rig came back 350 PASS /
// 500 FAIL twice each, which looks decisive and is not. The failing arms
// carried 12 and 6 undecodable frames at the RECEIVER against 0 and 4 on the
// passing arms, and TXDelay -- PTT hold before audio -- cannot change whether
// the far end decodes a forward frame. So the arms were separated by
// forward-path channel activity, not by the setting, exactly as the 2026-09-05
// run was separated by return-path luck. The tell of a clean run is undecodable
// counts that are LOW and COMPARABLE across every arm, so that completion and
// tx-retries are the only things that move; discard any arm with undecodables
// and re-run, rather than reading its pass/fail. Longer TXDelay can only give
// the answerer MORE recovery time, so a clean result showing shorter is safe
// would be a real finding -- this was not it.
//
// THE FAR END, MEASURED (2026-09-25). What every comparison above was trying
// to infer turned up directly in a recording: one radio of the bench pair
// could not hear for a median 0.65 s after the end of its own audio (0.60-0.70 s
// over 18 keyups, read from its own capture). Not all of that is a receiver
// switching back: both ends' captures show its carrier still on the air for
// 0.50-0.55 s after its audio ended, and its receiver back about 0.15 s after
// that. The modem unkeys within TXTail of its last sample (Play drains the
// card first), so the carrier hold is the radio or its interface; which one
// is not established. The far station hears that tail as FM quieting, below
// the squelch floor, so carrier sense cannot see it and the reply keys over
// it. At this default its peer's replies began 0.55-0.84 s after that audio
// ended; the only ones decoded began more than about 120 ms after it could
// hear again, and 900 ms made the pair pass in both directions. So the right
// value is a property of the FAR radio, and radios differ. The session now lengthens
// the lead for a peer whose replies go unheard at a robust rung (see
// internal/arq LeadStretcher and SetLeadTime), so this default no longer has
// to cover the slowest radio a station might meet -- only the common one.
//
// It is the most expensive number in the modem -- every transmission pays it and so does
// every acknowledgement, so a round trip is charged twice -- and it is
// nonetheless 500 ms, because that is what MEASURED FASTEST end to end.
//
// The story is worth keeping, because the obvious measurement gave the
// opposite answer and was wrong.
//
// contrib/txdelay-sweep.sh counts one-way frames: one station transmits, the
// other receives with -ptt none and never replies. By that measure shorter is
// dramatically better, in all nine interleaved rounds --
//
//	500 ms   23%, 28%, 55%
//	200 ms   66%
//	150 ms   73%, 85%, 85%
//	100 ms    0%   (the preamble-clipping cliff)
//
// -- and on that evidence this constant was set to 200 ms. Then
// contrib/xfer-link.sh moved a real 2000-byte file through ARQ, interleaved
// 200/500/200:
//
//	200 ms   1740 of 2000 bytes in 136 s, 5 retries, never completed
//	500 ms   2000 of 2000 bytes in  19 s, 0 retries, completed
//	200 ms   1740 of 2000 bytes in 143 s, 5 retries, never completed
//
// Seven times faster, and the only value that finishes at all.
//
// THE ONE-WAY HARNESS CANNOT MEASURE THIS SETTING. Its receiver never
// transmits, so it never has to recover from its own transmission -- and
// recovery is precisely what TXDelay buys at the far end. A station that has
// just unkeyed is still flushing audio captured during its own transmission
// into a freshly reset demodulator; that is failure class 1 in
// internal/link's design notes, and it is why an acknowledgement arriving too
// soon is lost. Shortening TXDelay makes every reply arrive sooner.
//
// So a frame-count harness measures the wrong thing here however many rounds
// it runs, and nine consistent rounds of it were still nine rounds of the
// wrong measurement.
const DefaultTXDelay = 500 * time.Millisecond

// DefaultConfig returns settings that are safe on typical VHF hardware.
func DefaultConfig() Config {
	return Config{
		TXDelay:       DefaultTXDelay,
		TXTail:        30 * time.Millisecond,
		InterFrameGap: 50 * time.Millisecond,
		// BusyThreshold deliberately left zero: measured, not configured.
		SlotTime:    100 * time.Millisecond,
		Persistence: 0.5,
		// 60 s rather than the 10 s this started with: long frames are worth
		// ~37% of goodput and a four-frame group of them is tens of seconds,
		// while the protective work has moved to MaxBatch, which trims groups
		// to fit whatever the limit is. Operators of handhelds should lower
		// it — see the field's comment.
		MaxTransmit: 60 * time.Second,
	}
}

// ErrMonitorOnly is returned by every transmit attempt on a monitor-only
// station. Callers should treat it as final rather than retrying.
var ErrMonitorOnly = errors.New("radio: station is monitor-only, transmission is disabled")

// Radio is a half-duplex transceiver.
type Radio struct {
	cfg   Config
	dev   audio.Device
	key   ptt.Keyer
	modem phy.Modem
	rx    phy.Receiver

	// gate is the burst gate's counters as the capture loop last left them;
	// see noteGate. The receiver itself has one caller, the capture loop, and
	// its counters are plain fields.
	gateMu sync.Mutex
	gate   gateSnapshot

	// ladderMu guards the modem's transmit rung. A waveform steps its rung in
	// place and is not safe for a concurrent reader. The session's goroutine
	// steps it — rate control, the calling and probe rungs, the
	// acknowledgement cap, and a lowered frame borrowing a rung for its own
	// modulation — while others read it: the host interface's, answering
	// BITRATE, the capture loop's, which names the waveform, and the prober's,
	// which names it in its warning. The rung is a struct holding a string,
	// so an unguarded read can tear, not merely go stale.
	//
	// So every call into the modem whose answer moves with the rung holds it:
	// the steps, Modulate, FrameDuration, the rung's name. A lowered frame
	// holds it across its whole borrowed rung, modulation included, so no
	// reader ever sees the rung one frame of a batch borrows. That costs a
	// reader one frame's Modulate at most — about 1.3 to 12 ms for a full
	// frame on an M4 Pro, BPSK-1/2 the dearest — against the 1.7 s of audio
	// the native ALSA and winmm captures hold (2.5 s for CoreAudio). Never
	// nested with mu, echoMu or pathMu, in either order, so there is no lock
	// order to keep.
	ladderMu sync.Mutex

	mu           sync.Mutex
	transmitting bool
	// cuts counts CutTransmission calls, and cutCh is closed by the one that
	// arrives while a transmission is in progress; nil when none is. keyMu
	// orders that call's release against the key itself. See
	// CutTransmission.
	cuts  uint64
	cutCh chan struct{}
	keyMu sync.Mutex
	// lead is the carrier held between keying and modulation. It starts at
	// Config.TXDelay and only the session layer lengthens it, per peer, when
	// the far station keeps missing replies that went out at a robust rung —
	// see SetLeadTime.
	lead time.Duration
	// ownSum and ownN accumulate the mean level this station's own receiver
	// heard during the keyup in progress; idleMean is the same statistic
	// while idle. Comparing a mean with a mean is the point — an earlier
	// version compared the loudest chunk of a keyup against the squelch's
	// low-percentile floor, which sits several dB apart by construction and
	// therefore always looked healthy. silentKeyups counts consecutive
	// keyups that left no trace; a keyup too short to have measured anything
	// contributes nothing, neither to the run nor against it. See
	// verifyTransmission.
	ownSum       float64
	ownN         int
	idleMean     float64
	silentKeyups int
	// pttRecovered is the keyer's count of releases that succeeded only after
	// its device was reopened (ptt.Recovered), as of the last unkey: a rise is
	// an interface that dropped while keyed and came back, said once each.
	pttRecovered int
	// captureBacklog is how far behind the clock the capture pipeline may be
	// running, in seconds of audio: the oldest audio still deliverable while
	// keyed, captured before the keydown. A keyup shorter than it is measured
	// mostly on pre-keyup audio and is inconclusive: see verifyTransmission.
	// New sets echoWindowSeconds (3 s), which covers ALSA, winmm and CoreAudio
	// alone (2.9 s at most) but not CoreAudio with -record (3.8 s). It is the
	// fallback only: a device that knows its own depth (audio.CaptureBacklog)
	// is asked at each keyup and believed instead.
	captureBacklog time.Duration

	// The demodulator is owned exclusively by the capture goroutine. Other
	// goroutines never touch it: the level is published here as an atomic
	// snapshot, and a reset is requested by flag rather than called directly.
	level atomic.Uint64 // float64 bits
	// peak is the loudest level seen since it was last read. Setting receive
	// gain from the instantaneous level does not work: it is a smoothed RMS
	// sampled every few seconds, and on a channel that is idle most of the
	// time nearly every sample lands between frames and reports the noise
	// floor. Reading that as "the signal" understates it by tens of dB. A
	// peak hold is what every level meter does, and for the same reason.
	peak atomic.Uint64 // float64 bits
	// meter is what the hold is fed from: a chunk's loudest level with a
	// switching click taken out (see peakMeter). Owned by the capture
	// goroutine, like the demodulator; nil for a receiver without a profile,
	// whose own Level feeds the hold instead.
	meter     *peakMeter
	resetWant atomic.Bool
	// captureEnded: the device's stream closed with the context still live.
	// See CaptureErr.
	captureEnded atomic.Bool

	// echo is the exact bytes of the most recent transmission, kept so this
	// station can recognise its own signal arriving back through its own
	// receiver. Capture is delivered late — the ALSA ring this package opens
	// holds eight 100 ms periods — so audio recorded while keyed is still
	// coming out of the buffer after unkey, when the "ignore what we hear
	// while transmitting" test above has already gone false. Whatever leaks
	// from transmit into receive inside the rig is then demodulated as though
	// a peer had sent it.
	//
	// That is not a theoretical hazard. A station doing this accepts its own
	// data frames — session frames carry no callsign, so arq.forMe can only
	// check the session identifier, and both ends of a session share it —
	// acknowledges them to itself, and reports the transfer to its
	// application as delivered while the peer received nothing at all.
	//
	// Byte equality is what makes the test safe. These are the frames this
	// station put on the air moments ago, CRC-checked on the way back in, so
	// a match is our own signal and not a judgement about it. Each match is
	// consumed because one transmission can only be heard once.
	echoMu     sync.Mutex
	echo       [][]byte
	echoLeft   int
	echoWarned bool

	busy atomic.Bool
	sq   *squelch
	// The age of the busy reading, all guarded by mu. See readingStale.
	//
	// judgedAt is when the capture loop last judged a chunk, and judgedSpan
	// how much audio that chunk held; zero means no chunk has been judged
	// since Start, or that none since this station's own last keyup counts
	// yet. unkeys counts those keyups, so the loop can tell that one ended
	// while it had a chunk in hand; unkeyedAt is when the last did,
	// settling says its aftermath is not over, and settled is how much audio
	// has been judged since; see afterKeyupSettle. listening is set by Start: a radio that was never
	// started has no reading to grow old. waitingSince is when the loop went
	// back to wait for the device's next chunk, zero while it has one in
	// hand, and heardAny says a chunk has ever arrived; see watchCapture.
	judgedAt     time.Time
	judgedSpan   time.Duration
	unkeys       uint64
	unkeyedAt    time.Time
	settling     bool
	settled      time.Duration
	listening    bool
	waitingSince time.Time
	heardAny     bool
	// now is time.Now and stallTick is captureStallTick outside the tests,
	// which need a reading to grow old, and a capture to have been silent
	// for captureDeadline, without waiting either out. stallLooks counts the
	// times watchCapture has looked, so that a test can wait for it to have
	// looked instead of for time to have passed.
	now        func() time.Time
	stallTick  time.Duration
	stallLooks atomic.Uint64
	// stalled is closed when the capture has delivered nothing for
	// captureGiveUp; see CaptureStalled.
	stalled chan struct{}
	// silentSpells counts the keyups carrier sense heard that explained
	// nothing; see SilentSpells. foreign is the profile the foreign-profile
	// probe named, once it has; see ForeignProfile.
	silentSpells atomic.Int64
	foreign      atomic.Pointer[string]
	// band is the squelch's noise-band meter, nil where the profile leaves no
	// band to measure; read only by the capture goroutine. See noiseBandFor.
	band   *noiseBand
	frames chan []byte
	rng    *rand.Rand
	// giveUp is how long carrier sense holds a transmission before giving it
	// up; zero is carrierSenseLimit. A field only so a test can watch a busy
	// channel refuse a transmission without waiting half a minute for it:
	// nothing outside the tests sets it.
	giveUp time.Duration
	onPTT  func(bool)
	// keyups counts transmissions that reached the key. See Keyups.
	keyups atomic.Uint64
	onBusy func(bool)
	log    *slog.Logger

	// soundings carries the receiver's per-frame measurements out of the
	// capture goroutine; pathAcc is the bounded, RAM-only window LatestPath
	// analyses. pathMu guards pathAcc because the TNC reads it from another
	// goroutine. Nothing here is persisted and nothing here is transmitted.
	soundings chan phy.Sounding
	pathMu    sync.Mutex
	pathAcc   *path.Accumulator
	// lastSnd is the newest sounding, kept whole rather than accumulated: a
	// probe answer describes one frame, and the window describes a station.
	lastSnd phy.Sounding
	haveSnd bool
	// rxMode is the rung the most recently DECODED frame arrived on — a
	// StagePayload sounding's mode, never a failed frame's. It is the forward
	// path's demonstrated capability, and the answering station's
	// acknowledgements are capped to it: see AtRxCappedRung. Guarded by pathMu
	// with the soundings above because it is written by the capture goroutine
	// and read by the session goroutine. Empty until one frame has decoded.
	rxMode string

	// humNow is the comb the hum watcher last heard while it stands, for the
	// TNC's PATH reply; nil when none stands. See watchHum and Hum.
	humNow atomic.Pointer[humSeen]
}

// SetLogger routes the radio's diagnostics to l. Debug level records every
// frame that crosses the air interface in either direction — the layer where
// "is anything being transmitted or heard at all" is answered when a link
// will not come up.
func (r *Radio) SetLogger(l *slog.Logger) {
	if l != nil {
		r.log = l
	}
}

// New builds a Radio. onPTT, if set, is called whenever the transmitter is
// keyed or unkeyed — the TNC dialect forwards this to the client so hosts that
// do their own rig control can follow along.
func New(cfg Config, dev audio.Device, key ptt.Keyer, modem phy.Modem, onPTT func(bool)) *Radio {
	r := &Radio{
		cfg:    cfg,
		dev:    dev,
		key:    key,
		modem:  modem,
		rx:     modem.NewReceiver(),
		sq:     newSquelch(),
		frames: make(chan []byte, 32),
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())), //nolint:gosec // backoff jitter only; session ids use crypto/rand
		onPTT:  onPTT,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		// Small and dropped-on-full rather than deep: a sounding is a
		// slowly-changing station property, and a consumer that falls behind
		// wants the latest, not a backlog. See Soundings.
		soundings: make(chan phy.Sounding, 8),
		pathAcc:   path.NewAccumulator(),
		// echoWindowSeconds (3 s), which covers ALSA, winmm and CoreAudio alone
		// (2.9 s at most) but not CoreAudio with -record (3.8 s): see the
		// arithmetic there. A keyup shorter than the backlog cannot have
		// measured its own audio.
		captureBacklog: echoWindowSeconds * time.Second,
		lead:           cfg.TXDelay,
		now:            time.Now,
		stallTick:      captureStallTick,
		stalled:        make(chan struct{}),
	}
	r.meter = newPeakMeter(r.rx)
	if cfg.BusyThreshold > 0 {
		r.sq.override(cfg.BusyThreshold)
	}
	r.band = noiseBandFor(r.rx, modem.SampleRate())
	// A gate that has heard nothing is still a gate: without this a status
	// line printed before the first chunk would say the modem has none.
	r.noteGate()
	return r
}

// Start begins receiving. Frames appear on Frames() until ctx is cancelled.
func (r *Radio) Start(ctx context.Context) error {
	stream, err := r.dev.Capture(ctx)
	if err != nil {
		return err
	}
	counter, _ := r.rx.(undecodedCounter)
	undecoded := 0
	// Structural, like undecodedCounter above: a waveform without
	// measurements owes this file nothing.
	sounder, _ := r.rx.(phy.Sounder)
	var lastSounding uint64
	// A rolling window of recent audio, kept at all times rather than started
	// when the channel goes busy: a transmission is detected one chunk after
	// it begins, and by then its preamble has gone past. A foreign-profile
	// receiver needs that preamble to acquire exactly as ours does, so
	// buffering from the busy edge hands the probe a recording it cannot read
	// either — which is a false negative that looks just like agreement.
	var heard []int16
	var busySamples, framesWhileBusy, undecodedAtBusyStart int
	var silent silentCarrier
	// Whether the busy spell in progress began with carrier sense measured,
	// and whether our own transmission fell inside it; see SilentSpells.
	var spellReady, spellOwn bool
	// probeDone is set once the foreign-profile question is settled for the
	// session: answered, or there is nothing that could answer it.
	probes := make(chan probeJob, 1)
	var probeDone atomic.Bool
	if _, ok := r.modem.(foreignProfileProber); ok {
		go r.runProbes(ctx, probes, &probeDone)
	} else {
		probeDone.Store(true)
	}
	// Mains hum on what the receiver hears; see watchHum.
	humChunks := make(chan humChunk, humQueue)
	go r.watchHum(ctx, humChunks, hum.New())
	// A run of frames whose header decoded and whose payload did not, with no
	// successful frame in between. See payloadDeathsBeforeHint.
	deadRun, hinted := 0, false

	// A capture that never delivers a chunk is a wedged device, not a quiet
	// channel, and the two are indistinguishable from inside the read loop —
	// which simply blocks forever. It happens: an audio interface left
	// half-open by a killed process accepts AudioQueueStart, returns no error,
	// and then never fires a callback, so the modem sits at "radio ready" and
	// never reaches "modem running". Seen on the bench after a hard-killed
	// process left an AIOC stuck until it was physically re-plugged.
	//
	// So: if nothing has arrived within captureDeadline of starting, say so
	// loudly and once. The station is dead either way; the difference is
	// whether the operator is told to re-seat the interface or left watching a
	// log that stopped.
	firstChunk := make(chan struct{})
	go func() {
		select {
		case <-firstChunk:
		case <-ctx.Done():
		case <-time.After(captureDeadline):
			r.log.Error("no audio from the capture device within "+
				captureDeadline.String()+" of starting — the interface is not "+
				"delivering samples. It is usually a device left half-open by a "+
				"previous process; re-seat the USB interface or restart the machine",
				"device", r.dev.String())
		}
	}()

	// A recording has no clock for a reading to be old by: see readingStale.
	r.mu.Lock()
	r.listening = !audio.IsUnclocked(r.dev)
	r.mu.Unlock()
	// The null device delivers nothing by design, which is no stall. It is
	// still under the age rule: with nothing heard it does not transmit.
	if !audio.IsDeafByDesign(r.dev) {
		go r.watchCapture(ctx)
	}

	go func() {
		defer close(r.frames)
		gotFirst := false
		for {
			r.mu.Lock()
			r.waitingSince = r.now()
			r.mu.Unlock()
			chunk, open := <-stream
			if !open {
				break
			}
			if !gotFirst {
				gotFirst = true
				close(firstChunk)
			}
			// Ignore audio captured while we are transmitting: on many
			// interfaces our own signal leaks back into the capture side, and
			// decoding our own frames would confuse the link layer.
			r.mu.Lock()
			tx := r.transmitting
			// Read with the flag, so the reading this chunk gives is known
			// to be from before or after a keyup that ends while the
			// receiver still has it; see noteJudged.
			unkeys := r.unkeys
			r.waitingSince, r.heardAny = time.Time{}, true
			r.mu.Unlock()
			if tx {
				// Not decoded, but measured on the way past. What our own
				// receiver hears while we are keyed is the only evidence this
				// station has that its transmission happened at all.
				//
				// It is worth having because the alternative is what the bench
				// spent three days on. A station whose radio did not key logs
				// an entirely ordinary "transmitting ... airtime=508ms" and
				// puts no RF on the air, its peer says nothing, and the ARQ
				// reports a degrading link — measured 2026-08-17, with the
				// far end's capture sitting within 1.4 dB of its idle noise
				// floor through the whole keyup.
				//
				// Any working interface makes this obvious: a leaking
				// transmission reads loud, and a receiver muted or quieted by
				// our own carrier reads far below the floor. Only a radio that
				// never keyed leaves the channel sounding exactly like an idle
				// channel.
				r.noteOwnTransmission(chunk)
				spellOwn = true
				continue
			}
			if r.resetWant.Swap(false) {
				r.rx.Reset()
				r.sq.ownKeyupEnded()
			}
			frames := r.rx.Process(chunk)
			r.noteGate()
			if len(frames) > 0 {
				deadRun = 0
			}
			undecodedBefore := undecoded
			if counter != nil {
				// One log line per death, not per tick: the bench harness
				// counts lines, and three frames dying between two ticks are
				// three losses, not one.
				for n := counter.Undecoded(); undecoded < n; undecoded++ {
					r.log.Info("heard an undecodable frame", "stage", "payload")
					deadRun++
				}
				if !hinted && deadRun >= payloadDeathsBeforeHint && r.narrowBand() {
					hinted = true
					r.log.Warn("frames keep decoding their header and not their payload — "+
						"the header goes out at a fixed robust rate and the payload at the "+
						"selected mode, so the band is arriving and something is dispersing "+
						"it rather than burying it. Through a handheld's speaker and "+
						"microphone jacks that is the usual cause: try -profile anyradio",
						"in_a_row", deadRun, "waveform", r.modemName())
				}
			}
			// The sounding hook lives here, inside the receive loop, and not on
			// the frames channel: the frames that fail never reach the frames
			// channel, and the failures are exactly the soundings that matter
			// most. Same reasoning as the Undecoded edge-counting above.
			if sounder != nil {
				if snd, ok := sounder.Sounding(); ok && snd.Serial != lastSounding {
					lastSounding = snd.Serial
					select {
					case r.soundings <- snd:
					default:
						// Dropping is correct, not merely tolerable: both
						// consumers want the latest measurement, and the
						// accumulator below has already taken this one.
					}
					r.pathMu.Lock()
					r.pathAcc.Add(snd)
					// The converter's own level, which nothing in the
					// sounding carries: every figure in there is relative to
					// the frame's own median, and that normalisation is
					// exactly what hides an overloaded front end. Read
					// without resetting the hold — PeakLevel's caller owns
					// the reset — so this is the loudest level since the last
					// status line, which is the window the frame arrived in.
					r.pathAcc.NoteInputPeak(r.peekPeak())
					r.lastSnd, r.haveSnd = snd, true
					if snd.Stage == phy.StagePayload && snd.ModeName != "" {
						// Only a frame that fully decoded is evidence of a
						// rung the far end can reach us on. A header-stage
						// sounding is a frame that died, and capping our
						// acknowledgements to a rung we could not decode would
						// be capping to noise.
						r.rxMode = snd.ModeName
					}
					r.pathMu.Unlock()
				}
			}
			framesWhileBusy += len(frames)
			if len(frames) > 0 || undecoded != undecodedBefore {
				silent.explained()
			}
			heard = append(heard, chunk...)
			if len(heard) > probeBufferMax {
				heard = append(heard[:0], heard[len(heard)-probeBufferMax:]...)
			}
			if r.busy.Load() {
				busySamples += len(chunk)
			}
			// Carrier sense reads the sample peak, pops and all, and the hold
			// below reads the click-free one. Feeding carrier sense the held
			// peak was measured (TestBusyLevelReplay, 316 kept recordings,
			// 3.5 hours): it spares 0.1 to 0.4 of a busy reading per
			// turnover, and hears 30 of 1,718 transmissions one reading
			// later, because a keyup that begins in the last millisecond of
			// a chunk is a click to it. Carrier sense errs busy.
			lvl := r.rx.Level()
			r.level.Store(math.Float64bits(lvl))
			if r.meter != nil {
				r.observePeak(r.meter.held(chunk))
			} else {
				r.observePeak(lvl)
			}
			// Only sampled while not transmitting, so our own signal never
			// raises the floor the squelch is trying to learn.
			band := r.band.power(chunk)
			if len(frames) > 0 || undecoded != undecodedBefore {
				r.sq.heardTraffic()
			}
			r.sq.observeBand(lvl, band)
			r.noteIdle(lvl)
			// Report channel occupancy on transitions only. Clients latch on
			// the "busy" edge and wait for the matching "clear" edge before
			// transmitting, so a missing clear leaves them blocked forever.
			was, now := r.busy.Load(), r.sq.busyBand(lvl, band)
			offerHum(humChunks, chunk, now)
			edge := func() {
				r.busy.Store(now)
				if now {
					busySamples, framesWhileBusy, undecodedAtBusyStart = 0, 0, undecoded
					_, _, spellReady = r.sq.state()
					spellOwn = false
				} else if framesWhileBusy == 0 && undecoded == undecodedAtBusyStart {
					if spellReady && !spellOwn && busySamples >= silentSpellMin {
						r.silentSpells.Add(1)
					}
					if !probeDone.Load() {
						if seconds, ask := silent.spellEnded(busySamples); ask {
							// Handed over, never run here: see runProbes.
							offerProbe(probes, probeJob{audio: slices.Clone(heard), seconds: seconds})
						}
					}
				}
				if r.onBusy != nil {
					r.onBusy(now)
				}
			}
			// A rising edge is published before this chunk's frames and a
			// falling one after them, so carrier sense errs towards busy at
			// both ends of a transmission. The falling half is the one that
			// matters: a transmitter that sees the channel go clear already
			// has every frame decoded up to that edge. A relay depends on it,
			// because it repeats what it has received by the time carrier
			// sense clears as one transmission, and a last frame published a
			// moment after the clear could miss it and go out in a keyup of
			// its own.
			if now && !was {
				edge()
			}
			// The reading's stamp goes on after a rising edge is in the
			// latch and before a falling one is, so a current stamp never
			// stands beside a "clear" this chunk has just refuted. Stamped
			// ahead of the edge, the moment between the two read clear with
			// a fresh date on it, after the station's own keyup above all,
			// when the latch is still the one from before it.
			theirs := slices.DeleteFunc(slices.Clone(frames), r.ownEcho)
			r.noteJudged(len(chunk), unkeys, len(theirs) > 0, len(stream) > 0)
			for _, f := range theirs {
				r.log.Debug("frame demodulated", "bytes", len(f), "level", fmt.Sprintf("%.4f", lvl))
				select {
				case r.frames <- f:
				case <-ctx.Done():
					return
				default:
					// A full queue means the link layer is not keeping up.
					// Dropping is better than blocking the receiver.
					r.log.Warn("frame dropped: link layer not consuming", "bytes", len(f))
				}
			}
			if was && !now {
				edge()
			}
			// Last, so this chunk's own frames were judged against the budget
			// as it stood when the chunk arrived.
			r.drainEcho(len(chunk))
		}
		// Before the deferred close, so whoever the close wakes can already
		// ask why. A device that ends its stream because the context was
		// cancelled is doing what it was told.
		if ctx.Err() == nil {
			r.captureEnded.Store(true)
		}
	}()
	return nil
}

// Frames returns received frames.
func (r *Radio) Frames() <-chan []byte { return r.frames }

// ErrCaptureEnded is CaptureErr's answer when the audio device stopped
// delivering samples without being asked to.
var ErrCaptureEnded = errors.New("the audio capture ended")

// CaptureErr says why Frames closed: nil while it is open and when the
// context given to Start was cancelled, ErrCaptureEnded when the device's
// stream ended with the context still live.
//
// A closed channel alone cannot say, and the difference is a station that was
// told to stop against one whose sound card was unplugged. The radio cannot
// take it further than that: audio.Device has no error to give, and a
// recording replayed to its end closes its stream the same way a dead
// interface does. The caller knows which kind of device it opened, so it
// decides whether an ended capture is a failure.
func (r *Radio) CaptureErr() error {
	if r.captureEnded.Load() {
		return ErrCaptureEnded
	}
	return nil
}

// Soundings returns the receiver's per-frame measurements, including the
// frames whose payloads died — those never reach Frames and are the
// measurements that matter most.
//
// A separate channel with a non-blocking, drop-on-full send, deliberately not
// a widened Frames: a sounding is a slowly-changing station property, both of
// its Stage-A consumers (the CLI report and the TNC's PATH/SN) want *latest*
// rather than *each*, and widening the frames channel would ripple into
// arq.Transceiver and its tests for no benefit today. Stage C — a measurement
// travelling with the specific frame it describes, on acknowledgements — will
// need frame-and-sounding together, and this choice is expected to be
// revisited then rather than defended.
func (r *Radio) Soundings() <-chan phy.Sounding { return r.soundings }

// LatestPath analyses the accumulated sounding window into a path report.
// The bool is false until a validated sounding has ever arrived: zero frames
// is reported as zero frames, and no number is derived from noise to fill a
// field. The report carries timestamps, not ages — staleness is judged by the
// consumer against path.MaxAge, because a five-minute-old measurement
// reported as current is worse than none.
func (r *Radio) LatestPath() (path.Report, bool) {
	r.pathMu.Lock()
	defer r.pathMu.Unlock()
	if r.pathAcc.Frames() == 0 {
		return path.Report{}, false
	}
	return r.pathAcc.Report(pathCatalogue()), true
}

// ProbeMeasurement states the newest sounding in the form that goes on the
// air, for a probe answer. False until one has arrived, and false for a
// sounding that cannot be stated honestly in that format — an unvalidated one,
// or one with no SNR. A station that cannot say what it heard says nothing.
//
// It is the newest sounding rather than one belonging to a named frame:
// nothing in the tree associates a sounding with the frame it came from yet.
// A probe arrives as a single transmission and is answered immediately, so in
// practice this is the PING's own measurement; where it is not, the payload
// carries the measured frame's own mode and geometry rather than the probe's,
// so it describes what it describes.
func (r *Radio) ProbeMeasurement() (probe.Measurement, bool) {
	r.pathMu.Lock()
	snd, ok := r.lastSnd, r.haveSnd
	r.pathMu.Unlock()
	if !ok {
		return probe.Measurement{}, false
	}
	m, ok := probe.Measure(snd)
	if !ok {
		return probe.Measurement{}, false
	}
	// State our own headroom alongside what we heard. Without it the far end
	// can be handed a shaped verdict produced by our overloaded input and has
	// no way to know — every other figure in the payload is relative to the
	// frame's own median, which is exactly what hides overload.
	m.InputPeak = r.peekPeak()
	return m, true
}

// Profiles is the catalogue a probe result is analysed against — the same
// table the passive report uses, so a recommendation from a probe and one from
// the window can only ever name the same set of profiles.
func (r *Radio) Profiles() []path.Profile { return pathCatalogue() }

// pathCatalogue hands the analyser the profile table as plain data, which is
// what keeps internal/path importing nothing from the modem. Rebuilt per call:
// three entries, and a cached copy would be one more thing that could go
// stale if the catalogue ever became dynamic.
func pathCatalogue() []path.Profile {
	var out []path.Profile
	for _, p := range ofdm.Profiles() {
		lo, hi, n := p.Carriers()
		out = append(out, path.Profile{
			Name: p.Name(), CarLo: lo, CarHi: hi,
			Carriers: n, DataCells: p.DataCarriers(),
		})
	}
	return out
}

// Bitrate reports the transmit mode and its nominal payload rate over one
// frame's airtime — what the TNC dialect's BITRATE means. The mode ladder
// sources it; a modem without a ladder reports under its waveform name.
//
// Asked from the host interface's goroutine while the session's may be
// stepping, so the name and the airtime are read under one hold of ladderMu:
// a mode from one rung with a rate from another describes nothing.
func (r *Radio) Bitrate() (mode string, bps int, ok bool) {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	mode = r.txModeLocked()
	if mode == "" {
		mode = r.modem.Name()
	}
	n := r.modem.MaxPayload()
	d := r.modem.FrameDuration(n)
	if n <= 0 || d <= 0 {
		return "", 0, false
	}
	return mode, int(float64(n*8) / d.Seconds()), true
}

// Busy reports whether the channel currently sounds occupied.
//
// A channel this station has never listened to counts as occupied. The latch
// below is only updated on transitions by the capture goroutine, and its zero
// value is "clear" — so between Start and the first captured chunk, carrier
// sense used to report a channel it had heard nothing of as free and would
// have let a transmission go out over whoever was already there. One chunk is
// 100 ms, which is small and is not nothing: it is the window right after
// startup, when a station is most likely to be asked to call someone.
//
// The squelch has always answered this correctly for itself; what was missing
// was that carrier sense read the latch and not the squelch. An explicitly
// configured BusyThreshold marks the squelch ready, so a deliberate override
// still bypasses measurement exactly as before.
//
// And a channel this station has stopped listening to counts as occupied: a
// reading older than readingStale allows is not a reading of the channel as
// it is now.
func (r *Radio) Busy() bool {
	busy, _ := r.carrierSense()
	return busy
}

// carrierSense is Busy with the reason: deaf says the answer is busy because
// there is no current reading of the channel, and not because one says so.
func (r *Radio) carrierSense() (busy, deaf bool) {
	if _, _, ready := r.sq.state(); !ready {
		return true, false
	}
	if r.readingStale() {
		return true, true
	}
	return r.busy.Load(), false
}

// busyReadingSlack is how much older than one chunk of audio the busy reading
// may be before carrier sense stops believing it.
//
// The reading is written once per captured chunk, after the receiver has
// been through that chunk, so on a station that is keeping up it is renewed
// every chunk period (100 ms) give or take how long the receiver took. That
// was measured on this tree's kept recordings, each replayed through a
// receiver of all three profiles a chunk at a time (TestProcessCallTiming,
// an M4 Pro with other work running, 2026-12-28): 100,077 calls, median
// 28 µs, 99.9 % of them within 104 ms, 53 over 200 ms, the longest 4.36 s on
// one recording of frames under mains hum. So a reading is trusted for its
// chunk and 200 ms more, 300 ms in all.
//
// A longer call is not an error to be allowed for. While the receiver is
// inside it nothing is listening, a station that came up in that time has
// not been heard, and busy is the true answer; the chunks that queued behind
// the call are judged as soon as it returns and the reading is current
// again. On a slower machine more calls pass the line and each costs a
// transmission the length of the call, which is the safe direction.
const busyReadingSlack = 200 * time.Millisecond

// afterKeyupSettle is how long after this station's own keyup what it hears
// is not yet taken for the channel: one second, both of audio judged and on
// the clock, unless a frame from another station is decoded sooner.
//
// The first audio delivered after an unkey says nothing about who is on the
// air. It was captured while the station was still keyed, or cut through by
// the unkey, and then the radio has to come back to receive: one radio of
// the bench pair could not hear for 0.60 to 0.70 s after its own audio ended,
// over 18 keyups (2026-09-25, see DefaultTXDelay). All of it sounds quiet,
// so a second transmission that waited for one chunk judged after the first
// found the channel clear and keyed over a station that had come up
// meanwhile. The second is that 0.70 s, the 0.1 s chunk the unkey falls in,
// and 0.2 s for the sound card's own delay, which has not been measured.
//
// It is not the most the pipeline can hold (audio.CaptureBacklog, 1.7 to
// 3.8 s). That is every buffer full, which is what a stall leaves, and the
// audio then comes in a burst: hence the clock beside the audio, so that a
// second of old audio handed over at once is not a second of listening. The
// audio is counted too, because the clock alone runs on through a stall.
//
// What it costs falls on a second transmission with nothing heard in
// between, because a decoded frame ends it: the receiver that found one is
// hearing the channel, and the reply to it goes when it always did. This
// station's own frame coming back is no such proof. In practice it is paid
// once each time a session changes direction, by the station that sends the
// last acknowledgement and then has data, or a DISC, of its own: over the
// simulator's cable those waited about 0.9 s where they had waited up to
// about 0.2, 6 of 87 transmissions in three runs each of three tests, while the
// acknowledgements waited as before (mean 0.12 s both ways, 21 of each).
//
// A radio that needs longer than this to hear again, or a sound card that
// holds back more, can still be keyed over a station it has not heard.
const afterKeyupSettle = time.Second

// readingStale reports whether carrier sense has no current reading of the
// channel: none since Start, none that counts since this station's own last
// keyup (afterKeyupSettle), or one older than its chunk and busyReadingSlack.
// A receiver that has fallen behind the audio takes no current ones; see
// noteJudged.
//
// The busy latch alone has no age. It is written by the capture loop and
// read by whoever wants to transmit, and it used to be read as it stood for
// as long as nothing rewrote it: a capture device that stopped delivering
// without closing its stream, or a receiver held up inside one call, left
// "clear" standing and the station keyed on a channel it was no longer
// listening to. The same went for a second transmission asked for straight
// after the station's own: chunks captured while keyed are not judged, so
// the reading was the one from before the first keyup, and a station that
// had come up during it was keyed over. Unmeasured is busy, as it is while
// the squelch is still learning its floor.
//
// What this cannot see: how old the audio in a chunk was when the device
// delivered it. The capture pipeline holds up to a few seconds (see
// captureBacklog), and a device that hands over one late chunk with nothing
// yet behind it is believed. Nor whether the audio is the channel at all: a
// device that goes on delivering silence gives current readings of nothing.
//
// Two radios are left as they were. One that was never started has no
// capture loop and nothing to grow old; only tests make one, with a
// BusyThreshold to stand in for the measured floor. And one whose audio is a
// recording (audio.Unclocked): a file is delivered in milliseconds and then
// ends, so by the clock its last chunk is out of date almost at once, while
// what it transmits goes to a file or nowhere. Its carrier sense reads the
// last thing the recording held, as it always has, which is what lets a
// station be run from files end to end.
func (r *Radio) readingStale() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.listening {
		return false
	}
	return r.judgedAt.IsZero() || r.now().Sub(r.judgedAt) > r.judgedSpan+busyReadingSlack
}

// noteJudged stamps the busy reading the capture loop has just taken from a
// chunk of n samples. unkeys is the count the loop read when it took the
// chunk: if a keyup of this station's own has ended since, the chunk was
// captured before or during it, and what it says is not a reading of the
// channel after it. decoded says it completed a frame from another station.
//
// behind says another chunk was already waiting when this one had been
// judged. Then this is not the newest thing the station has been given, and
// it gets no date: the next one, judged at once if the receiver was only held
// up for a moment, does. A receiver a little slower than the audio never gets
// there. Its queue stays full, chunks are lost in front of it, and it judges
// everything late, by up to 0.9 s with a queue of eight, and with each call
// short enough to pass the age limit its readings used to look current for as
// long as that lasted. Every backend here hands its chunks over through a
// buffered channel that its reader refills from the card's ring, so while
// the receiver is behind, the channel is not empty. After a stall there is a
// moment in which the reader has not yet moved the ring's next chunk up, and
// a chunk judged in it is dated although it is old; the next replaces it.
//
// Measured with a stand-in device on the clock, carrier sense asked about
// once a millisecond for 6 s: a receiver held to 150 and to 250 ms per 100 ms chunk
// has no current reading in 4801 of 4801 and 4794 of 4794 polls, where it had
// one in all of them, and an ordinary one has one in 4792 of 4792.
func (r *Radio) noteJudged(n int, unkeys uint64, decoded, behind bool) {
	span := time.Duration(n) * time.Second / time.Duration(r.modem.SampleRate())
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unkeys != unkeys {
		return
	}
	now := r.now()
	if r.settling {
		r.settled += span
		if !decoded && (r.settled < afterKeyupSettle || now.Sub(r.unkeyedAt) < afterKeyupSettle) {
			return
		}
		r.settling = false
	}
	if behind {
		return
	}
	r.judgedAt, r.judgedSpan = now, span
}

// captureStallTick is how often watchCapture looks.
const captureStallTick = time.Second

// captureGiveUp is how long a capture may deliver nothing before the radio
// says it is not coming back: five minutes.
//
// A stall can clear by itself, and a station that rode one out keeps its
// session and its host's connections, so the first thing done about one is
// to say so and wait (captureDeadline). But a station that waits for ever is
// deaf, does not transmit, and is running: unattended, nothing but one line
// in its log distinguishes it from a station on a quiet channel, and nothing
// will start it again. Five minutes is ten of the thirty-second waits a
// transmission gets before it is given up, far past anything a sound card
// does in passing, and by then any session has been torn down for want of
// its peer. Not measured on a device: no interface has been seen to stall
// and return, or to stall at all after its first chunk.
const captureGiveUp = 5 * time.Minute

// CaptureStalled returns a channel that is closed when the capture device has
// delivered no audio for captureGiveUp with its stream still open. The radio
// itself only stops transmitting; whoever runs the station should stop it, as
// it does when the capture ends (CaptureErr), so that a supervisor sees a
// failure and starts it again on a freshly opened device.
func (r *Radio) CaptureStalled() <-chan struct{} { return r.stalled }

// watchCapture tells the operator, once, when the capture device has stopped
// delivering audio without closing its stream, and once more when it starts
// again.
//
// Carrier sense reads busy from busyReadingSlack on, so a station in this
// state does not transmit; every send waits out carrierSenseLimit and fails,
// saying why. But a station that is deaf and mute and says nothing looks
// like a quiet channel, to its operator and in its log, and the sends' own
// errors only appear when something asks it to transmit. So the fault is
// named here, after captureDeadline of nothing, the same patience the first
// chunk gets.
//
// It is the wait for the device that is timed, not the time since the last
// chunk: a receiver that spends seconds inside one call has not lost its
// device, and the device is not to be blamed for it. A capture that never
// delivered anything is named by the first-chunk watchdog, whose advice is for
// that case, and is given up here at captureGiveUp like any other: a station
// brought up at boot on a wedged interface is as deaf, and as unattended, as
// one whose interface wedged later.
func (r *Radio) watchCapture(ctx context.Context) {
	tick := time.NewTicker(r.stallTick)
	defer tick.Stop()
	told := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		r.stallLooks.Add(1)
		if r.captureEnded.Load() {
			return
		}
		r.mu.Lock()
		since, heard := r.waitingSince, r.heardAny
		r.mu.Unlock()
		var silent time.Duration
		if !since.IsZero() {
			silent = r.now().Sub(since)
		}
		if silent > captureGiveUp {
			r.log.Error("the capture device has delivered no audio for "+
				silent.Round(time.Second).String()+" and is taken to be gone: this station "+
				"can neither hear nor transmit",
				"device", r.dev.String())
			close(r.stalled)
			return
		}
		switch {
		case !heard:
			// Said already, by the first-chunk watchdog.
		case silent > captureDeadline && !told:
			told = true
			r.log.Error("the capture device has stopped delivering audio: nothing for "+
				silent.Round(time.Second).String()+". This station cannot hear the channel, "+
				"so it will not transmit until audio arrives again. Check the audio interface "+
				"and its cable; if nothing comes back, re-seat it and restart the station",
				"device", r.dev.String())
		case silent <= captureDeadline && told:
			told = false
			r.log.Warn("the capture device is delivering audio again; carrier sense has a "+
				"reading of the channel and the station can transmit",
				"device", r.dev.String())
		}
	}
}

// Squelch reports the measured noise floor, the threshold derived from it, and
// whether enough has been heard to trust them. Worth logging at startup: a
// station whose floor is far from what the operator expects has an audio
// problem, and this is where it shows.
func (r *Radio) Squelch() (floor, threshold float64, ready bool) { return r.sq.state() }

// SetBusyHandler registers a callback invoked when channel occupancy changes.
func (r *Radio) SetBusyHandler(f func(bool)) { r.onBusy = f }

// Level exposes the most recent receive level for status reporting.
func (r *Radio) Level() float64 { return math.Float64frombits(r.level.Load()) }

// PeakLevel returns the loudest level heard since the last call and starts a
// fresh measurement. This is the number to set receive gain by: it is the one
// that saw the signal rather than the gaps between transmissions, or the
// switching clicks at their edges (see peakMeter).
func (r *Radio) PeakLevel() float64 { return math.Float64frombits(r.peak.Swap(0)) }

// peekPeak reads the peak hold without resetting it, which PeakLevel cannot
// do: the status line owns that reset, and a second consumer that also reset
// it would leave whichever ran second reporting silence.
func (r *Radio) peekPeak() float64 { return math.Float64frombits(r.peak.Load()) }

// observePeak raises the peak hold. Only the capture goroutine calls this, but
// PeakLevel resets it from another, so the update is a compare-and-swap loop
// rather than a load and a store.
func (r *Radio) observePeak(lvl float64) {
	for {
		old := r.peak.Load()
		if lvl <= math.Float64frombits(old) {
			return
		}
		if r.peak.CompareAndSwap(old, math.Float64bits(lvl)) {
			return
		}
	}
}

// MonitorOnly reports whether this station is permanently receive-only.
func (r *Radio) MonitorOnly() bool { return r.cfg.Monitor }

// Send transmits one frame, waiting for a clear channel first.
func (r *Radio) Send(ctx context.Context, payload []byte) error {
	// Checked before anything else, and before the keyer or the audio device is
	// touched at all: this is the interlock, so it has to be the first thing
	// that happens on the transmit path.
	if r.cfg.Monitor {
		return ErrMonitorOnly
	}
	return r.SendBatch(ctx, [][]byte{payload})
}

// SendBatch puts several frames on the air in a single transmission.
//
// One carrier-sense check, one key-up, one TXDelay and one unkey for the whole
// group. That is the entire point: on a half-duplex link the turnaround costs
// more than the frame does, and a link layer that waits for an acknowledgement
// after every frame pays it twice per frame.
//
// The frames are separated by a short silence rather than run together. A
// receiver finds a transmission by its energy, so back-to-back frames with no
// gap read as one long burst and only the first is decoded; a gap comfortably
// longer than the demodulator's own gap-closing window keeps them separate.
func (r *Radio) SendBatch(ctx context.Context, payloads [][]byte) error {
	return r.sendBatch(ctx, payloads, nil)
}

// SendBatchAt is SendBatch with a rung named for each frame: modes[i] is the
// rung frame i goes out at, "" for the current transmit rung. A named rung must
// be on the ladder and at or below the current rung; anything else refuses the
// whole transmission before the transmitter is keyed, because a per-frame rung
// exists to be more robust than the one rate control chose and never less —
// one above it could pass the operator's ceiling.
//
// Legal on the wire without either end agreeing to it: transmit mode is a
// per-frame choice (SPEC §30.9.1), every frame's header names its own mode, and
// a receiver sizes each burst of a batch from that header (§20.8.8), so a
// transmission mixing rungs decodes exactly as one that does not. The session
// uses it for the one frame of a group whose loss costs a silence rather than
// a selective reject — the poll — and for repeats of frames already lost.
func (r *Radio) SendBatchAt(ctx context.Context, payloads [][]byte, modes []string) error {
	if modes != nil && len(modes) != len(payloads) {
		return fmt.Errorf("radio: %d rungs named for %d frames", len(modes), len(payloads))
	}
	return r.sendBatch(ctx, payloads, modes)
}

// SendBatchAfterWait is SendBatch for a transmission whose frames must state
// how long this station waited for the channel.
//
// The frames are built after carrier sense has succeeded and before the
// transmitter is keyed, which is the only order in which such a figure can be
// true: measured after the transmission it would describe the previous one, and
// measured before the wait it would be zero. PONG octet 10 is the only field in
// the tree that needs this, and it needs it because a slow answer must be
// attributable — channel congestion is not a broken radio.
//
// Everything else is unchanged and is not restated here: the monitor
// interlock, the transmit-time cap, the PTT guard and carrier sense itself are
// all the same code the ordinary path uses.
func (r *Radio) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	if r.cfg.Monitor {
		return ErrMonitorOnly
	}
	cuts := r.cutCount()
	waited, err := r.waitForClearChannel(ctx)
	if err != nil {
		return err
	}
	payloads, err := build(waited)
	if err != nil {
		return err
	}
	if len(payloads) == 0 {
		return nil
	}
	return r.keyAndPlay(payloads, nil, waited, cuts)
}

func (r *Radio) sendBatch(ctx context.Context, payloads [][]byte, modes []string) error {
	if len(payloads) == 0 {
		return nil
	}
	if r.cfg.Monitor {
		return ErrMonitorOnly
	}
	// The cap is checked before carrier sense, not after: a batch that can
	// never be transmitted should be refused at once rather than after up to
	// thirty seconds of politely waiting for a channel it will not use. A
	// frame named at a lower rung is modulated at it here, so its longer
	// airtime is inside the figure the cap judges.
	if _, d, err := r.modulate(payloads, modes); err != nil {
		return err
	} else if r.cfg.MaxTransmit > 0 && d+r.extraLead() > r.cfg.MaxTransmit {
		return fmt.Errorf("radio: %d frames would transmit for %s, over the %s limit",
			len(payloads), (d + r.extraLead()).Round(time.Millisecond), r.cfg.MaxTransmit)
	}
	cuts := r.cutCount()
	waited, err := r.waitForClearChannel(ctx)
	if err != nil {
		return err
	}
	return r.keyAndPlay(payloads, modes, waited, cuts)
}

// modulate renders a batch as one transmission's audio, with the inter-frame
// gaps in place, and reports how long it will occupy the channel. modes names
// a rung per frame as SendBatchAt describes; nil puts every frame at the
// current one.
func (r *Radio) modulate(payloads [][]byte, modes []string) ([]int16, time.Duration, error) {
	gap := make([]int16, r.modem.SampleRate()*int(r.cfg.InterFrameGap/time.Millisecond)/1000)
	var samples []int16
	for i, payload := range payloads {
		var s []int16
		err := r.atRung(rungOf(modes, i), func() (err error) {
			s, err = r.modem.Modulate(payload)
			return err
		})
		if err != nil {
			return nil, 0, err
		}
		if i > 0 {
			samples = append(samples, gap...)
		}
		samples = append(samples, s...)
	}
	// The limit is on the transmission, not on the frame, so it has to be
	// checked against the whole batch — otherwise a window of frames each
	// inside the limit adds up to a transmission that is not.
	d := time.Duration(float64(len(samples)) / float64(r.modem.SampleRate()) * float64(time.Second))
	return samples, d, nil
}

// noteOwnTransmission records the loudest thing heard during our own keyup.
//
// Called from the capture goroutine, which owns the receiver; the figure is
// read back by the transmit path once the keyup ends.
func (r *Radio) noteOwnTransmission(chunk []int16) {
	var pk float64
	for _, s := range chunk {
		if a := math.Abs(float64(s)); a > pk {
			pk = a
		}
	}
	r.mu.Lock()
	r.ownSum += pk / 32768
	r.ownN++
	r.mu.Unlock()
}

// noteIdle folds one not-transmitting chunk into the idle average this
// station compares its keyups against.
func (r *Radio) noteIdle(level float64) {
	if level <= 0 {
		return
	}
	r.mu.Lock()
	if r.idleMean == 0 {
		r.idleMean = level
	} else {
		r.idleMean = 0.05*level + 0.95*r.idleMean
	}
	r.mu.Unlock()
}

// verifyTransmission asks whether the transmission that just ended left any
// trace on this station's own receiver. keyup is how long the transmitter
// was keyed, from keydown to unkey.
//
// Nothing is concluded from a keyup shorter than the capture's backlog (the
// depth the audio device reports for itself, or the worst case New assumes
// for one that cannot say): the
// pipeline may still be delivering audio captured before the keydown for
// that long after it, and a keyup inside that stretch is measured mostly on
// pre-keyup audio. An idle channel sounds idle whether the radio keyed or
// not, so the comparison would accuse a healthy station of a fault the
// pre-keyup audio cannot rule out. Such a keyup contributes nothing — the run
// neither grows nor resets, because it is inconclusive rather than silent —
// and the fault the check exists for, a transmitter that never keys, still
// reads silent on every keyup longer than the backlog, which is what a data
// transmission always is.
//
// Advisory, never an interlock. It cannot prove a transmission happened —
// interfaces differ in what they do to the capture side while keyed — but it
// can notice the one case that is otherwise silent, where the channel sounded
// exactly as idle during our keyup as it does between them. The warning needs
// a run of them, because one is a coincidence and a station on a quiet bench
// should not be told its radio is broken the first time a level lands near
// the floor.
func (r *Radio) verifyTransmission(keyup time.Duration) {
	r.mu.Lock()
	heard, n, idle := r.ownSum, r.ownN, r.idleMean
	r.ownSum, r.ownN = 0, 0
	backlog := r.captureBacklog
	r.mu.Unlock()
	// The device's own figure where it has one, in either direction: a
	// shallower pipeline makes shorter keyups conclusive, and a deeper one
	// (a recorder in front of CoreAudio holds more than the fallback) keeps
	// a keyup the fallback would have judged on pre-keyup audio out of the
	// run. Asked here and not in New, because a backend may not know until
	// its stream is open: ALSA learns its ring from the driver in Capture,
	// the recorder its chunk size from the first chunk.
	if d, known := audio.CaptureBacklog(r.dev); known {
		backlog = d
	}
	if keyup < backlog || n == 0 || idle <= 0 {
		return
	}
	heard /= float64(n)
	// Within 3 dB of the idle floor in either direction: neither the loud
	// leakage of a real transmission nor the deep quieting of our own
	// carrier, but the channel carrying on as though nothing was sent.
	if math.Abs(20*math.Log10(heard/idle)) > 3 {
		r.mu.Lock()
		r.silentKeyups = 0
		r.mu.Unlock()
		return
	}
	r.mu.Lock()
	r.silentKeyups++
	runLen := r.silentKeyups
	r.mu.Unlock()
	if runLen == silentKeyupsBeforeWarning {
		r.log.Warn("this station may not be getting on the air: during the last "+
			"few transmissions its own receiver heard the channel exactly as it "+
			"sounds when idle, where a working transmission reads loud and even "+
			"an unmodulated carrier reads far quieter. Check the PTT wiring, the "+
			"interface and the radio — the modem cannot tell the difference and "+
			"will keep reporting a degrading link",
			"keyups", runLen, "heard_dBFS", fmt.Sprintf("%.1f", dBFS(heard)),
			"idle_dBFS", fmt.Sprintf("%.1f", dBFS(idle)))
	}
}

// silentKeyupsBeforeWarning is how many transmissions in a row must leave no
// trace before the operator is told. Three, because the bench's failures come
// in runs of five and six while an isolated one is well within what an
// interface may do on any given keyup.
const silentKeyupsBeforeWarning = 3

// echoWindowSeconds is how much CAPTURED AUDIO after unkey may still hold this
// station's own transmission, coming out of the buffer.
//
// Seconds of audio, counted in delivered samples — not seconds on the clock.
// That distinction is the whole of it. The quantity being bounded is a buffer
// depth, and a buffer drains at the sample rate no matter what the machine is
// doing. Wall time does not: when the host falls behind, the backlog grows and
// the clock runs on, so a wall-clock window expires early in exactly the
// circumstance that produced the deep backlog it was meant to cover.
//
// This was written as a wall-clock deadline first, and it passed. Running the
// same test under -race — which slows everything and changes no audio — put it
// straight back to acknowledging its own transmissions. A loaded Raspberry Pi
// is the same experiment with worse consequences.
//
// Three seconds, and the number was chosen as a ceiling on the deepest buffer
// any backend here can hand over — not a tuned value. Nothing about a link
// changes it, and no length performs better; it either covers the hardware or
// it does not. It covers ALSA with the eight periods asked for, winmm and
// CoreAudio each alone; CoreAudio with -record is deeper and is covered by
// its own figure (echoWindow), and exec/sox cannot be bounded: see below.
//
// The arithmetic, per backend, is the ring plus the tail every one of them
// shares: the eight-deep Go channel (alsa_linux.go, coreaudio_darwin.go,
// winmm_windows.go and exec.go all make it of audio.captureQueue chunks) and
// the one chunk its reader has taken from the device and is waiting to send.
// Earlier versions of this comment counted only the ring, and then the ring
// and the channel without the chunk in hand or CoreAudio's queue buffers, and
// so understated every platform. At the default 100 ms chunk, as
// audio.CaptureBacklog reports it:
//
//	ALSA      8 periods + 8 + 1 chunks = 1.7 s   and bounded, see below
//	winmm     8 buffers + 8 + 1 chunks = 1.7 s
//	CoreAudio 16 ring + 4 queue buffers + 8 + 1 chunks = 2.9 s
//	-record   its own channel and chunk in hand on top: + 0.9 s
//	exec/sox  arecord's own buffer + a pipe + 8 + 1 chunks = not knowable from here
//
// ALSA's figure is for the eight periods asked for; a card that refuses them
// gets the driver's own ring, which can be deeper.
//
// ALSA is bounded by construction rather than by luck: openPCM sets
// stopThreshold to the buffer size, so an overrun stops the stream and the
// samples are destroyed with a logged EPIPE instead of being delivered late.
// Audio older than the ring therefore cannot arrive at all on Linux. CoreAudio
// does the opposite — its ring drops its oldest chunk and keeps running — so
// stale audio DOES arrive there, and 2.9 s is reachable. That platform, not
// the one this was developed on, is what sets the constant.
//
// With -record on CoreAudio the ceiling is 3.8 s, which is more than this
// constant, and 3.4 to 3.5 s was measured there with a stalled reader
// (internal/audio's depth test, open-task pass 2026-12-27, T116). So this is
// the least the window is and no longer all of it: echoWindow takes the
// device's own figure where that is deeper.
//
// The cost of being generous is near zero, which is why the deepest backend
// wins rather than the commonest. keyAndPlay truncates the ledger at the start
// of the next keyup, so during an exchange it lives one turnaround however
// large this is; the budget only runs while the station is waiting for a reply.
//
// A peer's reply CAN land inside it, and that is worth stating plainly rather
// than assuming away. The earliest a peer can answer is its own turnaround
// plus its TXDelay, which ships at 500 ms — inside 800 ms of ring. So the
// window that covers our own echo necessarily overlaps the window a reply
// arrives in, and no choice of length separates them. The overlap is a
// property of the hardware, not of this constant.
//
// What limits the damage is that the test is byte equality against frames this
// station really did transmit, and a match is consumed. Session frames carry
// no callsign — only a session identifier and an acknowledgement number — so
// two stations that have received the same number of frames encode an
// identical acknowledgement, and that is the one frame of a peer's this can
// swallow. Over 124 such discards in the link simulator the frame arrived
// 0.2 to 1.1 s after the unkey, so no window that covers a sound card avoids
// them (internal/link TestCollisionAtShippedDefaults, 2026-12-27).
//
// It was taken to cost a retransmission, which ARQ already owes. It cost the
// session: the two ends send that acknowledgement only when both have just
// sent data over each other, and the retransmissions that followed repeated
// the acknowledgement from before the collision until the retry budget ran
// out. They now state the current one (arq's sendChunks), which is what makes
// the sentence above true.
//
// That is the trade, and it is not close: the alternative is a station
// acknowledging its own data and reporting a transfer as delivered that never
// left the room.
const echoWindowSeconds = 3

// echoWindowCeiling bounds what a device's own figure can make of the window.
// The deepest pipeline in this tree holds 3.8 s; a report of more than ten is
// likelier a fault in the report than a buffer, and the window is also how
// long a peer's acknowledgement that happens to equal ours can be discarded.
//
// Ten seconds is a judgement and not a measurement, and it is longer than
// arq's acknowledgement timeout (4 s). Nothing in the tree reports more than
// that timeout, so today a window never reaches a peer's retransmission. A
// backend that did would let one be discarded too, when it is byte for byte
// this station's last frame: both ends sending the same payload under the
// same sequence number. The day a deeper backend is added is the day to set
// this ceiling against that timeout.
const echoWindowCeiling = 10 * time.Second

// echoWindow is how much captured audio after this unkey may still hold the
// transmission: the device's own depth where it knows one deeper than
// echoWindowSeconds, never less than that and never more than
// echoWindowCeiling.
//
// Only ever deeper. A shallower pipeline could have a shorter window, and
// verifyTransmission does take the shallower figure, but the two errors do not
// cost the same here: a window too long discards at most a peer's frame that
// is byte for byte one this station sent in its last transmission (see
// echoWindowSeconds for which frame that can be), while a window too short
// lets a station acknowledge its own data. A depth is also a
// ceiling worked out from a backend's geometry, and ALSA's is the ring that
// was asked for unless the driver said otherwise; the floor is there for the
// day one of them is wrong.
//
// Asked at each unkey and not in New, for the reason verifyTransmission gives:
// ALSA does not know its ring until the stream is open, nor the recorder its
// chunk until the first one.
func (r *Radio) echoWindow() time.Duration {
	w := echoWindowSeconds * time.Second
	if d, known := audio.CaptureBacklog(r.dev); known && d > w {
		w = min(d, echoWindowCeiling)
	}
	return w
}

// armEcho starts the post-unkey budget, in samples of captured audio.
func (r *Radio) armEcho() {
	left := int(r.echoWindow() * time.Duration(r.modem.SampleRate()) / time.Second)
	r.echoMu.Lock()
	r.echoLeft = left
	r.echoMu.Unlock()
}

// drainEcho spends n captured samples of the post-unkey budget. The capture
// goroutine calls it once per chunk it did not discard as our own keyup.
func (r *Radio) drainEcho(n int) {
	r.echoMu.Lock()
	defer r.echoMu.Unlock()
	if r.echoLeft <= 0 {
		return
	}
	r.echoLeft -= n
	if r.echoLeft <= 0 {
		r.echoLeft = 0
		r.echo = r.echo[:0]
	}
}

// ownEcho reports whether a demodulated frame is this station's own
// transmission, heard through its own receiver, and consumes the match.
//
// See the echo fields on Radio for why this is needed and why byte equality is
// the right test.
func (r *Radio) ownEcho(f []byte) bool {
	r.echoMu.Lock()
	defer r.echoMu.Unlock()
	if len(r.echo) == 0 {
		return false
	}
	if r.echoLeft <= 0 {
		// Past the buffer's reach, so anything arriving now came off the air.
		r.echo = r.echo[:0]
		return false
	}
	for i, sent := range r.echo {
		if !bytes.Equal(sent, f) {
			continue
		}
		r.echo = append(r.echo[:i], r.echo[i+1:]...)
		if !r.echoWarned {
			r.echoWarned = true
			// Worth saying once. The frame is discarded correctly from here
			// on, but a station that can hear itself is spending part of
			// every turnaround listening to its own transmitter, and on an
			// interface that leaks this much the operator usually wants to
			// know.
			r.log.Warn("this station demodulated its own transmission: audio "+
				"recorded while keyed is arriving after unkey and the transmit "+
				"side is leaking into the receive side. The frame was discarded "+
				"rather than treated as a peer's, so the link is correct, but "+
				"check the interface wiring and the receive gain",
				"bytes", len(f))
		}
		return true
	}
	return false
}

// MaxLeadTime bounds the lead-in SetLeadTime will grant. The lead is
// unmodulated carrier: it exists to cover the far radio's return to receive
// after its own transmission, which is a fraction of a second on the radios
// measured (0.65 s from the end of its audio on the slowest, 2026-09-25,
// most of it a carrier tail). A lead past this is not a turnaround any radio
// has; it is dead air on a shared channel. Exported because the command
// refuses a -txdelay past it, on the same argument.
const MaxLeadTime = 2 * time.Second

// LeadTime reports the carrier currently held between keying and modulation.
func (r *Radio) LeadTime() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lead
}

// SetLeadTime sets the carrier held between keying and modulation and returns
// the value that took effect. It is clamped to [Config.TXDelay, MaxLeadTime]:
// never shorter than the operator configured, never an unbounded carrier. A
// zero argument therefore restores the configured TXDelay. It takes effect
// from the next keyup; one already in progress keeps the lead it started with.
func (r *Radio) SetLeadTime(d time.Duration) time.Duration {
	lo, hi := r.cfg.TXDelay, max(MaxLeadTime, r.cfg.TXDelay)
	d = min(max(d, lo), hi)
	r.mu.Lock()
	r.lead = d
	r.mu.Unlock()
	return d
}

// extraLead is the lead beyond the configured TXDelay: the part the session
// added. The transmit cap counts it, so a lengthened lead can never carry a
// keyup further past MaxTransmit than the configured TXDelay always has —
// which the cap has never counted, and which is left exactly as it was.
func (r *Radio) extraLead() time.Duration {
	if l := r.LeadTime(); l > r.cfg.TXDelay {
		return l - r.cfg.TXDelay
	}
	return 0
}

// TxRungIndex reports the rung the next transmission goes out at, counted up
// from the most robust (0). ok is false for a modem without a ladder.
func (r *Radio) TxRungIndex() (int, bool) {
	ix, ok := r.modem.(modeIndexer)
	if !ok {
		return 0, false
	}
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	return ix.TxModeIndex(), true
}

// RxRungIndex reports the rung the far station's most recent frame decoded
// at: what its signal demonstrably reaches this receiver at. ok is false
// before anything has decoded, or for a modem without a ladder.
func (r *Radio) RxRungIndex() (int, bool) {
	ix, ok := r.modem.(modeIndexer)
	if !ok {
		return 0, false
	}
	r.pathMu.Lock()
	rxMode := r.rxMode
	r.pathMu.Unlock()
	if rxMode == "" {
		return 0, false
	}
	return ix.ModeIndex(rxMode)
}

// AckRungIndex reports the rung the next acknowledgement goes out at: the
// transmit rung, capped at RxRungIndex exactly as AtRxCappedRung will cap it.
// This, not the transmit rung, is the rung a far station failed to hear when
// an acknowledgement goes missing.
func (r *Radio) AckRungIndex() (int, bool) {
	idx, ok := r.TxRungIndex()
	if !ok {
		return 0, false
	}
	if _, ladder := r.modem.(modeLadder); !ladder {
		return idx, true // AtRxCappedRung cannot step it
	}
	if rx, ok := r.RxRungIndex(); ok && rx < idx {
		idx = rx
	}
	return idx, true
}

// Keyups counts the transmissions that got as far as the key: past the
// monitor interlock, carrier sense and the transmit-time limit. A transmission
// refused by any of those leaves it where it was, and that is its use: a
// caller that reads it before and after a failed send knows whether the
// failure left the channel untouched. It errs towards counting. The key
// failing, or the audio after it, is counted, because by then the
// transmitter may have been on the air.
func (r *Radio) Keyups() uint64 { return r.keyups.Load() }

// ErrTransmissionCut is what a send returns when CutTransmission ended it:
// whatever was on the air stopped part way, and a frame of it that had not
// gone out in full was not sent.
var ErrTransmissionCut = errors.New("radio: the transmission was cut short because the station was told to stop")

// CutTransmission releases the transmitter now, if this station is
// transmitting, and fails the send that was in progress with
// ErrTransmissionCut. A send that had already been let through by carrier
// sense and had not keyed yet does not key. Sends begun after it are
// untouched, so a station that is stopping still sends its DISC and its
// identification.
//
// It is for the moment the station is told to stop: Ctrl-C, a service
// manager's SIGTERM, a lost terminal. That used to reach a transmission in
// progress only when it ended by itself, and a group of long frames runs to
// -max-transmit, a minute by default: the radio stayed keyed, sending, for
// up to that long after its operator had asked it to stop. The orderly
// shutdown was never in doubt; what it waited for was.
//
// What it does not do is stop the audio. The sound card is still playing
// what it was handed, into a radio that is no longer keyed, and the send
// returns when that ends: Play has no way to be interrupted on any backend.
// So the shutdown that follows can still wait out the rest of the
// transmission's length. It waits unkeyed.
//
// Unless the radio keys from the audio. With -ptt none there is no line to
// release, the keyer's Unkey does nothing, and a VOX radio goes on
// transmitting for as long as the audio plays: for that station this changes
// nothing, and a stop still takes up to -max-transmit to leave the air.
//
// A keyer that is inside Key when this is called is let finish: the release
// follows it. A serial or GPIO line takes no time to speak of; a rigctld
// slow to answer takes up to internal/rig's timeout, 3 s, and one that does
// not answer longer, in the releases a failed key is followed by.
//
// Safe from any goroutine, any number of times, and with nothing being
// transmitted, when it only moves the count.
func (r *Radio) CutTransmission() {
	r.mu.Lock()
	r.cuts++
	cut := r.cutCh
	r.cutCh = nil
	r.mu.Unlock()
	if cut == nil {
		return
	}
	// Closed before the key's lock is asked for: a transmission that has
	// not keyed yet either sees this under that lock and does not key, or
	// keyed before we get the lock and is released by the line below.
	close(cut)
	r.keyMu.Lock()
	err := r.key.Unkey()
	r.keyMu.Unlock()
	if err != nil {
		r.log.Error("the transmitter could not be released when the station was told to stop: "+
			"check the radio, it may still be keyed",
			"ptt", r.key.String(), "err", err)
		return
	}
	r.log.Info("transmission cut short: the transmitter was released because the station was told to stop")
}

// cutCount is the number of CutTransmission calls so far. A send reads it
// before it waits for the channel and hands it to keyAndPlay, which refuses
// to key if it has moved: the send was asked for before the stop.
func (r *Radio) cutCount() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cuts
}

// TransmitterLost returns a channel that is closed when the PTT guard has
// given up releasing the transmitter and will not key again
// (ptt.ErrTransmitterLost). From then on every send fails, so whoever runs
// the station should stop it: see ptt.Guarded.LostNotify. Nil, which is
// never ready, for a keyer that cannot latch.
func (r *Radio) TransmitterLost() <-chan struct{} { return ptt.LostNotify(r.key) }

// keyAndPlay is everything after carrier sense: modulate, check the
// transmit-time cap, key, play, unkey. Carrier sense is the caller's, because
// the three call sites differ in exactly that and in nothing else. cuts is
// cutCount as the caller read it before its carrier sense.
func (r *Radio) keyAndPlay(payloads [][]byte, modes []string, waited time.Duration, cuts uint64) (err error) {
	samples, d, err := r.modulate(payloads, modes)
	if err != nil {
		return err
	}
	if r.cfg.MaxTransmit > 0 && d+r.extraLead() > r.cfg.MaxTransmit {
		return fmt.Errorf("radio: %d frames would transmit for %s, over the %s limit",
			len(payloads), (d + r.extraLead()).Round(time.Millisecond), r.cfg.MaxTransmit)
	}

	r.mu.Lock()
	if r.cuts != cuts {
		// The station was told to stop while this send waited for the
		// channel or was being modulated. Nothing has been touched: not the
		// keyer, not the count of keyups, not the host's PTT line.
		r.mu.Unlock()
		return ErrTransmissionCut
	}
	r.transmitting = true
	cut := make(chan struct{})
	r.cutCh = cut
	lead := r.lead
	r.mu.Unlock()
	wasCut := func() bool {
		select {
		case <-cut:
			return true
		default:
			return false
		}
	}
	// A guard that has latched refuses the key below without touching the
	// transmitter. The host is told PTT ON and PTT OFF around a keyup, and
	// used to be told them around that refusal too: a client watching a
	// station that could no longer transmit saw it key and unkey for every
	// frame it was asked to send. The release in the deferred block still
	// runs, because it is the one attempt a latched guard still makes.
	latched := ptt.Lost(r.key)
	r.echoMu.Lock()
	// Copied, not referenced. A window is four frames of a few hundred bytes,
	// so the cost is nothing, and it means this cannot quietly stop working if
	// a caller ever starts reusing the buffers it hands down.
	r.echo = r.echo[:0]
	for _, p := range payloads {
		r.echo = append(r.echo, append([]byte(nil), p...))
	}
	r.echoMu.Unlock()
	// Counted before the key is touched, so a keyer that fails part-way is
	// counted as a keyup: see Keyups.
	r.keyups.Add(1)
	if r.onPTT != nil && !latched {
		r.onPTT(true)
	}

	// keyed is whether the keyer accepted the key. The release below runs
	// either way; what a release that needed a reopen means depends on it.
	keyed := false
	defer func() {
		time.Sleep(r.cfg.TXTail)
		// Whatever happened above, including a key or a playback that
		// failed: a key that returned an error may still have keyed.
		//
		// The release's own error used to be discarded here, so a radio that
		// may still be transmitting showed in the log as an ordinary
		// transmission and the send returned nil. The guard's latch refuses
		// the next key, but that is the next transmission's news.
		// Under the lock CutTransmission's release takes, so the two are
		// never inside the keyer together. After a cut this one finds the
		// line already released.
		r.keyMu.Lock()
		uerr := r.key.Unkey()
		r.keyMu.Unlock()
		if uerr != nil {
			r.log.Error("the transmitter could not be released after this transmission: "+
				"check the radio, it may still be keyed",
				"ptt", r.key.String(), "err", uerr)
			switch {
			case err == nil:
				err = fmt.Errorf("radio: releasing transmitter: %w", uerr)
			case !errors.Is(err, ptt.ErrTransmitterLost):
				// A key that failed and could not be released has already
				// said so through the guard; once is enough.
				err = fmt.Errorf("%w; and releasing transmitter: %w", err, uerr)
			}
		}
		r.mu.Lock()
		r.transmitting = false
		r.cutCh = nil
		// The reading carrier sense holds is from before this keyup, and a
		// station that came up during it is not in it. The next transmission
		// waits until the receiver is hearing again; see afterKeyupSettle.
		r.unkeys++
		r.judgedAt = time.Time{}
		r.unkeyedAt, r.settling, r.settled = r.now(), true, 0
		// A release that went through only after the keyer reopened its
		// device is a success to everything above it, so the count is read
		// here or the station log shows an ordinary transmission.
		recovered := ptt.Recovered(r.key)
		rose := recovered > r.pttRecovered
		r.pttRecovered = recovered
		r.mu.Unlock()
		switch {
		case rose && errors.Is(err, ptt.ErrTransmitterLost):
			// The guard had latched, in an earlier transmission or on this
			// one's failed key, and the one attempt each later release
			// makes found the device back. Asked first: this key failed
			// too, but the transmitter behind it may have been keyed since
			// the release that could not get through.
			r.log.Warn("a transmitter that could not be released earlier has now been released, "+
				"on its PTT device reopened: it may have been keyed until now. The station "+
				"does not key again until it is restarted",
				"ptt", r.key.String(), "recovered_releases", recovered)
		case rose && keyed:
			r.log.Warn("the PTT interface dropped while the transmitter was keyed and came back: "+
				"this transmission was released only after its device was reopened. RF from the "+
				"station's own transmission getting into the interface cable is the usual cause, "+
				"and the next drop may be the one the device does not return from",
				"ptt", r.key.String(), "recovered_releases", recovered)
		case rose:
			// The key failed on the device and not on the latch, so the
			// device was already gone when this transmission began, and
			// the reopen was the release a failed key gets. Nothing was
			// keyed as far as the keyer knows and no audio was played, so
			// the sentence above would be untrue.
			r.log.Warn("the PTT interface had dropped before this transmission was keyed: "+
				"the key failed, the device was reopened and released, and nothing was sent",
				"ptt", r.key.String(), "recovered_releases", recovered)
		}
		r.armEcho()
		// Keydown to unkey, a hair under (the key write itself takes a
		// moment): the safe direction, an inconclusive keyup is skipped,
		// never counted. A transmission that was cut was unkeyed for part
		// of what the receiver heard of it, so it is given no length and
		// judged on nothing.
		keyup := d + lead + r.cfg.TXTail
		if wasCut() {
			keyup = 0
		}
		r.verifyTransmission(keyup)
		// Our own transmission has polluted the demodulator's state. Ask the
		// capture goroutine to clear it rather than reaching into the receiver
		// from here, so the demodulator keeps a single owner.
		r.resetWant.Store(true)
		if r.onPTT != nil && !latched {
			r.onPTT(false)
		}
	}()

	// The check and the key are one step as far as CutTransmission is
	// concerned: see there.
	r.keyMu.Lock()
	if wasCut() {
		r.keyMu.Unlock()
		return ErrTransmissionCut
	}
	kerr := r.key.Key()
	r.keyMu.Unlock()
	if kerr != nil {
		return fmt.Errorf("radio: keying transmitter: %w", kerr)
	}
	keyed = true
	select {
	case <-time.After(lead):
	case <-cut:
		return ErrTransmissionCut
	}
	total := 0
	for _, p := range payloads {
		total += len(p)
	}
	attrs := []any{"frames", len(payloads), "bytes", total,
		"airtime", d.Round(time.Millisecond),
		"channel_wait", waited.Round(time.Millisecond)}
	if modes != nil {
		// Only for a batch that names rungs, so every other transmission logs
		// the line it always has and the bench harnesses' parsers see no
		// change. Offline analysis needs it: which frame of a group went at
		// which rung is otherwise invisible from the sender's side.
		rungs := make([]string, len(payloads))
		for i := range rungs {
			if rungs[i] = rungOf(modes, i); rungs[i] == "" {
				rungs[i] = r.TxMode()
			}
		}
		attrs = append(attrs, "rungs", strings.Join(rungs, ","))
	}
	r.log.Debug("transmitting", attrs...)
	perr := r.dev.Play(applyTXGain(samples, r.cfg.TXGainDB))
	if wasCut() {
		// Whatever Play says, the transmitter was released under it: the
		// frames did not all go out, and the sender must not count them as
		// sent.
		return ErrTransmissionCut
	}
	return perr
}

// applyTXGain scales samples by a decibel figure, saturating rather than
// wrapping: a sample pushed past full scale becomes full scale, which on a
// transmit path feeding an FM limiter is the honest behaviour — the limiter
// was going to do the same thing with worse manners.
func applyTXGain(samples []int16, db float64) []int16 {
	if db == 0 {
		return samples
	}
	g := math.Pow(10, db/20)
	out := make([]int16, len(samples))
	for i, s := range samples {
		v := float64(s) * g
		switch {
		case v > 32767:
			v = 32767
		case v < -32768:
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}

// modeLadder is the optional modem capability behind TxMode/StepDown/StepUp.
// Structural rather than imported: the modem package owes this file nothing.
// payloadHinter is an optional Modem capability: a waveform whose preferred
// frame size moves with its mode even though its hard limit does not.
type payloadHinter interface {
	PayloadHint() (preferred, maximum int)
}

// PayloadHint reports what the modem would prefer to carry in one frame and
// the most it will accept. A modem without a mode ladder answers the same
// number twice, which is exactly right for it.
func (r *Radio) PayloadHint() (preferred, maximum int) {
	if h, ok := r.modem.(payloadHinter); ok {
		r.ladderMu.Lock()
		defer r.ladderMu.Unlock()
		return h.PayloadHint()
	}
	m := r.modem.MaxPayload()
	return m, m
}

type modeLadder interface {
	TxMode() string
	StepDown() bool
	StepUp() bool
}

// modeIndexer is an optional modem capability: the rung ladder addressed by
// index, so two rungs can be compared by robustness. ofdm.Waveform has it; a
// modem without a ladder does not, and AtRxCappedRung then caps nothing.
type modeIndexer interface {
	TxModeIndex() int
	ModeIndex(name string) (int, bool)
}

// AtRxCappedRung runs fn with the transmit rung held no higher than the rung
// the far station's data most recently decoded at, restoring the rung
// afterwards.
//
// It exists for one caller — the acknowledgement send — and one measured
// failure. An answering station transmits its acknowledgements at the ceiling
// its operator configured, because a pure receiver observes no outcomes of its
// own and its rate controller therefore never moves. On a channel poor enough
// that the caller's data only decodes after walking most of the ladder down,
// an acknowledgement sent back at that untouched ceiling decodes at the caller
// about a quarter of the time, where one rung down it is near-certain — and
// the caller's retry budget runs out before the answerer's own slow step-down
// signal (two stale frames) can ever fire. Capping the acknowledgement to the
// rung we could actually hear the far end at closes that gap with the evidence
// already in hand, and needs no new configuration.
//
// The cap only ever lowers: a transmit rung already at or below the received
// rung is left alone, so this never overrides a step-down the rate controller
// has already made. The step down goes through the radio's own guarded
// StepDown, so the transmit-time limit still has the last word; if a step is
// refused the cap does as much as it safely can and no more. Driven from the
// session's single send goroutine, exactly as atTheCallingRung's stepping is.
func (r *Radio) AtRxCappedRung(fn func() error) error {
	ix, okIx := r.modem.(modeIndexer)
	_, okLadder := r.modem.(modeLadder)
	if !okIx || !okLadder {
		return fn()
	}
	r.pathMu.Lock()
	rxMode := r.rxMode
	r.pathMu.Unlock()
	if rxMode == "" {
		return fn()
	}
	target, ok := ix.ModeIndex(rxMode)
	if !ok {
		return fn()
	}
	// Down, and later back up, each under one hold of ladderMu, so a reader
	// sees the rung the acknowledgement goes at or the one it returns to and
	// never a rung passed on the way. Not held across fn: that is a whole
	// send, carrier sense and playback included, and it modulates under the
	// same lock itself.
	r.ladderMu.Lock()
	steps := 0
	for ix.TxModeIndex() > target && r.stepDownLocked() {
		steps++
	}
	r.ladderMu.Unlock()
	defer func() {
		r.ladderMu.Lock()
		defer r.ladderMu.Unlock()
		for ; steps > 0; steps-- {
			r.stepUpLocked()
		}
	}()
	return fn()
}

// rungOf is the rung SendBatchAt named for frame i, "" for the current one.
func rungOf(modes []string, i int) string {
	if i < len(modes) {
		return modes[i]
	}
	return ""
}

// atRung runs fn with the modem stepped down to the named rung, and restores
// the rung it found afterwards whatever fn returns. "" runs fn where the modem
// stands.
//
// It steps the modem's own ladder, not StepDown: StepDown's guard asks whether
// a whole MaxPayload frame at the new rung fits one transmission, which is the
// wrong question for one frame of a batch. The batch's real airtime, lowered
// frames included, is checked against MaxTransmit after modulation by the same
// code as every other batch, so the limit still has the last word.
//
// It holds ladderMu throughout, fn included, which is what keeps a borrowed
// rung invisible to every other goroutine; "" holds it too, because fn reads
// the rung either way. So fn calls the modem directly and never anything here
// that takes the lock.
func (r *Radio) atRung(mode string, fn func() error) error {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	if mode == "" {
		return fn()
	}
	ix, okIx := r.modem.(modeIndexer)
	m, okLadder := r.modem.(modeLadder)
	if !okIx || !okLadder {
		return fmt.Errorf("radio: a frame was asked for at %s, and this modem has no ladder", mode)
	}
	target, ok := ix.ModeIndex(mode)
	if !ok {
		return fmt.Errorf("radio: a frame was asked for at %s, which is not on the ladder", mode)
	}
	from := m.TxMode()
	steps := 0
	defer func() {
		for ; steps > 0; steps-- {
			m.StepUp()
		}
	}()
	for ix.TxModeIndex() > target && m.StepDown() {
		steps++
	}
	if ix.TxModeIndex() != target {
		return fmt.Errorf("radio: a frame was asked for at %s, above the %s transmit rung", mode, from)
	}
	return fn()
}

// undecodedCounter is an optional Receiver capability: frames whose header
// decoded but whose payload did not. Without it those deaths are silence —
// Process returns nothing and nothing counts — and silence on a bench reads
// as "no frame was ever sent" when the truth is "every frame died".
// captureDeadline is how long a started capture may deliver nothing before it
// is declared wedged. Long enough that a slow device is not maligned, short
// enough that an operator is not left guessing — a healthy card delivers its
// first chunk in one ChunkSamples' worth of time, about 100 ms.
const captureDeadline = 5 * time.Second

// payloadDeathsBeforeHint is how many consecutive header-good, payload-dead
// frames it takes before the radio volunteers a diagnosis.
//
// This exact signature cost a day on the air in August 2026 and was read as a
// level problem, which it was not: the bottom carriers were arriving 10 dB
// *hotter* than mid-band. A microphone path's high-pass corner spreads group
// delay past the cyclic prefix, and the resulting inter-symbol interference
// kills a payload while leaving the header — which is sent at a fixed robust
// rate across every carrier — perfectly readable. DataPort decoded 0 frames of 4
// that day and the mic profile decoded 4.
//
// Four in a row with nothing succeeding in between, because that is what was
// measured, and because an occasional dead payload on a marginal channel is
// ordinary and should not produce advice.
const payloadDeathsBeforeHint = 4

// narrowBand reports whether the modem is running a profile that reaches below
// a microphone path's corner, which is the only case where the advice applies.
// A station already on anyradio, the profile for a microphone path, has taken
// it.
//
// The prefixes are ofdm.Waveform.Name's: bare for dataport, the profile's
// name after a hyphen for the others. They went stale once, when the wide and
// mic profiles were renamed dataport-wide and anyradio: a station on the wide
// profile was never given the hint and one on dataport was sent to a profile
// name the command refuses. TestRepeatedPayloadDeathsSuggestTheMicProfile now
// takes its names from the modem for that reason.
func (r *Radio) narrowBand() bool {
	n := r.modemName()
	return strings.HasPrefix(n, "sterna-ofdm/") || strings.HasPrefix(n, "sterna-ofdm-dataport-wide/")
}

// A profile mismatch is the one failure with no feedback at all.
//
// The profile is not negotiated and cannot be: a receiver finds frames by
// matched-filtering a sync symbol built from its own carriers, so a foreign
// profile's sync never correlates and its header is unreachable. Nothing the
// sender could put in that header would help, because the header is never
// read. Two stations set differently hear each other's carrier, decode
// nothing, and are told nothing.
//
// The question that can be answered is the other one: run the audio past a
// receiver built for each *other* profile and see whether one of them
// acquires. That names the profile in use rather than guessing from where the
// energy sits, which would not separate anyradio from dataport — they overlap
// across most of their range.
//
// Gated hard, because it is only ever interesting after a failure. It is asked
// once enough carrier has been heard that produced no frames *and* no
// undecodable ones (see silentCarrier). That last condition is what
// distinguishes a mismatch from a bad channel: a frame of our own profile
// whose payload dies still decodes its header and still counts as
// undecodable, so if any of those arrived we were talking to somebody
// compatible and the mic-path advice above is the relevant one instead. It
// stops for the session once it has named a profile; runProbes says where it
// runs and how often.
type foreignProfileProber interface {
	ForeignProfileProbes() map[string]phy.Receiver
}

const (
	// probeAfterSilentBusy is how much unexplained carrier it takes before the
	// question is worth asking, one and a half seconds at 48 kHz — added up
	// over busy spells until something decodes, not asked of each spell
	// alone; see silentCarrier.
	probeAfterSilentBusy = 72000
	// probeBufferMax caps what is retained, at five seconds. A frame is one to
	// three, so this holds one comfortably without following a long
	// transmission into memory.
	probeBufferMax = 240000
	// probeRest is how long the prober waits after a probe that read nothing,
	// in multiples of that probe's own duration: nine, so it takes about a
	// tenth of one core on any host. See runProbes.
	probeRest = 9
)

// probeJob is the audio heard when the unexplained carrier added up, with its
// own copy of it: the capture loop goes on appending to heard, and trimming it
// rewrites the same backing array underneath anything still reading it.
// seconds is the unexplained carrier it took, which may span several keyups.
type probeJob struct {
	audio   []int16
	seconds int
}

// silentSpellMin is the shortest busy spell SilentSpells counts: half a
// second at 48 kHz. See SilentSpells.
const silentSpellMin = 24000

// SilentSpells counts busy spells that explained nothing — no frame, no
// header of our own profile — at least silentSpellMin long, which began with
// carrier sense measured and held none of our own transmission.
//
// It is the deaf-receiver warning's evidence that something arrived when
// nothing else says so. On an open squelch a keyup that cannot be decoded
// leaves little trace after the first: the gate's floor sits on the receive
// mute, so the keyup is an ordinary burst rather than a quieted one, a
// foreign profile never yields a header, and the loudest thing in the status
// tick is the hiss. Carrier sense still hears the carrier. On air
// (2026-10-07, birch on anyradio hearing six of alder's dataport keyups) it read
// each as a spell of 0.9-1.0 s, and the warning, which needs two ticks of
// evidence, had one.
//
// The exclusions are what a busy spell is otherwise. Replaying 17 station
// captures through this receiver as they ran live — both ends of seven ARQ
// transfers and three runs of short keyups, own keyups skipped and a Reset
// after each — the unexplained spells with the far station silent were 42
// unmute clicks of 0.1 s, one spell of 0.2 s, the spell before carrier sense
// had measured anything (one per capture, 2 s), and spells holding our own
// transmission (the far station's carrier tail, then our reply). The far
// station's undecoded keyups ran 0.9 s and longer.
func (r *Radio) SilentSpells() int { return int(r.silentSpells.Load()) }

// ForeignProfile reports the profile the foreign-profile probe named as the
// far station's, once it has named one.
func (r *Radio) ForeignProfile() (string, bool) {
	if p := r.foreign.Load(); p != nil {
		return *p, true
	}
	return "", false
}

// silentCarrier adds up the carrier heard that explained nothing — no frame,
// and no header of our own profile — across busy spells, and says when there
// is enough of it to ask the foreign-profile question.
//
// Each spell used to be judged alone, against probeAfterSilentBusy, and a
// short keyup never reached it. On air (2026-10-07, birch on anyradio, squelch
// open, alder keying six 247 ms dataport frames with a 500 ms TX delay, 4 s
// apart) carrier sense read each keyup as one busy spell of 0.9-1.0 s, and the
// probe never ran on any of them: the only probe of the run was on birch's own
// start-up, while carrier sense still read the unlearned channel as busy. A
// station on the wrong profile calls again and again, so the evidence is
// there; it was only being counted one keyup at a time. Added up, the same
// six keyups ask the question at the second, the fourth and the sixth.
//
// Anything decoded clears it: a frame, or a header of our own profile, means
// a compatible station is on the channel and what failed to decode is the
// channel's doing, not a profile's. A switching click reads busy for one chunk
// and adds a tenth of a second; the probe it eventually prompts on its own
// costs one rest period and names nothing.
type silentCarrier struct{ samples int }

// explained clears the count: something decoded.
func (s *silentCarrier) explained() { s.samples = 0 }

// spellEnded folds in one busy spell of n samples that explained nothing, and
// reports whether enough has added up to ask, with the seconds it took. Asking
// starts the count again, so the next question waits for fresh evidence.
func (s *silentCarrier) spellEnded(n int) (seconds int, ask bool) {
	s.samples += n
	if s.samples < probeAfterSilentBusy {
		return 0, false
	}
	seconds, s.samples = s.samples/48000, 0
	return seconds, true
}

// offerProbe hands a spell to the prober without ever blocking the capture
// loop. A spell still waiting its turn is replaced rather than queued behind:
// a station on the wrong profile goes on calling, so the newest spell is the
// one worth reading, and a queue would only be a backlog of work nobody needs.
func offerProbe(jobs chan probeJob, job probeJob) {
	select {
	case <-jobs:
	default:
	}
	// Cannot block: this is the only sender, and the slot is now empty.
	jobs <- job
}

// runProbes asks the foreign-profile question on its own goroutine, one spell
// at a time, resting between spells.
//
// Not in the capture loop, because of what one probe costs. Replayed over every
// 5 s window of 42 open-squelch captures on an M4 Pro, it took up to 1.4 s,
// and plain open-squelch hiss is among the dearest things it can be handed: a
// fresh receiver takes a few quiet milliseconds at the start of the window as
// its floor and then examines every second of the hiss after it. Two of the
// dearest windows, one from each station, took 2.6-2.8 s on an i5-6360U. The
// native ALSA and winmm captures hold about 1.7 s (the driver's buffers, the
// backend's channel and the chunk its reader holds), so a probe run in the
// capture loop, fed at the live pace, backed the audio up 1.5 s on the M4 and
// on the i5 overflowed it by 1.3 s. And all that time carrier sense was
// reading old audio at the very moment the channel had just gone clear: the
// host heard "clear" late, and a station keying up meanwhile went unseen.
// Every 1.5 s of busy channel that yields no frame and no undecodable one
// qualifies, added up across spells (silentCarrier), and once carrier sense
// hears an FM carrier through an open squelch, a voice over or another mode's
// transmission does too.
//
// Rested, because moving the work does not make it free. Resting in proportion
// to the probe's own duration holds it to about a tenth of one core whatever
// the host: a machine ten times slower rests ten times longer. A station on the
// wrong profile is still named, only later: the spell waiting when the rest
// ends is always the newest.
func (r *Radio) runProbes(ctx context.Context, jobs <-chan probeJob, done *atomic.Bool) {
	for {
		var job probeJob
		select {
		case <-ctx.Done():
			return
		case job = <-jobs:
		}
		start := time.Now()
		name, headerOnly, ok := r.probeForeignProfiles(ctx, job.audio)
		took := time.Since(start)
		if ctx.Err() != nil {
			return
		}
		if ok {
			r.foreign.Store(&name)
			done.Store(true)
			read := "read it"
			if headerOnly {
				read = "read the header of its frames"
			}
			r.log.Warn("heard a station this receiver cannot read at all, "+
				"and a receiver for another profile "+read+": the two ends "+
				"are on different profiles, which is not negotiated and is "+
				"a dead link rather than a slow one",
				"heard_profile", name, "ours", r.modemName(),
				"seconds", job.seconds)
			return
		}
		// What the probe costs on this host, which no bench has measured on
		// most of the machines this runs on.
		r.log.Debug("no other profile reads the unexplained carrier either",
			"seconds", job.seconds, "took", took.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return
		case <-time.After(probeRest * took):
		}
	}
}

// probeForeignProfiles reports which other profile, if any, can read audio
// that this one could not: one that decodes a whole frame, or failing any,
// the first that reads a frame's header (headerOnly).
//
// A header is evidence enough because it carries its own CRC-16, the check
// that keeps noise from being reported as a frame, and because a profile that
// does not match the sender cannot even acquire the burst. It is needed
// because the likeliest mismatch is the one no receiver can fully decode: a
// station set to dataport on a microphone path, where dataport's lowest
// carriers die. On air (2026-10-07, birch on anyradio hearing alder's dataport
// keyups through two mic paths) a dataport receiver read two headers and no
// payload, and nothing else read anything. Over every real recording kept on
// the maintainer's Mac (71, 55 minutes of sessions and evidence), whole
// frames never crossed profiles, and a header did once: a
// dataport-wide receiver read one in a dataport session where dataport itself
// decoded 25 frames. A frame from any profile is therefore preferred to a
// header, and the probes are tried in name order, so dataport is asked before
// dataport-wide; a header alone can misname a profile only between those two,
// and the station still learns that the two ends differ.
func (r *Radio) probeForeignProfiles(ctx context.Context, buf []int16) (name string, headerOnly, ok bool) {
	prober, ok := r.modem.(foreignProfileProber)
	if !ok {
		return "", false, false
	}
	// No ladderMu: a waveform builds its probes from its profile alone, never
	// from the rung (TestForeignProfileProbesDoNotReadTheLadder in phy/ofdm).
	probes := prober.ForeignProfileProbes()
	names := make([]string, 0, len(probes))
	for name := range probes {
		names = append(names, name)
	}
	// Sorted, so a recording that two profiles could somehow both read names
	// the same one every time rather than whichever the map yielded first.
	sort.Strings(names)
	// A receiver emits a frame only once it has seen past the end of it, so a
	// recording that stops at the last symbol yields nothing — including from
	// a receiver of exactly the right profile, which is how this was first
	// found. Feed silence afterwards to flush.
	flush := make([]int16, 4800)
	header := ""
	for _, n := range names {
		if ctx.Err() != nil {
			return "", false, false
		}
		rx, got := probes[n], 0
		for off := 0; off < len(buf) && ctx.Err() == nil; off += 4800 {
			got += len(rx.Process(buf[off:min(off+4800, len(buf))]))
		}
		for i := 0; i < 3 && got == 0; i++ {
			got += len(rx.Process(flush))
		}
		if got > 0 {
			return n, false, true
		}
		if u, isU := rx.(undecodedCounter); isU && u.Undecoded() > 0 && header == "" {
			header = n
		}
	}
	return header, header != "", header != ""
}

type undecodedCounter interface {
	Undecoded() int
}

// gateReporter is an optional receiver capability: how many energetic regions
// the burst gate has handed to the demodulator, and the floor it is gating
// against. Optional because it is a property of a gated receiver and the FSK
// bring-up modem has no gate.
type gateReporter interface {
	Bursts() int
	Floor() (float64, bool)
	HeaderFails() int
}

// GateState reports the burst gate's own view, for the diagnostic that
// separates "nothing was gated" from "everything gated failed to acquire" —
// and, since hdrFails was added, from "acquired and the header died", which
// used to be indistinguishable from never having found the frame.
// ok is false on a modem without a gate.
func (r *Radio) GateState() (bursts int, floor float64, learned, ok bool) {
	b, f, l, _, o := r.gateStateFull()
	return b, f, l, o
}

// HeaderFails reports headers that failed their CRC. Separate accessor rather
// than a fifth return on GateState, so no existing caller has to change.
func (r *Radio) HeaderFails() (int, bool) {
	_, _, _, hf, ok := r.gateStateFull()
	return hf, ok
}

// QuietedBursts reports how many of GateState's bursts the departure gate
// alone admitted: regions taken because the open squelch's hiss fell away
// under a carrier, with nothing in them over the threshold the idle channel
// set.
// A margin read from the peak level says nothing about those — the peak is
// the hiss they sit under — so the deaf-receiver warning needs to know how
// many there were. ok is false on a receiver without a departure gate.
func (r *Radio) QuietedBursts() (int, bool) {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	return r.gate.quieted, r.gate.quietedOK
}

func (r *Radio) gateStateFull() (bursts int, floor float64, learned bool, hdrFails int, ok bool) {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	g := r.gate
	return g.bursts, g.floor, g.learned, g.hdrFails, g.ok
}

// gateSnapshot is what GateState, HeaderFails and QuietedBursts serve.
type gateSnapshot struct {
	bursts, hdrFails, quieted int
	floor                     float64
	learned                   bool
	ok, quietedOK             bool // the receiver has a gate; a departure gate
}

// noteGate copies the burst gate's counters to where another goroutine may
// read them. Called by the goroutine that drives the receiver, after each
// Process, and by New before there is one.
//
// A copy rather than atomics in the receiver: the floor is a mean square and
// a learned flag that only mean something together, and the status line that
// prints them beside the burst counts — and the deaf-receiver warning that
// subtracts the quieted bursts from the total — want all of them from the same
// chunk. Until this existed the heartbeat goroutine read the receiver's fields
// directly while the capture loop was writing them.
func (r *Radio) noteGate() {
	var s gateSnapshot
	if g, is := r.rx.(gateReporter); is {
		s.ok = true
		s.bursts, s.hdrFails = g.Bursts(), g.HeaderFails()
		s.floor, s.learned = g.Floor()
	}
	s.quieted, s.quietedOK = gatediag.QuietedBursts(r.rx)
	r.gateMu.Lock()
	r.gate = s
	r.gateMu.Unlock()
}

// TxMode names the modem's current transmit mode, or "" for a modem with no
// mode ladder — which is how the link layer knows rate control has nothing
// to work with.
func (r *Radio) TxMode() string {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	return r.txModeLocked()
}

// txModeLocked is TxMode for a caller already holding ladderMu.
func (r *Radio) txModeLocked() string {
	if m, ok := r.modem.(modeLadder); ok {
		return m.TxMode()
	}
	return ""
}

// modemName is the modem's name, which names its current rung too.
func (r *Radio) modemName() string {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	return r.modem.Name()
}

// StepDown moves the modem one rung more robust, refusing a step whose
// frames could no longer fit a single transmission: a lower mode carries
// fewer bits per symbol, so the same payload takes proportionally longer on
// the air, and a step that made every frame illegal would kill the session
// the moment it tried to help it. The radio owns this guard because the
// radio owns the transmit-time limit.
func (r *Radio) StepDown() bool {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	return r.stepDownLocked()
}

// stepDownLocked is StepDown for a caller already holding ladderMu.
func (r *Radio) stepDownLocked() bool {
	m, ok := r.modem.(modeLadder)
	if !ok || !m.StepDown() {
		return false
	}
	if r.cfg.MaxTransmit > 0 && r.modem.FrameDuration(r.modem.MaxPayload()) > r.cfg.MaxTransmit {
		m.StepUp()
		return false
	}
	return true
}

// StepUp moves the modem one rung back toward its configured ceiling. Always
// airtime-safe: more bits per symbol only ever shortens the frame.
func (r *Radio) StepUp() bool {
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	return r.stepUpLocked()
}

// stepUpLocked is StepUp for a caller already holding ladderMu.
func (r *Radio) stepUpLocked() bool {
	m, ok := r.modem.(modeLadder)
	return ok && m.StepUp()
}

// MaxBatch reports how many frames of the given encoded sizes, oldest first,
// fit inside one transmission under MaxTransmit, counting the inter-frame
// gaps the batch will carry. The link layer asks before building a group, so
// the group never has to be refused after the fact.
//
// The answer is at least 1 even when the first frame alone is over the
// limit: a lone over-limit frame is a configuration error, and SendBatch
// refuses it with an error that names the limit, where hiding it here would
// stall the session with no group ever sent and nothing in the log.
func (r *Radio) MaxBatch(sizes []int) int {
	if r.cfg.MaxTransmit <= 0 {
		return len(sizes)
	}
	d := r.extraLead()
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	for k, n := range sizes {
		if k > 0 {
			d += r.cfg.InterFrameGap
		}
		d += r.modem.FrameDuration(n)
		if d > r.cfg.MaxTransmit && k > 0 {
			return k
		}
	}
	return len(sizes)
}

// KeyedTime reports how long one transmission of frames of these encoded
// sizes keeps the transmitter keyed, from key to unkey, at the current
// transmit rung: the lead in force now, the frames, the gaps between them
// and the tail.
//
// The link layer bounds an unconnected datagram by it (arq.KeyedTimer). The
// figure has to be the radio's own because the three things that move it are
// all here and none is the link layer's to know: the lead (-txdelay, and
// whatever a session stretched it to), the rung, and the waveform's frame
// duration, which is the modulator's sample count and so agrees with what
// keyAndPlay will play.
func (r *Radio) KeyedTime(sizes []int) time.Duration {
	if len(sizes) == 0 {
		return 0
	}
	d := r.LeadTime() + r.cfg.TXTail
	r.ladderMu.Lock()
	defer r.ladderMu.Unlock()
	for k, n := range sizes {
		if k > 0 {
			d += r.cfg.InterFrameGap
		}
		d += r.modem.FrameDuration(n)
	}
	return d
}

// BatchFitsAt reports whether frames of these encoded sizes, each at the rung
// modes names for it as SendBatchAt reads it, fit one transmission under
// MaxTransmit. It judges the whole batch, with none of MaxBatch's at-least-one
// allowance, because its caller is deciding whether lowering a frame would
// cost a transmission the current rung could make — and a rung it cannot put a
// frame at does not fit either.
func (r *Radio) BatchFitsAt(sizes []int, modes []string) bool {
	if modes != nil && len(modes) != len(sizes) {
		return false
	}
	d := r.extraLead()
	for k, n := range sizes {
		if k > 0 {
			d += r.cfg.InterFrameGap
		}
		var fd time.Duration
		if err := r.atRung(rungOf(modes, k), func() error {
			fd = r.modem.FrameDuration(n)
			return nil
		}); err != nil {
			return false
		}
		d += fd
	}
	return r.cfg.MaxTransmit <= 0 || d <= r.cfg.MaxTransmit
}

// carrierSenseLimit is how long a transmission waits for a channel that stays
// busy, or that keeps losing the persistence draw, before it is given up.
const carrierSenseLimit = 30 * time.Second

// senseLimit is the limit this radio's carrier sense runs with:
// carrierSenseLimit, unless a test has set giveUp. A method so that the
// choice between the two can be asked for without waiting the limit out.
func (r *Radio) senseLimit() time.Duration {
	if r.giveUp > 0 {
		return r.giveUp
	}
	return carrierSenseLimit
}

// waitForClearChannel implements p-persistent carrier sense. Transmitting on
// top of someone else is the fastest way to make a new mode unwelcome on a
// shared channel, so this is deliberately not optional.
//
// It reports how long it held the transmission. The number is not only for the
// log: a probe answer states its own channel wait so that a caller can tell a
// congested channel from a slow station, and that field would otherwise be
// unmeasurable from outside this loop.
//
// A context already done refuses the transmission outright, before the first
// draw. The loop below looks at ctx only after a draw it lost, so without this
// a send on a cancelled context still keyed whenever the first slot was clear,
// and whether a caller that had been told to stop transmitted anyway was
// chance. A transmission that must outlive its caller's context (a shutdown's
// DISC and identification) is given a detached one of its own.
func (r *Radio) waitForClearChannel(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	limit := r.senseLimit()
	deadline := time.Now().Add(limit)
	started := time.Now()
	defer func() {
		// A held transmission is invisible in the log and looks like anything
		// else — a slow device, a wedged driver, a dead radio. A day was spent
		// on exactly those theories while every "stall" was this loop politely
		// waiting out a channel it believed was busy. Waits worth noticing get
		// a line saying what they were.
		if d := time.Since(started); d > time.Second {
			r.log.Info("carrier sense held this transmission",
				"waited", d.Round(100*time.Millisecond))
		}
	}()
	for {
		if !r.Busy() {
			// This draw only randomises a backoff so two stations do not collide
			// repeatedly; nothing is protected by it being unpredictable. Session
			// identifiers, which an attacker must not guess, use crypto/rand.
			if r.rng.Float64() <= r.cfg.Persistence { //nolint:gosec // backoff jitter, not a secret
				return time.Since(started), nil
			}
		}
		if time.Now().After(deadline) {
			if _, deaf := r.carrierSense(); deaf {
				// Not "channel busy": nobody is on the channel as far as this
				// station knows, it is the station that cannot hear, and an
				// operator sent to look for interference would not find the
				// fault.
				return time.Since(started),
					fmt.Errorf("radio: no current reading of the channel for %s (the capture device "+
						"is delivering no audio, or the receiver is not keeping up with it), "+
						"giving up on this transmission", limit)
			}
			return time.Since(started),
				fmt.Errorf("radio: channel busy for %s, giving up on this transmission", limit)
		}
		select {
		case <-ctx.Done():
			return time.Since(started), ctx.Err()
		case <-time.After(r.cfg.SlotTime):
		}
	}
}

// Modem exposes the waveform in use, for status reporting. What it reports
// about its rung — the name, frame airtime, the ladder itself — moves under
// the session once one is running, unguarded from here: ask the radio for
// those, whose methods hold ladderMu. What is fixed at construction, the
// payload limit and the profile, is safe to read from it at any time.
func (r *Radio) Modem() phy.Modem { return r.modem }

// Close releases the audio device and unkeys the transmitter.
func (r *Radio) Close() error {
	_ = r.key.Close()
	return r.dev.Close()
}
