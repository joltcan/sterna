package link

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/bench"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/wire"
)

// A station is one end's complete stack — modem, radio, session — on one end
// of the cable. Session tests build two and let them talk; nothing between
// them is faked, which is the whole point: every bench failure this harness
// exists for lived in the seams a frame-level fake cuts away.

// seqKeyer is a ptt.Keyer that records what it was asked to do and when.
//
// keyedDevice below consults it on every Play, so the ordering the radio
// promises — audio only ever leaves a keyed transmitter — is enforced on
// every transmission of every session test, not just where someone
// remembered to check.
type seqKeyer struct {
	mu     sync.Mutex
	keys   []time.Time
	unkeys []time.Time
	on     bool
}

func (k *seqKeyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.on = true
	k.keys = append(k.keys, time.Now())
	return nil
}

func (k *seqKeyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.on = false
	k.unkeys = append(k.unkeys, time.Now())
	return nil
}

func (k *seqKeyer) Close() error   { return nil }
func (k *seqKeyer) String() string { return "test keyer" }

func (k *seqKeyer) keyed() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.on
}

// counts reports how many times the transmitter was keyed and unkeyed. A
// station that says it replied but never keyed is a different fault from one
// that keyed into a dead path — the silent-ack case needs both told apart.
func (k *seqKeyer) counts() (keys, unkeys int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.keys), len(k.unkeys)
}

// txSpan is one interval during which this transmitter was keyed.
type txSpan struct{ start, end time.Time }

// spans pairs the key-ups with their key-downs, so two stations' transmissions
// can be laid against each other on one timeline — the only way to prove from
// outside that a collision really happened rather than two transfers that
// merely followed one another closely.
//
// Pairing by index is exact: a radio keys, transmits and unkeys serially, so
// the two slices interleave strictly. A trailing key with no unkey is a
// transmission still in progress and is reported as running to now.
func (k *seqKeyer) spans() []txSpan {
	k.mu.Lock()
	defer k.mu.Unlock()
	// Completed transmissions only. An unfinished key-up has no end, and
	// giving it "now" would let two stations that merely happen to be
	// mid-transmission when they are asked look like they overlapped — which
	// is exactly the thing the collision guard exists to be un-foolable
	// about.
	out := make([]txSpan, 0, len(k.unkeys))
	for i, at := range k.keys {
		if i >= len(k.unkeys) {
			break
		}
		out = append(out, txSpan{start: at, end: k.unkeys[i]})
	}
	return out
}

// eventLog drains the session's event channel on its own goroutine and keeps
// everything. Draining eagerly is not optional: EventData is a blocking emit,
// so a test that only reads events when it happens to look would wedge the
// session loop it is trying to observe.
type eventLog struct {
	mu     sync.Mutex
	events []arq.Event
	data   []byte
}

func (l *eventLog) drain(ch <-chan arq.Event) {
	for ev := range ch {
		l.mu.Lock()
		l.events = append(l.events, ev)
		if ev.Kind == arq.EventData {
			l.data = append(l.data, ev.Data...)
		}
		l.mu.Unlock()
	}
}

func (l *eventLog) snapshot() []arq.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]arq.Event(nil), l.events...)
}

func (l *eventLog) received() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]byte(nil), l.data...)
}

// keyedDevice fails the test if audio ever reaches the cable while PTT is
// down. On a real station that is not a cosmetic ordering question: audio
// sent before the PA is up is audio nobody hears, and it is exactly the kind
// of regression that looks like a decode problem at the far end.
type keyedDevice struct {
	audio.Device
	t     *testing.T
	call  string
	keyer *seqKeyer
}

func (d *keyedDevice) Play(samples []int16) error {
	if !d.keyer.keyed() {
		d.t.Errorf("%s: %d samples reached the cable with PTT down", d.call, len(samples))
	}
	return d.Device.Play(samples)
}

// dataFrameOverhead is what a data frame costs before any host bytes: the
// link layer hands the modem an encoded wire frame, not a raw payload, so a
// station configured for the modem's full MaxPayload builds a PDU the
// waveform refuses. cmd/sterna subtracts exactly this, and a harness that
// did not would be a friendlier channel than the real one.
func dataFrameOverhead(t *testing.T) int {
	t.Helper()
	empty, err := (&wire.Frame{Type: wire.TypeData, Version: wire.Version}).Encode()
	if err != nil {
		t.Fatalf("encoding an empty data frame: %v", err)
	}
	return len(empty)
}

type station struct {
	call   string
	radio  *radio.Radio
	sess   *arq.Session
	modem  *ofdm.Waveform
	keyer  *seqKeyer
	events *eventLog
}

// newStation wires a full stack onto dev and starts it. mut may adjust either
// config before anything is built; measured=true leaves BusyThreshold zero so
// the squelch learns the cable's floor exactly as it does on hardware, which
// costs about two seconds of settling.
//
// The alternative — a threshold of 1.0 and no capture, as the radio's own unit
// tests use — would disable carrier sense, and carrier sense is under test
// here. 0.05 keeps it real (a transmitting peer reads far above it, the floor
// far below) while skipping the settling wait.
func newStation(t *testing.T, call, mode string, dev audio.Device,
	mut func(*radio.Config, *arq.Config, *ofdm.Waveform), measured bool) *station {
	t.Helper()
	return newStationOn(t, call, mode, nil, dev, mut, measured)
}

// newStationOn is newStation on a named carrier profile; nil is the library
// default, DataPort, which is what every session test ran on before a profile
// could be named here. The cable has to be told the same profile
// (Config.Profile) or its monitor taps cannot hear the stations.
func newStationOn(t *testing.T, call, mode string, prof *ofdm.Profile, dev audio.Device,
	mut func(*radio.Config, *arq.Config, *ofdm.Waveform), measured bool) *station {
	t.Helper()

	modem, err := ofdm.NewWaveformProfile(mode, prof)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}

	rcfg := radio.DefaultConfig()
	rcfg.TXDelay = 20 * time.Millisecond
	rcfg.TXTail = 20 * time.Millisecond
	rcfg.SlotTime = 20 * time.Millisecond
	if !measured {
		rcfg.BusyThreshold = 0.05
	}

	lcfg := arq.DefaultConfig()
	lcfg.MyCall = call
	lcfg.Retries = 4

	if mut != nil {
		mut(&rcfg, &lcfg, modem)
	}

	// Derived after mut, never guessed, so a test that lengthens the frame
	// gets a timeout that matches it. A reply cannot arrive before the peer
	// has finished hearing the frame, decoded it, waited out its own carrier
	// sense and keyed: two frame airtimes plus four turnarounds.
	// Compared against the default rather than against zero: DefaultConfig
	// ships a 128-byte payload for the bring-up FSK waveform, so a zero
	// check never fires and every station would quietly run 128-byte frames
	// on a modem built for 1024 — a test named for long frames that never
	// sends one. Left alone only if mut set it deliberately.
	if lcfg.MaxPayload == arq.DefaultConfig().MaxPayload {
		lcfg.MaxPayload = modem.MaxPayload() - dataFrameOverhead(t)
	}
	if lcfg.AckTimeout == arq.DefaultConfig().AckTimeout {
		turnaround := rcfg.TXDelay + rcfg.TXTail + rcfg.SlotTime
		lcfg.AckTimeout = 2*modem.FrameDuration(lcfg.MaxPayload) + 4*turnaround
	}

	k := &seqKeyer{}
	rad := radio.New(rcfg, &keyedDevice{Device: dev, t: t, call: call, keyer: k}, k, modem, nil)
	sess, err := arq.New(lcfg, rad)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	log := stationLogFor(t).logger(call)
	rad.SetLogger(log)
	sess.SetLogger(log)

	ctx, cancel := context.WithCancel(context.Background())
	if err := rad.Start(ctx); err != nil {
		cancel()
		t.Fatalf("%s: %v", call, err)
	}
	events := &eventLog{}
	go events.drain(sess.Events())
	done := make(chan struct{})
	go func() { defer close(done); _ = sess.Run(ctx) }()

	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: session did not stop within 10s of cancellation", call)
		}
		_ = rad.Close()
	})

	return &station{call: call, radio: rad, sess: sess, modem: modem, keyer: k, events: events}
}

// await waits for one event kind, polling rather than reading the channel:
// the event log's drain goroutine owns that channel, and it has to, because
// a blocked emit stalls the session loop.
//
// On expiry it dumps both stations' state before failing. A timeout that
// prints only a deadline tells you nothing about which of the two ends went
// quiet, and that is the whole question.
func (s *station) await(t *testing.T, k arq.EventKind, within time.Duration) arq.Event {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, ev := range s.events.snapshot() {
			if ev.Kind == k {
				return ev
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no %s event within %v\n%s", s.call, eventName(k), within, s.diagnose())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// diagnose describes what this station believes about itself and the channel.
func (s *station) diagnose() string {
	floor, threshold, ready := s.radio.Squelch()
	keys, unkeys := s.keyer.counts()
	kinds := map[arq.EventKind]int{}
	for _, ev := range s.events.snapshot() {
		kinds[ev.Kind]++
	}
	var seen string
	for k, n := range kinds {
		seen += fmt.Sprintf(" %s=%d", eventName(k), n)
	}
	if seen == "" {
		seen = " none"
	}
	return fmt.Sprintf("  %s: state=%s outbound=%d busy=%v level=%.5f "+
		"floor=%.5f threshold=%.5f squelch_ready=%v keyed=%d unkeyed=%d events:%s",
		s.call, s.sess.State(), s.sess.Outbound(), s.radio.Busy(), s.radio.Level(),
		floor, threshold, ready, keys, unkeys, seen)
}

func eventName(k arq.EventKind) string {
	switch k {
	case arq.EventConnected:
		return "CONNECTED"
	case arq.EventDisconnected:
		return "DISCONNECTED"
	case arq.EventData:
		return "DATA"
	case arq.EventPending:
		return "PENDING"
	case arq.EventCancelPending:
		return "CANCELPENDING"
	}
	return fmt.Sprintf("kind(%d)", int(k))
}

// waitClear waits until this station's squelch has settled and the channel is
// quiet — the in-process form of xfer-link.sh's "waiting for both squelches to
// settle", and load-bearing for the same reason: an unmeasured floor counts as
// busy, so a test that transmits before this returns is blocked by its own
// carrier sense and reads as a dead link.
func (s *station) waitClear(t *testing.T, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if _, _, ready := s.radio.Squelch(); ready && !s.radio.Busy() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: channel never went clear within %v\n%s", s.call, within, s.diagnose())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// evidenceOnFailure saves the cable's four streams when a test fails, so a
// session failure can be re-decoded offline exactly as a bench capture is,
// and beside them stations.log, what both stations said at debug level, which
// is where the timing of a failure is (see stationLog). LINK_KEEP_WAV=1
// keeps all of it from a passing run too, and so does a test that calls
// keepEvidence. Where it goes is newEvidenceDir's business.
func evidenceOnFailure(t *testing.T, c *Cable) {
	t.Helper()
	// Taken now and not inside the cleanup: this cleanup is registered
	// before the stations exist and so runs after theirs, by which time a
	// log looked up afresh would be a new and empty one.
	said := stationLogFor(t)
	t.Cleanup(func() {
		if !t.Failed() && !said.keep.Load() && os.Getenv("LINK_KEEP_WAV") != "1" {
			return
		}
		dir, err := newEvidenceDir(t.Name())
		if err != nil {
			t.Logf("could not save evidence: %v", err)
			return
		}
		if err := c.SaveEvidence(dir); err != nil {
			t.Logf("could not save evidence: %v", err)
			return
		}
		if err := said.save(filepath.Join(dir, "stations.log"), c); err != nil {
			t.Logf("could not save the stations' log: %v", err)
		}
		t.Logf("evidence written to %s", dir)
	})
}

// newEvidenceDir makes the directory one run of one test saves into, and it
// is a new one every time: TEST/UTCSTAMP-PID under LINK_EVIDENCE_DIR, or
// under the checkout's debug/link when that is not set.
//
// It used to be debug/link/TEST and nothing more, so each failing run
// replaced the last one's recordings. That is the wrong way round for a
// flake, where the earlier failure is the rare thing, and on 2026-10-06 it
// cost real evidence: a loaded run in a worktree whose debug/ was a symlink
// to the main checkout's overwrote recordings from August that existed
// nowhere else.
//
// The directory is created with Mkdir, which fails on one that exists, so
// "fresh" is something the filesystem guarantees and not something the name
// is trusted for. The name alone is not enough: -count=N fails the same test
// several times in one process, and nothing stops two of those landing in
// the same second.
func newEvidenceDir(test string) (string, error) {
	base := os.Getenv("LINK_EVIDENCE_DIR")
	if base == "" {
		base = filepath.Join("..", "..", "debug", "link")
	}
	// A subtest's name carries slashes, and they are kept as directories:
	// TEST/CASE/RUN reads the way go test prints it.
	parent := filepath.Join(base, filepath.FromSlash(test))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	run := fmt.Sprintf("%s-%d", time.Now().UTC().Format("20060102T150405Z"), os.Getpid())
	for n := 1; ; n++ {
		dir := filepath.Join(parent, run)
		if n > 1 {
			dir = fmt.Sprintf("%s-%d", dir, n)
		}
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return dir, nil
		}
		// Anything but "already there" will not get better by counting, and
		// a thousand runs in one second of one process is a loop, not a test.
		if !errors.Is(err, fs.ErrExist) || n >= 1000 {
			return "", err
		}
	}
}

// requireQuiet fails the test if the cable dropped capture chunks. Every
// session test calls it before believing any other number: a dropped chunk is
// a hole in the received audio, so a run with overruns has measured the test
// machine, not the modem. Same doctrine as the bench scripts, which refuse to
// print a number when a precondition fails.
func requireQuiet(t *testing.T, c *Cable) {
	t.Helper()
	if ov := c.Stats().Overruns; ov[EndA] != 0 || ov[EndB] != 0 {
		// Skip, not fail. This already said the verdict was void and then
		// reported it as a failure, which is a contradiction: a run that
		// measured the machine cannot also be evidence about the modem, in
		// either direction. These tests drive a real-time simulation, so under
		// whole-package load the capture side starves and the cable drops
		// chunks — a hole in the audio, indistinguishable from a station that
		// stopped transmitting. Measured: a test finishing in 17 s alone took
		// 241 under full load and failed on the resulting hole.
		//
		// Failing taught the only lesson a flaky suite can teach, which is to
		// re-run it until it passes, and that habit costs far more than the
		// occasional skipped run.
		t.Skipf("cable dropped capture chunks (A=%d B=%d): this run measured the "+
			"machine, not the modem, and its verdict is void", ov[EndA], ov[EndB])
	}
}

// rtCost is what one burst of a given mode costs this machine.
type rtCost struct {
	airtime time.Duration
	factor  float64
}

var (
	realtimeMu   sync.Mutex
	realtimeSeen = map[string]rtCost{}
)

// sessionShare is the fraction of the delivery buffer's slack one station
// may spend decoding a burst. Two stations and the mixer share this machine,
// so a receiver that could just about keep up alone cannot be assumed to
// keep up in company.
const sessionShare = 0.5

// requireRealtime skips when this machine cannot decode a whole burst inside
// the slack the delivery buffer gives it.
//
// The measure is not "faster than real time" in the abstract: the burst gate
// waits for the quiet that proves a transmission ended, so an entire frame
// is demodulated in one call, at the end. That decode is a stall in the
// consumer, and the cable keeps delivering through it — 800 ms of buffered
// chunks and then drops. So the question is one comparison: does
// airtime/factor fit in the slack? It explains what a blanket factor cannot,
// namely why 1 s frames sail through the race detector on this machine while
// 2.4 s ones do not, at an identical measured 4x.
//
// Cached per mode and frame size.
func requireRealtime(t *testing.T, mode string, blocks int) {
	t.Helper()
	key := fmt.Sprintf("%s/%d", mode, blocks)

	realtimeMu.Lock()
	entry, known := realtimeSeen[key]
	if !known {
		entry = measureRealtime(t, mode, blocks)
		realtimeSeen[key] = entry
	}
	realtimeMu.Unlock()

	slack, budget := realtimeBudget()
	if entry.factor <= 0 {
		t.Skipf("link: a %s frame does not decode on this machine at all", key)
	}
	if decode := entry.decodeCost(); decode > budget {
		t.Skipf("link: decoding one %s burst costs %v here (%v of airtime at %.1fx), "+
			"over the %v this machine may spend against the cable's %v of buffer: "+
			"it would fall behind and the failures would be its own",
			key, decode.Round(time.Millisecond), entry.airtime.Round(time.Millisecond),
			entry.factor, budget, slack)
	}
}

// measureRealtime times three bursts through the modem, right now. The caller
// holds realtimeMu when filling the cache; the post-mortem path calls it
// uncached and deliberately, because the answer it wants is about this moment
// and not about whenever the cache was filled.
func measureRealtime(t *testing.T, mode string, blocks int) rtCost {
	t.Helper()
	w, err := ofdm.NewWaveform(mode)
	if err != nil {
		t.Fatalf("could not build a %s modem to measure with: %v", mode, err)
	}
	if blocks > 0 {
		w.SetPayloadBlocks(blocks)
	}
	entry := rtCost{airtime: w.FrameDuration(w.MaxPayload())}
	for i, r := range bench.Measure(w, []int{w.MaxPayload()}, 3) {
		if !r.Decoded {
			return rtCost{airtime: entry.airtime}
		}
		if i == 0 || r.RealTimeFactor < entry.factor {
			entry.factor = r.RealTimeFactor
		}
	}
	return entry
}

// realtimeBudget is the slack the delivery buffer gives a receiver, and the
// share of it one station may spend decoding.
func realtimeBudget() (slack, budget time.Duration) {
	slack = time.Duration(deliveryDepth) * time.Second * audio.SampleRate / 10 / audio.SampleRate
	return slack, time.Duration(float64(slack) * sessionShare)
}

// decodeCost is how long this machine takes to demodulate one whole burst.
func (c rtCost) decodeCost() time.Duration {
	if c.factor <= 0 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(float64(c.airtime) / c.factor)
}

// benchCable is the cable session tests run on: bench-grade wires, a real
// noise floor at both ends, and 100 ms chunks as ALSA delivers them.
//
// channel.Cable's own ClockPPM is dropped deliberately — the cable rejects a
// per-direction clock, because two independent per-direction offsets can
// disagree about which crystal is fast, which no bench can. Clocks belong to
// the stations, where the two directions stay reciprocal.
func benchCable(t *testing.T, mut func(*Config)) *Cable {
	t.Helper()
	wires := channel.Cable
	wires.ClockPPM = 0
	cfg := Config{
		AtoB: wires,
		BtoA: wires,
		Seed: 20260807,
	}
	if mut != nil {
		mut(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
