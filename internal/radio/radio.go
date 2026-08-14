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
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sterna/internal/audio"
	"sterna/internal/path"
	"sterna/internal/probe"
	"sterna/internal/ptt"
	"sterna/phy"
	"sterna/phy/ofdm"
)

// Config describes the local station's radio interface.
type Config struct {
	// TXDelay is how long to hold PTT before sending audio, covering the
	// radio's PLL lock and PA ramp. 100 ms is the usual gateway setting;
	// handhelds and VOX interfaces often need more.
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
	// It has to clear two different things, and the second is much the larger.
	// The demodulator bridges gaps shorter than one symbol — about 22 ms — so
	// consecutive frames would otherwise read as one long burst. But it also
	// pads the *end* of each burst it locates by four symbols, about 87 ms,
	// before it starts looking for the next one; if that padding runs into the
	// following frame, the search resumes past that frame's synchronisation
	// symbol and it cannot be decoded at all.
	//
	// 100 ms leaves 13 ms of margin over the padding and is not enough:
	// measured, QAM64-1/2 decoded 1 of 4 frames in a group at that spacing
	// while BPSK-1/2 and QPSK-1/2 decoded all four, because the overrun lands
	// differently depending on the frame's exact length. 200 ms is clean for
	// every mode; 250 leaves room for a waveform with longer symbols.
	//
	// The cost is small against what it buys: three gaps per group of four is
	// 750 ms, where the three radio turnarounds it removes are several seconds.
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

// DefaultConfig returns settings that are safe on typical VHF hardware.
func DefaultConfig() Config {
	return Config{
		TXDelay:       150 * time.Millisecond,
		TXTail:        30 * time.Millisecond,
		InterFrameGap: 250 * time.Millisecond,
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

	mu           sync.Mutex
	transmitting bool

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
	peak      atomic.Uint64 // float64 bits
	resetWant atomic.Bool

	busy   atomic.Bool
	sq     *squelch
	frames chan []byte
	rng    *rand.Rand
	onPTT  func(bool)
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
	}
	if cfg.BusyThreshold > 0 {
		r.sq.override(cfg.BusyThreshold)
	}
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
	probed := false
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

	go func() {
		defer close(r.frames)
		gotFirst := false
		for chunk := range stream {
			if !gotFirst {
				gotFirst = true
				close(firstChunk)
			}
			// Ignore audio captured while we are transmitting: on many
			// interfaces our own signal leaks back into the capture side, and
			// decoding our own frames would confuse the link layer.
			r.mu.Lock()
			tx := r.transmitting
			r.mu.Unlock()
			if tx {
				continue
			}
			if r.resetWant.Swap(false) {
				r.rx.Reset()
			}
			frames := r.rx.Process(chunk)
			if len(frames) > 0 {
				deadRun = 0
			}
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
						"microphone jacks that is the usual cause: try -profile mic",
						"in_a_row", deadRun, "waveform", r.modem.Name())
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
					r.lastSnd, r.haveSnd = snd, true
					r.pathMu.Unlock()
				}
			}
			framesWhileBusy += len(frames)
			heard = append(heard, chunk...)
			if len(heard) > probeBufferMax {
				heard = append(heard[:0], heard[len(heard)-probeBufferMax:]...)
			}
			if r.busy.Load() {
				busySamples += len(chunk)
			}
			lvl := r.rx.Level()
			r.level.Store(math.Float64bits(lvl))
			r.observePeak(lvl)
			// Only sampled while not transmitting, so our own signal never
			// raises the floor the squelch is trying to learn.
			r.sq.observe(lvl)
			// Report channel occupancy on transitions only. Clients latch on
			// the "busy" edge and wait for the matching "clear" edge before
			// transmitting, so a missing clear leaves them blocked forever.
			if was, now := r.busy.Load(), r.sq.busy(lvl); was != now {
				r.busy.Store(now)
				if now {
					busySamples, framesWhileBusy, undecodedAtBusyStart = 0, 0, undecoded
				} else {
					if !probed && framesWhileBusy == 0 && undecoded == undecodedAtBusyStart &&
						busySamples >= probeAfterSilentBusy {
						if name, found := r.probeForeignProfiles(heard); found {
							probed = true
							r.log.Warn("heard a station this receiver cannot read at all, "+
								"and a receiver for another profile read it: the two ends "+
								"are on different profiles, which is not negotiated and is "+
								"a dead link rather than a slow one",
								"heard_profile", name, "ours", r.modem.Name(),
								"seconds", busySamples/48000)
						}
					}
				}
				if r.onBusy != nil {
					r.onBusy(now)
				}
			}
			for _, f := range frames {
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
		}
	}()
	return nil
}

// Frames returns received frames.
func (r *Radio) Frames() <-chan []byte { return r.frames }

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
	return probe.Measure(snd)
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
func (r *Radio) Bitrate() (mode string, bps int, ok bool) {
	mode = r.TxMode()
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
func (r *Radio) Busy() bool {
	if _, _, ready := r.sq.state(); !ready {
		return true
	}
	return r.busy.Load()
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
// that saw the signal rather than the gaps between transmissions.
func (r *Radio) PeakLevel() float64 { return math.Float64frombits(r.peak.Swap(0)) }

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
	return r.sendBatch(ctx, payloads, false)
}

// SendReply transmits a frame that answers one we just decoded, skipping
// carrier sense.
//
// This is the reply-slot rule half-duplex protocols have always had (AX.25
// answers inside the poll slot for the same reason): the far station's
// transmission just ended, so the channel has demonstrably this moment gone
// quiet, and no third station's carrier sense would have admitted them into
// that gap either. Meanwhile our own receiver is at its least trustworthy —
// FM capture just quieted its hiss, the measured floor is mid-recovery, and
// waiting on it was measured to hold answers past the caller's 4-second
// acknowledgement timeout, turning every session into a retry storm between
// two stations each politely yielding to a phantom.
//
// Every other interlock still applies: monitor mode, the transmit-time cap,
// the PTT guard. Only the carrier-sense wait is exempt, and only a frame
// that is genuinely an immediate answer may come through here.
func (r *Radio) SendReply(ctx context.Context, payload []byte) error {
	if r.cfg.Monitor {
		return ErrMonitorOnly
	}
	// Off unless asked for. The first on-air A/B (three runs per arm,
	// 2026-08-10) measured the exemption completing transfers at a sixth of
	// the control's rate — plausibly answering before the far radio finishes
	// its own TX-to-RX turnaround, trading a phantom wait for real retries —
	// but the arms ran sequentially while the far station's transmit audio
	// was quietly failing — its carrier arrived unmodulated from mid-matrix
	// on — so config was confounded with time. Until an interleaved rerun
	// separates them,
	// the historical behaviour stays the default and the exemption is opt-in.
	if os.Getenv("STERNA_REPLY_CS") == "go" {
		return r.sendBatch(ctx, [][]byte{payload}, true)
	}
	return r.sendBatch(ctx, [][]byte{payload}, false)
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
	return r.keyAndPlay(payloads, waited)
}

func (r *Radio) sendBatch(ctx context.Context, payloads [][]byte, reply bool) error {
	if len(payloads) == 0 {
		return nil
	}
	if r.cfg.Monitor {
		return ErrMonitorOnly
	}
	// The cap is checked before carrier sense, not after: a batch that can
	// never be transmitted should be refused at once rather than after up to
	// thirty seconds of politely waiting for a channel it will not use.
	if _, d, err := r.modulate(payloads); err != nil {
		return err
	} else if r.cfg.MaxTransmit > 0 && d > r.cfg.MaxTransmit {
		return fmt.Errorf("radio: %d frames would transmit for %s, over the %s limit",
			len(payloads), d.Round(time.Millisecond), r.cfg.MaxTransmit)
	}
	var waited time.Duration
	if !reply {
		var err error
		if waited, err = r.waitForClearChannel(ctx); err != nil {
			return err
		}
	}
	return r.keyAndPlay(payloads, waited)
}

// modulate renders a batch as one transmission's audio, with the inter-frame
// gaps in place, and reports how long it will occupy the channel.
func (r *Radio) modulate(payloads [][]byte) ([]int16, time.Duration, error) {
	gap := make([]int16, r.modem.SampleRate()*int(r.cfg.InterFrameGap/time.Millisecond)/1000)
	var samples []int16
	for i, payload := range payloads {
		s, err := r.modem.Modulate(payload)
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

// keyAndPlay is everything after carrier sense: modulate, check the
// transmit-time cap, key, play, unkey. Carrier sense is the caller's, because
// the three call sites differ in exactly that and in nothing else.
func (r *Radio) keyAndPlay(payloads [][]byte, waited time.Duration) error {
	samples, d, err := r.modulate(payloads)
	if err != nil {
		return err
	}
	if r.cfg.MaxTransmit > 0 && d > r.cfg.MaxTransmit {
		return fmt.Errorf("radio: %d frames would transmit for %s, over the %s limit",
			len(payloads), d.Round(time.Millisecond), r.cfg.MaxTransmit)
	}

	r.mu.Lock()
	r.transmitting = true
	r.mu.Unlock()
	if r.onPTT != nil {
		r.onPTT(true)
	}

	defer func() {
		time.Sleep(r.cfg.TXTail)
		_ = r.key.Unkey()
		r.mu.Lock()
		r.transmitting = false
		r.mu.Unlock()
		// Our own transmission has polluted the demodulator's state. Ask the
		// capture goroutine to clear it rather than reaching into the receiver
		// from here, so the demodulator keeps a single owner.
		r.resetWant.Store(true)
		if r.onPTT != nil {
			r.onPTT(false)
		}
	}()

	if err := r.key.Key(); err != nil {
		return fmt.Errorf("radio: keying transmitter: %w", err)
	}
	time.Sleep(r.cfg.TXDelay)
	total := 0
	for _, p := range payloads {
		total += len(p)
	}
	r.log.Debug("transmitting", "frames", len(payloads), "bytes", total,
		"airtime", d.Round(time.Millisecond),
		"channel_wait", waited.Round(time.Millisecond))
	return r.dev.Play(applyTXGain(samples, r.cfg.TXGainDB))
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
// A station already on the mic profile has taken it.
func (r *Radio) narrowBand() bool {
	n := r.modem.Name()
	return strings.HasPrefix(n, "sterna-ofdm/") || strings.HasPrefix(n, "sterna-ofdm-wide/")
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
// Gated hard, because it is only ever interesting after a failure. It runs
// once per session, at the end of a busy period that produced no frames *and*
// no undecodable ones. That last condition is what distinguishes a mismatch
// from a bad channel: a frame of our own profile whose payload dies still
// decodes its header and still counts as undecodable, so if any of those
// arrived we were talking to somebody compatible and the mic-path advice
// above is the relevant one instead.
type foreignProfileProber interface {
	ForeignProfileProbes() map[string]phy.Receiver
}

const (
	// probeAfterSilentBusy is how much unexplained carrier it takes before the
	// question is worth asking: shorter than a frame and there was never
	// anything to decode. One and a half seconds at 48 kHz.
	probeAfterSilentBusy = 72000
	// probeBufferMax caps what is retained, at five seconds. A frame is one to
	// three, so this holds one comfortably without following a long
	// transmission into memory.
	probeBufferMax = 240000
)

// probeForeignProfiles reports which other profile, if any, can read audio
// that this one could not.
func (r *Radio) probeForeignProfiles(buf []int16) (string, bool) {
	prober, ok := r.modem.(foreignProfileProber)
	if !ok {
		return "", false
	}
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
	for _, name := range names {
		rx, got := probes[name], 0
		for off := 0; off < len(buf); off += 4800 {
			got += len(rx.Process(buf[off:min(off+4800, len(buf))]))
		}
		for i := 0; i < 3 && got == 0; i++ {
			got += len(rx.Process(flush))
		}
		if got > 0 {
			return name, true
		}
	}
	return "", false
}

type undecodedCounter interface {
	Undecoded() int
}

// TxMode names the modem's current transmit mode, or "" for a modem with no
// mode ladder — which is how the link layer knows rate control has nothing
// to work with.
func (r *Radio) TxMode() string {
	if m, ok := r.modem.(modeLadder); ok {
		return m.TxMode()
	}
	return ""
}

// StepDown moves the modem one rung more robust, refusing a step whose
// frames could no longer fit a single transmission: a lower mode carries
// fewer bits per symbol, so the same payload takes proportionally longer on
// the air, and a step that made every frame illegal would kill the session
// the moment it tried to help it. The radio owns this guard because the
// radio owns the transmit-time limit.
func (r *Radio) StepDown() bool {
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
	var d time.Duration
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

// waitForClearChannel implements p-persistent carrier sense. Transmitting on
// top of someone else is the fastest way to make a new mode unwelcome on a
// shared channel, so this is deliberately not optional.
//
// It reports how long it held the transmission. The number is not only for the
// log: a probe answer states its own channel wait so that a caller can tell a
// congested channel from a slow station, and that field would otherwise be
// unmeasurable from outside this loop.
func (r *Radio) waitForClearChannel(ctx context.Context) (time.Duration, error) {
	deadline := time.Now().Add(30 * time.Second)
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
			return time.Since(started),
				fmt.Errorf("radio: channel busy for 30s, giving up on this transmission")
		}
		select {
		case <-ctx.Done():
			return time.Since(started), ctx.Err()
		case <-time.After(r.cfg.SlotTime):
		}
	}
}

// Modem exposes the waveform in use, for status reporting.
func (r *Radio) Modem() phy.Modem { return r.modem }

// Close releases the audio device and unkeys the transmitter.
func (r *Radio) Close() error {
	_ = r.key.Close()
	return r.dev.Close()
}
