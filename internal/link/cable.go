package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Dir names one direction of the cable.
type Dir int

// The two directions.
const (
	AtoB Dir = iota
	BtoA
)

// End names one endpoint of the cable.
type End int

// The two endpoints.
const (
	EndA End = iota
	EndB
)

func (e End) String() string {
	if e == EndA {
		return "A"
	}
	return "B"
}

// rxEnd is the end that hears direction d.
func (d Dir) rxEnd() End {
	if d == AtoB {
		return EndB
	}
	return EndA
}

// txEnd is the end that feeds direction d.
func (d Dir) txEnd() End {
	if d == AtoB {
		return EndA
	}
	return EndB
}

// EndpointSpec models one station's rig and card — everything channel.Config
// cannot express because it is not propagation.
type EndpointSpec struct {
	// Clock is this station's converter crystal. Both directions' resample
	// steps derive from the two Clocks together; see ClockSpec.
	Clock ClockSpec
	// NoiseRMS is the ADC floor, a linear fraction of full scale; the zero
	// value means 0.001 (-60 dBFS). The floor is always on: channel.Apply
	// adds no noise to silence because its noise is signal-relative, so this
	// is the floor the squelch learns on an idle cable. It belongs to the
	// endpoint, not the path.
	NoiseRMS float64
	// NoiseSeed selects this end's floor-noise stream. Zero derives a
	// per-end default from Config.Seed, so the two ends never share one.
	NoiseSeed uint64
	// TXLeak mixes this end's own playout into its own capture, as a plain
	// gain — the leak is inside the rig, not on the air path. Zero is the
	// cross-wired bench.
	TXLeak float64
	// CaptureLatency delays delivery: audio recorded at t is delivered at
	// t+latency. The zero value means 100 ms — one chunk, one ALSA period.
	// This is the knob that puts audio recorded during Play into the chunks
	// that arrive after unkey.
	//
	// The zero value being the default, no latency at all is written as any
	// positive value under half a sample, 1 ns for one: it rounds to no
	// samples, and deliver then hands a chunk over as soon as a whole one
	// stands. With equal clocks that is one tick after the tick that
	// assembled it, because the resampler's first chunk is one sample short
	// (see deliver); with this end's clock fast against the far end's it is
	// the assembling tick itself. One chunk of latency is a different
	// setting: one tick after assembly with the clocks equal or this end's
	// fast, two with this end's slow. TestLeastCaptureLatency measures all of
	// it in mixer ticks.
	CaptureLatency time.Duration
	// DeafAfterTX models a radio slow to return to receive after it unkeys:
	// throughout this end's own playout and for this long after it, its
	// capture carries only its own converter floor (and any TXLeak), never
	// the far end. Zero is a radio listening again the instant it unkeys,
	// which every bench test before this knob assumed and which leaves the
	// cable's output unchanged. Measured 2026-09-25: one radio of the bench
	// pair could not hear for a median 0.65 s after the end of its own audio,
	// which is what made its peer's replies vanish. On the air most of that
	// was its carrier still up after the audio; this models only what
	// matters to the far end's reply, that the radio is not receiving.
	DeafAfterTX time.Duration
}

// Config describes the whole cable.
type Config struct {
	// ChunkSamples is the capture granularity; the zero value means
	// audio.SampleRate/10 = 4800 (100 ms, as ALSA delivers it).
	ChunkSamples int
	// AtoB and BtoA are the per-direction propagation. ClockPPM must be
	// zero in both; New rejects otherwise, because clocks live on stations
	// (EndpointSpec.Clock) where the two directions stay reciprocal.
	AtoB, BtoA channel.Config
	// A and B are the two endpoints.
	A, B EndpointSpec
	// Seed seeds the floor and interference generators; channel seeds stay
	// in the channel configs.
	Seed int64
	// Profile is the carrier profile the two stations run, which the monitor
	// taps must be built on to hear them: a receiver of another profile does
	// not acquire the burst. Nil is ofdm.DataPort, the library default the
	// stations get from ofdm.NewWaveform. It configures the taps and nothing
	// else — the cable itself carries any audio.
	Profile *ofdm.Profile
}

// Stats is a snapshot of the cable's health counters.
type Stats struct {
	// Overruns counts capture chunks dropped per endpoint because the
	// consumer stalled. Session tests assert zero before believing any
	// other number.
	Overruns [2]int
	// LateTicks counts mixer ticks processed a full tick or more behind the
	// wall-clock schedule and caught up back-to-back.
	LateTicks int
	// Plays counts Play calls per endpoint.
	Plays [2]int
	// TxSamples counts samples queued for playout per endpoint.
	TxSamples [2]int64
	// ReplyGaps is, for each transmission an endpoint began after one of the
	// other end's had finished, how long after. It includes what this machine
	// took to decode, which is what a test of a turnaround has to know before
	// it believes its own outcome.
	ReplyGaps [2][]time.Duration
}

// deliveryDepth is the ALSA ring analogue: a stalled consumer loses audio
// and is told so, it does not stall the medium. Eight 100 ms chunks is
// 800 ms, which is what the native ALSA backend asks a card for — so a
// consumer too slow here would have been too slow on the hardware too.
const deliveryDepth = 8

// play is one queued transmission on an end's play timeline.
type play struct {
	start   int64 // reference sample index of samples[0]
	samples []int16
}

// Cable joins two audio.Device endpoints through two independent stateful
// channels, one per direction — the two-card wired bench, in process.
//
// One mixer goroutine owns all audio state (the serial-loop pattern arq
// uses; race-clean by construction) and advances a reference sample counter
// at 48 kHz on an absolute wall-clock schedule. Everything a caller can
// touch — play queues, fault settings, stats, evidence buffers — is behind
// one mutex with snapshot-copy accessors.
type Cable struct {
	chunk int
	prof  *ofdm.Profile   // the taps' profile, as configured; nil is DataPort
	spec  [2]EndpointSpec // normalised; immutable after New
	lat   [2]int64        // CaptureLatency in samples, by receiving end
	deafN [2]int64        // DeafAfterTX in samples, by end

	// ownSpans and lastEnd are each end's own playout as the mixer consumes
	// it, for DeafAfterTX: the spans played in the current chunk, and where
	// the most recent play finished. Mixer-only state, like playQ.
	ownSpans [2][][2]int64
	lastEnd  [2]int64

	devA, devB *endpoint

	mu   sync.Mutex
	cond *sync.Cond

	started    bool
	dead       bool
	t0         time.Time
	assembledN int64 // reference samples assembled since Start

	ch       [2]*channel.Channel // by Dir
	res      [2]resampler        // by Dir
	gain     [2]float64          // by Dir
	intf     [2]float64          // by End, receiver-side QRM RMS
	floorGen [2]*lcgNoise        // by End
	intfGen  [2]*lcgNoise        // by End

	playQ         [2][]play // by End
	overrunStreak [2]int    // drops since the consumer last kept up, for one-line-per-stall logging
	queueEnd      [2]int64  // by End: end of the last queued play
	closed        [2]bool   // by End
	capCh         [2]chan []int16
	capOn         [2]bool
	capCtx        [2]context.Context
	capClosed     [2]bool
	standing      [2][]int16 // by End: assembled, not yet delivered

	stats Stats
	taps  [2]*Tap    // by Dir
	evTx  [2][]int16 // by End: play timeline, before the channel
	evCap [2][]int16 // by End: assembled capture, what the card heard
}

// New builds a cable. The zero-valued Config is two clean endpoints joined
// by perfect wires — the baseline every fault is measured against.
func New(cfg Config) (*Cable, error) {
	if cfg.ChunkSamples < 0 {
		return nil, fmt.Errorf("link: ChunkSamples %d is negative", cfg.ChunkSamples)
	}
	if cfg.ChunkSamples == 0 {
		cfg.ChunkSamples = audio.SampleRate / 10
	}
	if cfg.AtoB.ClockPPM != 0 || cfg.BtoA.ClockPPM != 0 {
		return nil, errors.New("link: channel ClockPPM must be zero: clocks live on stations, set EndpointSpec.Clock")
	}
	specs := [2]EndpointSpec{cfg.A, cfg.B}
	for e, s := range specs {
		if s.NoiseRMS == 0 {
			s.NoiseRMS = 0.001
		}
		if s.CaptureLatency < 0 {
			return nil, fmt.Errorf("link: end %s: negative CaptureLatency", End(e))
		}
		if s.DeafAfterTX < 0 {
			return nil, fmt.Errorf("link: end %s: negative DeafAfterTX", End(e))
		}
		if s.CaptureLatency == 0 {
			s.CaptureLatency = 100 * time.Millisecond
		}
		if s.Clock.WanderPPM != 0 && s.Clock.WanderPeriod <= 0 {
			return nil, fmt.Errorf("link: end %s: WanderPPM without a WanderPeriod", End(e))
		}
		if s.NoiseSeed == 0 {
			s.NoiseSeed = deriveSeed(cfg.Seed, uint64(e)+1) //nolint:gosec // small enum index
		}
		specs[e] = s
	}

	rxA, err := newTapReceiver(cfg.Profile)
	if err != nil {
		return nil, err
	}
	rxB, err := newTapReceiver(cfg.Profile)
	if err != nil {
		return nil, err
	}

	c := &Cable{
		chunk: cfg.ChunkSamples,
		prof:  cfg.Profile,
		spec:  specs,
		ch: [2]*channel.Channel{
			channel.New(cfg.AtoB, audio.SampleRate),
			channel.New(cfg.BtoA, audio.SampleRate),
		},
		gain: [2]float64{1, 1},
		floorGen: [2]*lcgNoise{
			newLCGNoise(specs[EndA].NoiseSeed),
			newLCGNoise(specs[EndB].NoiseSeed),
		},
		intfGen: [2]*lcgNoise{
			newLCGNoise(deriveSeed(cfg.Seed, 0x11)),
			newLCGNoise(deriveSeed(cfg.Seed, 0x12)),
		},
		capCh: [2]chan []int16{
			make(chan []int16, deliveryDepth),
			make(chan []int16, deliveryDepth),
		},
		taps: [2]*Tap{newTap(rxA), newTap(rxB)},
	}
	for e := range c.lat {
		c.lat[e] = int64(math.Round(specs[e].CaptureLatency.Seconds() * audio.SampleRate))
		c.deafN[e] = int64(math.Round(specs[e].DeafAfterTX.Seconds() * audio.SampleRate))
	}
	c.cond = sync.NewCond(&c.mu)
	c.devA = &endpoint{c: c, end: EndA}
	c.devB = &endpoint{c: c, end: EndB}
	return c, nil
}

// A is station A's sound card.
func (c *Cable) A() audio.Device { return c.devA }

// B is station B's sound card.
func (c *Cable) B() audio.Device { return c.devB }

// Start begins the mixer; delivery begins here. Cancelling ctx stops the
// cable and closes both capture streams.
func (c *Cable) Start(ctx context.Context) {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.t0 = time.Now()
	c.mu.Unlock()
	go c.run(ctx)
}

// SetGain sets one direction's path gain. Zero is a dead path — the
// silent-ack rig fault. Settable mid-session; the bench faults appeared
// mid-session.
func (c *Cable) SetGain(d Dir, gain float64) {
	c.mu.Lock()
	c.gain[d] = gain
	c.mu.Unlock()
}

// SetInterference sets seeded local QRM at one receiver, as an RMS fraction
// of full scale; 0 turns it off. It exists because it is the only honest way
// to make carrier sense actually give up — the cause of the zombie session,
// not a faked error return.
func (c *Cable) SetInterference(e End, rms float64) {
	c.mu.Lock()
	c.intf[e] = rms
	c.mu.Unlock()
}

// Stats returns a snapshot copy of the health counters.
func (c *Cable) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.stats
	for e, gaps := range st.ReplyGaps {
		st.ReplyGaps[e] = slices.Clone(gaps)
	}
	return st
}

// Elapsed is the cable timeline: reference samples assembled over 48 kHz.
func (c *Cable) Elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return sampleDuration(c.assembledN)
}

// Tap returns the monitor receiver for one direction.
func (c *Cable) Tap(d Dir) *Tap { return c.taps[d] }

func sampleDuration(n int64) time.Duration {
	return time.Duration(n * int64(time.Second) / audio.SampleRate)
}

// run is the mixer: an absolute schedule of t0 + k*chunk, sleep-until-
// deadline. A bare time.Ticker drops ticks under stall; this never loses
// audio content silently — behind schedule it processes ticks back-to-back,
// counts LateTicks and says so in the log.
func (c *Cable) run(ctx context.Context) {
	tickDur := sampleDuration(int64(c.chunk))
	// One warning per stall, not per tick: a 600 ms stall at 10 ms chunks is
	// sixty ticks of catching up, and sixty identical lines bury the one
	// that matters. LateTicks still counts every late tick.
	lateStreak := 0
	for k := int64(0); ; k++ {
		deadline := c.t0.Add(time.Duration(k) * tickDur)
		late := false
		if d := time.Until(deadline); d > 0 {
			if lateStreak > 0 {
				slog.Info("link: mixer caught up", "late_ticks", lateStreak)
				lateStreak = 0
			}
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				c.shutdown()
				return
			}
		} else {
			select {
			case <-ctx.Done():
				c.shutdown()
				return
			default:
			}
			if d <= -tickDur {
				late = true
				if lateStreak == 0 {
					slog.Warn("link: mixer fell behind wall time, catching up", "behind", -d)
				}
				lateStreak++
			}
		}
		c.tick(late)
	}
}

// shutdown marks the cable dead and closes both capture channels. The mixer
// goroutine is the single closer, always.
func (c *Cable) shutdown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dead = true
	for e := range c.capCh {
		if !c.capClosed[e] {
			close(c.capCh[e])
			c.capClosed[e] = true
		}
	}
	c.cond.Broadcast()
}

// tick assembles one chunk interval for both directions.
func (c *Cable) tick(late bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if late {
		c.stats.LateTicks++
	}
	n0 := c.assembledN

	// Source: each end's play timeline for [n0, n0+chunk), digital silence
	// elsewhere. No summing bus — the bench is two cards joined by cables,
	// one transmitter per direction by construction.
	var src [2][]int16
	for e := range src {
		src[e] = c.assembleSource(End(e), n0)
		c.evTx[e] = append(c.evTx[e], src[e]...)
	}

	tSec := float64(n0) / audio.SampleRate
	for d := AtoB; d <= BtoA; d++ {
		c.runDirection(d, src, tSec, n0)
	}

	c.assembledN = n0 + int64(c.chunk)

	// End lifecycle. Closing here, at a tick boundary, keeps a single
	// closer for each capture channel.
	for e := range c.capCh {
		if c.capClosed[e] {
			continue
		}
		if c.closed[e] || (c.capOn[e] && c.capCtx[e].Err() != nil) {
			close(c.capCh[e])
			c.capClosed[e] = true
		}
	}
	c.cond.Broadcast()
}

// assembleSource builds one end's transmit chunk for [n0, n0+chunk) and
// drops plays that interval consumes.
func (c *Cable) assembleSource(e End, n0 int64) []int16 {
	out := make([]int16, c.chunk)
	hi := n0 + int64(c.chunk)
	keep := c.playQ[e][:0]
	c.ownSpans[e] = c.ownSpans[e][:0]
	for _, p := range c.playQ[e] {
		end := p.start + int64(len(p.samples))
		if end <= n0 {
			continue
		}
		if p.start >= hi {
			keep = append(keep, p)
			continue
		}
		lo := max64(p.start, n0)
		cut := min64(end, hi)
		copy(out[lo-n0:cut-n0], p.samples[lo-p.start:cut-p.start])
		c.ownSpans[e] = append(c.ownSpans[e], [2]int64{lo, cut})
		if end > hi {
			keep = append(keep, p)
		} else if end > c.lastEnd[e] {
			c.lastEnd[e] = end
		}
	}
	c.playQ[e] = keep
	return out
}

// runDirection carries one direction through the signal chain: channel,
// pair resampler, direction gain, then receiver assembly in the receiving
// end's clock domain.
func (c *Cable) runDirection(d Dir, src [2][]int16, tSec float64, n0 int64) {
	tx, rx := d.txEnd(), d.rxEnd()

	// The stateful channel is fed the continuous stream, silence included,
	// so Hilbert delay, tilt filter and fade phase advance as on a live
	// receiver — statefulness is channel's documented contract.
	path := c.ch[d].Apply(src[tx])

	work := make([]float64, len(path))
	for i, s := range path {
		work[i] = float64(s)
	}
	work = c.res[d].process(work, pairStep(c.spec[tx].Clock, c.spec[rx].Clock, tSec))

	gain := c.gain[d]
	leak := c.spec[rx].TXLeak
	floorAmp := c.spec[rx].NoiseRMS * 32767
	intfAmp := c.intf[rx] * 32767
	own := src[rx]
	out := make([]int16, len(work))
	deaf := c.deafN[rx] > 0
	for i, v := range work {
		v *= gain
		// Nothing from the air reaches a receiver that is not yet receiving:
		// neither the far end nor interference. Its own floor and the in-rig
		// leak still do.
		muted := deaf && c.receiverDeaf(rx, n0+int64(i))
		if muted {
			v = 0
		}
		// The floor needs no resampling: it is generated in the receiver's
		// own clock domain, one draw per assembled sample.
		v += c.floorGen[rx].next() * floorAmp
		if leak != 0 {
			// The resampled path chunk can be a few samples longer than the
			// reference chunk (+-1500 ppm is +-7 in 4800); holding the last
			// leak sample over that remainder is far below audibility.
			k := i
			if k >= len(own) {
				k = len(own) - 1
			}
			v += leak * float64(own[k])
		}
		if intfAmp != 0 {
			// Drawn even when muted, so a deaf window does not shift the
			// interference that follows it.
			if in := c.intfGen[rx].next() * intfAmp; !muted {
				v += in
			}
		}
		// Clamping is the ADC saturating, as real converters do when
		// collision plus leak overranges.
		out[i] = clamp16(v)
	}

	// The tap sees exactly what the receiving card hears, including chunks
	// that end's radio will discard during its own transmission.
	c.taps[d].observe(out, sampleDuration(n0+int64(c.chunk)))
	c.evCap[rx] = append(c.evCap[rx], out...)

	c.standing[rx] = append(c.standing[rx], out...)
	c.deliver(rx)
}

// receiverDeaf reports whether end e's receiver is not yet receiving at
// cable position pos: it is playing out itself, or its last play ended less
// than DeafAfterTX ago.
func (c *Cable) receiverDeaf(e End, pos int64) bool {
	for _, sp := range c.ownSpans[e] {
		if pos >= sp[0] && pos < sp[1] {
			return true
		}
	}
	le := c.lastEnd[e]
	return le > 0 && pos >= le && pos < le+c.deafN[e]
}

// deliver pushes exact-chunk pieces of the standing buffer into the capture
// channel, keeping CaptureLatency worth of samples standing behind the
// assembly head. The standing buffer also absorbs resampler length skew.
func (c *Cable) deliver(e End) {
	// The minus one forgives the resampler's startup debt: its first chunk
	// is one sample short, because the stream's first sample has no
	// predecessor to interpolate from. Without the allowance the standing
	// buffer sits exactly one sample under the threshold and every delivery
	// quantises a full tick past the configured latency.
	need := c.lat[e] + int64(c.chunk) - 1
	if need < int64(c.chunk) {
		need = int64(c.chunk)
	}
	for int64(len(c.standing[e])) >= need {
		chunk := c.standing[e][:c.chunk:c.chunk]
		c.standing[e] = c.standing[e][c.chunk:]
		if !c.capOn[e] || c.capClosed[e] {
			// A card nobody is reading; discarded silently.
			continue
		}
		select {
		case c.capCh[e] <- chunk:
			if c.overrunStreak[e] > 0 {
				slog.Info("link: capture consumer recovered",
					"end", e.String(), "dropped", c.overrunStreak[e])
				c.overrunStreak[e] = 0
			}
		default:
			// Never fail quietly: a dropped chunk is a hole in the received
			// audio, and without this line it is indistinguishable from a
			// station that never transmitted. One line per stall, though —
			// the Overruns stat carries the exact count.
			c.stats.Overruns[e]++
			if c.overrunStreak[e] == 0 {
				slog.Warn("link: capture chunk dropped, consumer stalled",
					"end", e.String(), "overruns", c.stats.Overruns[e])
			}
			c.overrunStreak[e]++
		}
	}
}

// endpoint is one end's audio.Device.
type endpoint struct {
	c   *Cable
	end End
}

var _ audio.Device = (*endpoint)(nil)

// Play queues samples on this end's play timeline and returns when their
// airtime has elapsed and the mixer has consumed them.
//
// The playout start is sample-exact, not tick-quantised: it is stamped at
// the playhead as of the last tick plus the wall time elapsed since —
// turnaround tests need placement far better than one chunk. Sequential
// plays queue back-to-back.
//
// Two waits shape the return. The cond wait on mixer progress is the
// correctness gate: Play cannot return before the mixer has consumed the
// audio through its final full chunk, even under scheduler stalls. The
// trailing sleep aligns the wall duration with airtime at the reference
// rate. Blocking instead on full consumption of the final partial chunk
// would quantise every Play to the tick grid, skewing every PTT and
// turnaround measurement by up to 100 ms — and unlike a real card, nothing
// here can truncate that tail: unkeying does not reach into the mixer
// queue. Stated approximations: the wall duration uses the reference rate,
// not the local (1+ppm) rate — at most 0.15% of block time at 1500 ppm,
// three orders below TXDelay; all decode-relevant drift is carried by the
// resampler.
func (e *endpoint) Play(samples []int16) error {
	c := e.c
	c.mu.Lock()
	if c.closed[e.end] {
		c.mu.Unlock()
		return fmt.Errorf("link: cable end %s is closed", e.end)
	}
	if c.dead {
		c.mu.Unlock()
		return errors.New("link: cable is stopped")
	}

	if !c.started {
		// Blocking here would strand the caller forever: delivery begins at
		// Start, and a cable nobody started has no mixer to make progress.
		c.mu.Unlock()
		return errors.New("link: cable is not started")
	}

	// Identical to assembledN plus wall-since-last-deadline: the mixer
	// assembles the interval beginning at each deadline, so its playhead
	// leads the wall clock by up to one chunk.
	start := int64(math.Round(time.Since(c.t0).Seconds() * audio.SampleRate))
	if start < 0 {
		start = 0
	}
	start += int64(c.chunk)
	if start < c.queueEnd[e.end] {
		start = c.queueEnd[e.end]
	}
	if other := c.queueEnd[1-e.end]; other > 0 && start > other {
		c.stats.ReplyGaps[e.end] = append(c.stats.ReplyGaps[e.end], sampleDuration(start-other))
	}
	cp := append([]int16(nil), samples...)
	c.playQ[e.end] = append(c.playQ[e.end], play{start: start, samples: cp})
	endPos := start + int64(len(cp))
	c.queueEnd[e.end] = endPos
	c.stats.Plays[e.end]++
	c.stats.TxSamples[e.end] += int64(len(cp))

	for c.assembledN < endPos-int64(c.chunk) && !c.closed[e.end] && !c.dead {
		c.cond.Wait()
	}
	if c.assembledN < endPos-int64(c.chunk) {
		c.mu.Unlock()
		return fmt.Errorf("link: cable end %s closed during Play", e.end)
	}
	deadline := c.t0.Add(sampleDuration(endPos - int64(c.chunk)))
	c.mu.Unlock()

	if d := time.Until(deadline); d > 0 {
		time.Sleep(d)
	}
	return nil
}

// Capture returns this end's delivery stream: continuous from Start until
// ctx is cancelled or the end is closed, never pausing at silence or during
// anyone's Play. Chunks delivered before Capture is called are discarded
// silently — a card nobody is reading. Callable once per end.
func (e *endpoint) Capture(ctx context.Context) (<-chan []int16, error) {
	c := e.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed[e.end] {
		return nil, fmt.Errorf("link: cable end %s is closed", e.end)
	}
	if c.capOn[e.end] {
		return nil, fmt.Errorf("link: cable end %s is already capturing: it is one card, not two", e.end)
	}
	c.capOn[e.end] = true
	c.capCtx[e.end] = ctx
	return c.capCh[e.end], nil
}

// Close is idempotent. It marks the end dead and errors out Play waiters;
// the mixer closes the capture channel at the next tick boundary — device
// death, exactly as with real backends — and keeps serving the other end.
//
// Audio a returned Play has already been credited for is NOT dropped: a
// real card that reported samples played out cannot un-play them, so the
// queue keeps everything below the returned-Play watermark and the mixer
// airs it. A still-waiting Play loses its unaired tail — that is the card
// dying mid-playout, and the waiter is told so.
func (e *endpoint) Close() error {
	c := e.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed[e.end] {
		return nil
	}
	c.closed[e.end] = true
	// Play returns once assembledN >= endPos-chunk, so everything below
	// this line belongs to a Play that has already returned.
	cut := c.assembledN + int64(c.chunk)
	keep := c.playQ[e.end][:0]
	for _, p := range c.playQ[e.end] {
		end := p.start + int64(len(p.samples))
		switch {
		case end <= cut:
			keep = append(keep, p)
		case p.start < cut:
			p.samples = p.samples[:cut-p.start]
			keep = append(keep, p)
		}
	}
	c.playQ[e.end] = keep
	// A cable that was never started has no mixer to do the closing; the
	// capClosed guard keeps the single-closer discipline if Start comes
	// later anyway.
	if !c.started && !c.capClosed[e.end] {
		close(c.capCh[e.end])
		c.capClosed[e.end] = true
	}
	c.cond.Broadcast()
	return nil
}

func (e *endpoint) String() string {
	return "cable end " + e.end.String()
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
