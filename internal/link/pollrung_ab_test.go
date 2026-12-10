package link

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// Measuring the poll one rung down, on a path with no margin at the rung the
// transfer opens on.
//
// Measured on the air 2026-09-29: sixteen 2000-byte transfers, adaptive,
// opening at QAM16-3/4. 41 of 78 frames failed at that rung and none of 54 at
// QAM16-1/2 on the same raw errors, and the transfer time followed the polled
// frames: the twelve runs in which a poll died waited out an unanswered group
// and took 39-54 s, the four in which none did 19-26 s. The diagnosis put two
// audio faults under it — mains hum riding the far carrier, whose lines sat
// beside the weakest carriers, and a compressive nonlinearity in one
// direction.
//
// This rebuilds both on the cable and moves the same 2000 bytes through a
// full stack at each end. It is opt-in (STERNA_POLLRUNG_AB=1) because every
// transfer runs in real time, and it prints one JSON line per transfer rather
// than asserting a threshold: the comparison is the point, and it is made by
// running this same file in two trees — the change and the commit before it —
// alternately, run by run. The file compiles in both: it reaches the per-frame
// rung capability only through interface assertions.
//
// STERNA_POLLRUNG_IMPAIR picks the path (hum, clip or clean), STERNA_POLLRUNG_SEED
// the run, STERNA_POLLRUNG_BYTES the transfer size, and STERNA_POLLRUNG_HIDE=1
// hides the capability from the session, which in the change's tree is the
// behaviour before it.

// abAnyRadioCarriers is the anyradio profile's carrier count, bins 22-57: the
// hum's level is stated against one carrier's share of the signal, because
// each line interferes with the carrier beside it. The level itself is not the
// measured one; it is calibrated to the measured failure rate below.
const abAnyRadioCarriers = 36

// humComb is mains hum riding a transmitter's audio: every harmonic of a
// fundamental near 50 Hz across the voice band, the 100 Hz family stronger
// than the odd 50 Hz family. Measured 2026-09-29: a fundamental of 49.965 to
// 50.040 Hz, following the grid; lines 6-13 Hz from the carriers at 1312,
// 1406, 1594, 1688 and 2109 Hz, 13-17 dB above the rest of the residual during
// frames; and removing a fitted comb alone took one direction's QAM16-3/4
// failures from 16 of 36 frames to none.
type humComb struct {
	f0 float64
	// One rotating phasor per harmonic, advanced a sample at a time, rather
	// than a sine per harmonic per sample: this runs on the transmit path,
	// ahead of every key-up, and the hum has to stay continuous across them.
	amp      []float64
	re, im   []float64
	stepRe   []float64
	stepIm   []float64
	produced int
}

// newHumComb places the 100 Hz lines lineDB against one carrier's power in a
// frame of the given RMS, and the odd 50 Hz lines 10 dB under them — a
// modelling choice; the measurement says only that they were weaker.
func newHumComb(seed int64, frameRMS, lineDB float64) *humComb {
	rng := rand.New(rand.NewSource(seed))
	h := &humComb{f0: 49.965 + 0.075*rng.Float64()}
	even := math.Sqrt(2*frameRMS*frameRMS/abAnyRadioCarriers) * math.Pow(10, lineDB/20)
	for k := 6; k <= 56; k++ { // 300-2800 Hz, the narrow-FM voice band
		a := even
		if k%2 == 1 {
			a *= math.Pow(10, -10.0/20)
		}
		ph := 2 * math.Pi * rng.Float64()
		w := 2 * math.Pi * float64(k) * h.f0 / audio.SampleRate
		h.amp = append(h.amp, a)
		h.re, h.im = append(h.re, math.Cos(ph)), append(h.im, math.Sin(ph))
		h.stepRe, h.stepIm = append(h.stepRe, math.Cos(w)), append(h.stepIm, math.Sin(w))
	}
	return h
}

// add returns s with the hum summed in, saturating as a converter does.
func (h *humComb) add(s []int16) []int16 {
	out := make([]int16, len(s))
	for i, v := range s {
		x := float64(v)
		for k, a := range h.amp {
			x += a * h.im[k]
			h.re[k], h.im[k] = h.re[k]*h.stepRe[k]-h.im[k]*h.stepIm[k],
				h.re[k]*h.stepIm[k]+h.im[k]*h.stepRe[k]
		}
		out[i] = clamp16(x)
		if h.produced++; h.produced%audio.SampleRate == 0 {
			// Renormalise once a second, or rounding walks the amplitude.
			for k := range h.re {
				m := math.Hypot(h.re[k], h.im[k])
				h.re[k], h.im[k] = h.re[k]/m, h.im[k]/m
			}
		}
	}
	return out
}

// humDevice puts the hum on everything a station transmits. On the air it was
// in the received audio only while the far carrier was up, and absent from
// both stations' own captures while they transmitted: it rides the carrier.
type humDevice struct {
	audio.Device
	mu  sync.Mutex
	hum *humComb
}

func (d *humDevice) Play(s []int16) error {
	d.mu.Lock()
	s = d.hum.add(s)
	d.mu.Unlock()
	return d.Device.Play(s)
}

// abImpairment is one direction's path, the data direction; the other
// direction is narrow FM and clean.
type abImpairment struct {
	name  string
	path  channel.Config
	hum   bool    // hum rides the data direction's carrier
	humDB float64 // the 100 Hz lines against one carrier's power
}

// Calibrated with TestPollRungImpairmentsAreCalibrated to fail about half the
// 448-byte QAM16-3/4 frames and almost none at QAM16-1/2, the measured shape.
func abImpairmentNamed(t *testing.T, name string) abImpairment {
	t.Helper()
	p := channel.NarrowFM
	p.ClockPPM = 0 // clocks belong to the stations on the cable
	switch name {
	case "hum":
		return abImpairment{name: name, path: p, hum: true, humDB: abHumDB}
	case "clip":
		p.SNRdB, p.ClipLevel = abClipSNR, abClipLevel
		return abImpairment{name: name, path: p}
	case "clean":
		return abImpairment{name: name, path: p}
	}
	t.Fatalf("no impairment named %q", name)
	return abImpairment{}
}

// The calibrated points; see TestPollRungImpairmentsAreCalibrated.
const (
	abHumDB     = -11.25
	abClipSNR   = 15.0
	abClipLevel = 0.13
)

// frameRMS is the RMS of a full-size anyradio frame at mode.
func frameRMS(t *testing.T, mode string) float64 {
	t.Helper()
	w := abWaveformAt(t, mode)
	p := make([]byte, w.MaxPayload())
	rand.New(rand.NewSource(1)).Read(p)
	pcm, err := w.Modulate(p)
	if err != nil {
		t.Fatal(err)
	}
	var s float64
	for _, v := range pcm {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(len(pcm)))
}

func abWaveformAt(t *testing.T, mode string) *ofdm.Waveform {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for w.TxMode() != mode {
		if !w.StepDown() {
			t.Fatalf("%s is not below QAM16-3/4", mode)
		}
	}
	return w
}

// impairedFrames sends pairs identical full-size frames at mode through imp,
// as the cable would — the channel fed in 100 ms chunks, then the receiving
// card's -60 dBFS floor — and reports how many failed, and in how many pairs
// both copies failed.
func impairedFrames(t *testing.T, imp abImpairment, mode string, pairs int, seed int64) (failed, both int) {
	t.Helper()
	w := abWaveformAt(t, mode)
	var hum *humComb
	if imp.hum {
		hum = newHumComb(seed, frameRMS(t, "QAM16-3/4"), imp.humDB)
	}
	rng := rand.New(rand.NewSource(seed))
	var stream []int16
	var want [][]byte
	stream = append(stream, make([]int16, audio.SampleRate)...)
	for i := 0; i < pairs; i++ {
		p := make([]byte, w.MaxPayload())
		rng.Read(p)
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 2; k++ {
			tx := append(append([]int16(nil), pcm...), make([]int16, 2400)...)
			if hum != nil {
				tx = hum.add(tx)
			}
			want = append(want, p)
			stream = append(stream, tx...)
			stream = append(stream, make([]int16, 48*400)...)
		}
	}
	stream = append(stream, make([]int16, audio.SampleRate)...)

	cfg := imp.path
	cfg.Seed = seed
	ch := channel.New(cfg, audio.SampleRate)
	floor := newLCGNoise(uint64(seed) + 1) //nolint:gosec // a seed
	rx := w.NewRx()
	var got [][]byte
	for lo := 0; lo < len(stream); lo += 4800 {
		out := ch.Apply(stream[lo:min(lo+4800, len(stream))])
		for i := range out {
			out[i] = clamp16(float64(out[i]) + floor.next()*0.001*32767)
		}
		got = append(got, rx.Process(out)...)
	}
	ok := map[int]bool{}
	gi := 0
	for i, p := range want {
		if gi < len(got) && bytes.Equal(got[gi], p) {
			ok[i] = true
			gi++
		}
	}
	for i := 0; i < pairs; i++ {
		a, b := !ok[2*i], !ok[2*i+1]
		if a {
			failed++
		}
		if b {
			failed++
		}
		if a && b {
			both++
		}
	}
	return failed, both
}

// The impairments have to present the measured shape, or the comparison
// measures something else: about half the QAM16-3/4 frames lost and almost
// none at QAM16-1/2. Checked before the numbers are believed, over three hum
// and noise seeds because the hum's lines move with its fundamental, and it
// fails loudly if a change anywhere in the chain moves them.
//
// The two paths differ in the way the two measured directions did. The hum
// lands on different cells of each frame, so a copy's loss mostly does not
// repeat on the next; the clip is a fixed function of the frame, so it mostly
// does — as 57-83% of one direction's error repeated between identical copies.
func TestPollRungImpairmentsAreCalibrated(t *testing.T) {
	if os.Getenv("STERNA_POLLRUNG_AB") == "" {
		t.Skip("set STERNA_POLLRUNG_AB=1 to calibrate the poll-rung comparison's paths")
	}
	const pairs = 20
	for _, name := range []string{"hum", "clip"} {
		imp := abImpairmentNamed(t, name)
		var top, both, down int
		for seed := int64(1); seed <= 3; seed++ {
			f, b := impairedFrames(t, imp, "QAM16-3/4", pairs, seed)
			d, _ := impairedFrames(t, imp, "QAM16-1/2", pairs, seed)
			top, both, down = top+f, both+b, down+d
		}
		n := 3 * 2 * pairs
		t.Logf("%-5s QAM16-3/4 %2d/%d frames failed (pairs losing both copies: %d)   QAM16-1/2 %d/%d",
			name, top, n, both, down, n)
		if r := float64(top) / float64(n); r < 0.3 || r > 0.7 {
			t.Errorf("%s: QAM16-3/4 loses %.0f%% of frames; the comparison wants about half", name, 100*r)
		}
		if r := float64(down) / float64(n); r > 0.03 {
			t.Errorf("%s: QAM16-1/2 loses %.0f%% of frames; the comparison wants almost none", name, 100*r)
		}
	}
}

// TestPollRungCalibrationSweep is the search the constants above came from.
func TestPollRungCalibrationSweep(t *testing.T) {
	if os.Getenv("STERNA_POLLRUNG_SWEEP") == "" {
		t.Skip("set STERNA_POLLRUNG_SWEEP=1 to re-run the impairment search")
	}
	const pairs = 30
	p := channel.NarrowFM
	p.ClockPPM = 0
	for _, seed := range []int64{1, 2} {
		for _, db := range []float64{-11.8, -11.5, -11.2, -11.0, -10.8} {
			imp := abImpairment{name: "hum", path: p, hum: true, humDB: db}
			top, both := impairedFrames(t, imp, "QAM16-3/4", pairs, seed)
			down, _ := impairedFrames(t, imp, "QAM16-1/2", pairs, seed)
			t.Logf("seed %d hum %+5.1f dB: QAM16-3/4 %2d/%d (both %d)  QAM16-1/2 %2d/%d", seed, db, top, 2*pairs, both, down, 2*pairs)
		}
		for _, clip := range []float64{0.135, 0.1325, 0.13} {
			q := p
			q.SNRdB, q.ClipLevel = 15, clip
			imp := abImpairment{name: "clip", path: q}
			top, both := impairedFrames(t, imp, "QAM16-3/4", pairs, seed)
			down, _ := impairedFrames(t, imp, "QAM16-1/2", pairs, seed)
			t.Logf("seed %d clip %.4f: QAM16-3/4 %2d/%d (both %d)  QAM16-1/2 %2d/%d", seed, clip, top, 2*pairs, both, down, 2*pairs)
		}
	}
}

// abSent is one data frame as a station's session handed it to the radio,
// and abHeard one the far station's radio handed up.
type abSent struct {
	at   time.Time
	tx   int // which transmission, from 1
	seq  uint16
	poll bool
	rung string
}

type abHeard struct {
	at  time.Time
	seq uint16
}

type abRecord struct {
	mu    sync.Mutex
	txs   int
	sent  []abSent
	heard []abHeard
}

func (r *abRecord) transmitted(frames [][]byte, modes []string, cur string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	data := false
	for i, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil || f.Type != wire.TypeData {
			continue
		}
		if !data {
			r.txs++
			data = true
		}
		rung := cur
		if i < len(modes) && modes[i] != "" {
			rung = modes[i]
		}
		r.sent = append(r.sent, abSent{at: now, tx: r.txs, seq: f.Seq,
			poll: f.Flags&wire.FlagPoll != 0, rung: rung})
	}
}

func (r *abRecord) received(raw []byte) {
	if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeData {
		r.mu.Lock()
		r.heard = append(r.heard, abHeard{at: time.Now(), seq: f.Seq})
		r.mu.Unlock()
	}
}

// abTx is the transceiver a session runs over in this comparison: the radio,
// with every data frame it sends and hears recorded on the way past.
//
// It has to name its SendBatchAt itself, and reach the radio's through an
// interface assertion, so this file compiles in the tree before the change as
// well as after it; the radio's BatchFitsAt, where it exists, is promoted.
type abTx struct {
	*radio.Radio
	sent   *abRecord
	heard  *abRecord
	frames chan []byte
}

func (x *abTx) Send(ctx context.Context, frame []byte) error {
	return x.SendBatch(ctx, [][]byte{frame})
}

func (x *abTx) SendBatch(ctx context.Context, frames [][]byte) error {
	x.sent.transmitted(frames, nil, x.Radio.TxMode())
	return x.Radio.SendBatch(ctx, frames)
}

func (x *abTx) SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error {
	rb, ok := any(x.Radio).(interface {
		SendBatchAt(context.Context, [][]byte, []string) error
	})
	if !ok {
		return fmt.Errorf("link: this radio cannot put frames at their own rungs")
	}
	x.sent.transmitted(frames, modes, x.Radio.TxMode())
	return rb.SendBatchAt(ctx, frames, modes)
}

func (x *abTx) Frames() <-chan []byte { return x.frames }

func (x *abTx) tee() {
	defer close(x.frames)
	for raw := range x.Radio.Frames() {
		x.heard.received(raw)
		x.frames <- raw
	}
}

// abTxHidden hides the per-frame capability: its SendBatchAt has another
// signature, so the session sees a radio that cannot mix rungs.
type abTxHidden struct{ *abTx }

func (abTxHidden) SendBatchAt() {}

// abLog keeps every record a station logs, for the counts the harness reads.
type abLog struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *abLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *abLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.recs = append(h.recs, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *abLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *abLog) WithGroup(string) slog.Handler      { return h }

func (h *abLog) count(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.recs {
		if r.Message == msg {
			n++
		}
	}
	return n
}

// airtime sums the modulated airtime of the station's transmissions, and of
// those that carried more than minBytes.
func (h *abLog) airtime(minBytes int) (all, big time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.recs {
		if r.Message != "transmitting" {
			continue
		}
		var d time.Duration
		var n int64
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "airtime":
				d = a.Value.Duration()
			case "bytes":
				n = a.Value.Int64()
			}
			return true
		})
		all += d
		if n > int64(minBytes) {
			big += d
		}
	}
	return all, big
}

type abStation struct {
	sess   *arq.Session
	radio  *radio.Radio
	modem  *ofdm.Waveform
	tx     *abTx
	log    *abLog
	events *eventLog
}

// newABStation is a station as cmd/sterna builds one — anyradio, a QAM16-3/4
// ceiling, adaptive, the shipped radio and session defaults (a 500 ms lead, a
// 4 s acknowledgement timeout, a window of four) — except that its busy
// threshold is fixed, so the squelch needs no settling.
func newABStation(t *testing.T, call string, dev audio.Device, hide bool) *abStation {
	t.Helper()
	modem, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rcfg := radio.DefaultConfig()
	rcfg.BusyThreshold = 0.05
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = call
	lcfg.Adapt = true
	lcfg.MaxPayload = modem.MaxPayload() - dataFrameOverhead(t)

	lg := &abLog{}
	logger := slog.New(lg)
	k := &seqKeyer{}
	rad := radio.New(rcfg, &keyedDevice{Device: dev, t: t, call: call, keyer: k}, k, modem, nil)
	rad.SetLogger(logger)
	x := &abTx{Radio: rad, sent: &abRecord{}, heard: &abRecord{}, frames: make(chan []byte, 32)}
	var tx arq.Transceiver = x
	if hide {
		tx = abTxHidden{x}
	}
	sess, err := arq.New(lcfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetLogger(logger)

	ctx, cancel := context.WithCancel(context.Background())
	if err := rad.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	go x.tee()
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
	return &abStation{sess: sess, radio: rad, modem: modem, tx: x, log: lg, events: events}
}

func (s *abStation) waitClear(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, ready := s.radio.Squelch(); ready && !s.radio.Busy() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the channel never went clear")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// abResult is one transfer, as the comparison scores it.
type abResult struct {
	Arm    string `json:"arm"`
	Impair string `json:"impair"`
	Seed   int64  `json:"seed"`
	Bytes  int    `json:"bytes"`

	Completed bool    `json:"completed"`
	Seconds   float64 `json:"seconds"`   // Send until the far end holds every byte
	SendSecs  float64 `json:"send_secs"` // Send until it returned
	Failure   string  `json:"failure,omitempty"`

	Timeouts  int  `json:"timeouts"`   // groups retransmitted after drawing no reply
	DataTxs   int  `json:"data_txs"`   // transmissions carrying data
	FirstPoll bool `json:"first_poll"` // the first group's polled frame was heard

	AirData float64 `json:"air_data"` // modulated seconds of the sender's data transmissions
	AirSend float64 `json:"air_send"` // all the sender's transmissions
	AirRecv float64 `json:"air_recv"` // all the receiver's

	// Frames is, per rung, how many data frames went at it and how many of
	// those the far end heard; First is the same for first copies only.
	Frames map[string][2]int `json:"frames"`
	First  map[string][2]int `json:"first"`
	Story  string            `json:"story"`
	Final  string            `json:"final"`

	Overruns  int     `json:"overruns"`
	LateTicks int     `json:"late_ticks"`
	StallSecs float64 `json:"stall_secs"`
	Void      string  `json:"void,omitempty"`
}

func abEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// TestPollRungAB moves one transfer and prints its score. Run it alternately
// from two trees; see the top of this file.
func TestPollRungAB(t *testing.T) {
	if os.Getenv("STERNA_POLLRUNG_AB") == "" {
		t.Skip("set STERNA_POLLRUNG_AB=1 to run the poll-rung comparison (real time, one transfer per run)")
	}
	requireRealtime(t, "QAM16-3/4", 0)
	imp := abImpairmentNamed(t, os.Getenv("STERNA_POLLRUNG_IMPAIR"))
	seed := int64(abEnvInt("STERNA_POLLRUNG_SEED", 1))
	size := abEnvInt("STERNA_POLLRUNG_BYTES", 2000)
	hide := os.Getenv("STERNA_POLLRUNG_HIDE") == "1"
	arm := os.Getenv("STERNA_POLLRUNG_ARM")
	if hide {
		arm += "-hidden"
	}
	res := abTransfer(t, imp, seed, size, hide)
	res.Arm = arm
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("POLLRUNG-AB %s", out)
}

func abTransfer(t *testing.T, imp abImpairment, seed int64, size int, hide bool) abResult {
	t.Helper()
	res := abResult{Impair: imp.name, Seed: seed, Bytes: size}

	back := channel.NarrowFM
	back.ClockPPM = 0
	back.Seed = 200 + seed
	fwd := imp.path
	fwd.Seed = 100 + seed
	c, err := New(Config{AtoB: fwd, BtoA: back, Seed: 300 + seed})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testCtx(t)
	var devA audio.Device = c.A()
	if imp.hum {
		devA = &humDevice{Device: c.A(), hum: newHumComb(seed, frameRMS(t, "QAM16-3/4"), imp.humDB)}
	}
	a := newABStation(t, "TESTA", devA, hide)
	b := newABStation(t, "TESTB", c.B(), hide)
	c.Start(ctx)
	a.waitClear(t)
	b.waitClear(t)
	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		res.Failure = "connect: " + err.Error()
		return res
	}

	data := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(data)
	started := time.Now()
	sendDone := make(chan error, 1)
	go func() { sendDone <- a.sess.Send(data) }()

	// No fixed receiver timeout: the transfer ends when the far end holds
	// every byte or the sender gives up. The deadline below is a hang guard
	// and is reported as such, never scored as a loss.
	const pollEvery = 50 * time.Millisecond
	var stall time.Duration
	sendErr, sendReturned := error(nil), time.Duration(0)
	for {
		if got := b.events.received(); len(got) >= size {
			res.Completed = bytes.Equal(got[:size], data)
			res.Seconds = time.Since(started).Seconds()
			break
		}
		select {
		case err := <-sendDone:
			sendErr, sendReturned = err, time.Since(started)
			sendDone = nil
		default:
		}
		if sendDone == nil && sendErr != nil {
			res.Failure = "the sender gave up: " + sendErr.Error()
			res.Seconds = time.Since(started).Seconds()
			break
		}
		if time.Since(started) > 10*time.Minute {
			res.Failure = "hang guard: nothing finished in ten minutes"
			res.Seconds = time.Since(started).Seconds()
			break
		}
		before := time.Now()
		time.Sleep(pollEvery)
		if late := time.Since(before) - pollEvery; late > 0 {
			stall += late
		}
	}
	if sendDone != nil {
		select {
		case <-sendDone:
			sendReturned = time.Since(started)
		case <-time.After(2 * time.Minute):
		}
	}
	res.SendSecs = sendReturned.Seconds()

	res.Timeouts = a.log.count("no acknowledgement; retransmitting")
	airSend, airData := a.log.airtime(100)
	airRecv, _ := b.log.airtime(100)
	res.AirSend, res.AirData, res.AirRecv = airSend.Seconds(), airData.Seconds(), airRecv.Seconds()
	res.Final = a.radio.TxMode()
	st := c.Stats()
	res.Overruns = st.Overruns[EndA] + st.Overruns[EndB]
	res.LateTicks = st.LateTicks
	res.StallSecs = stall.Seconds()
	if why := starvationReason(transferResult{completed: false, overruns: res.Overruns,
		lateTicks: res.LateTicks, stall: stall, elapsed: time.Duration(res.Seconds * float64(time.Second))}, 0); why != "" {
		res.Void = why
	}
	abScoreFrames(&res, a.tx.sent, b.tx.heard)
	return res
}

// abScoreFrames matches every data frame the sender put on the air to whether
// the far end heard it: a copy was heard if the far end decoded its sequence
// number after that transmission began and before the next copy of it did.
func abScoreFrames(res *abResult, sent, heard *abRecord) {
	sent.mu.Lock()
	s := append([]abSent(nil), sent.sent...)
	sent.mu.Unlock()
	heard.mu.Lock()
	h := append([]abHeard(nil), heard.heard...)
	heard.mu.Unlock()

	res.Frames, res.First = map[string][2]int{}, map[string][2]int{}
	copies := map[uint16]int{}
	var story []string
	for i, f := range s {
		var next time.Time
		for _, g := range s[i+1:] {
			if g.seq == f.seq {
				next = g.at
				break
			}
		}
		ok := false
		for _, x := range h {
			if x.seq == f.seq && x.at.After(f.at) && (next.IsZero() || x.at.Before(next)) {
				ok = true
				break
			}
		}
		tally := func(m map[string][2]int) {
			v := m[f.rung]
			v[0]++
			if ok {
				v[1]++
			}
			m[f.rung] = v
		}
		tally(res.Frames)
		if copies[f.seq] == 0 {
			tally(res.First)
		}
		copies[f.seq]++
		if f.tx == 1 && f.poll {
			res.FirstPoll = ok
		}
		mark := ""
		if !ok {
			mark = "x"
		}
		if f.poll {
			mark += "P"
		}
		if i == 0 || s[i-1].tx != f.tx {
			story = append(story, "|")
		}
		story = append(story, fmt.Sprintf("%d@%s%s", f.seq, abShort(f.rung), mark))
	}
	if len(s) > 0 {
		res.DataTxs = s[len(s)-1].tx
	}
	res.Story = strings.Join(story, " ")
}

func abShort(rung string) string {
	return map[string]string{
		"BPSK-1/2": "b12", "QPSK-1/2": "q12", "QPSK-3/4": "q34",
		"QAM16-1/2": "16h", "QAM16-3/4": "16t", "QAM64-1/2": "64h",
		"QAM64-3/4": "64t", "QAM256-3/4": "256",
	}[rung]
}

// TestPollRungABSummary reads POLLRUNG-AB lines back from a file of the
// collected output and tabulates them by arm. Kept here so the scoring and the
// table cannot drift apart.
func TestPollRungABSummary(t *testing.T) {
	path := os.Getenv("STERNA_POLLRUNG_RESULTS")
	if path == "" {
		t.Skip("set STERNA_POLLRUNG_RESULTS to a file of POLLRUNG-AB lines to tabulate them")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][]abResult{}
	for _, line := range strings.Split(string(raw), "\n") {
		i := strings.Index(line, "POLLRUNG-AB ")
		if i < 0 {
			continue
		}
		var r abResult
		if err := json.Unmarshal([]byte(line[i+len("POLLRUNG-AB "):]), &r); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		by[r.Impair+" "+r.Arm] = append(by[r.Impair+" "+r.Arm], r)
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		rs := by[k]
		var secs, sendSecs []float64
		var timeouts, withTimeout, done, void int
		var air, airRecv float64
		rung := map[string][2]int{}
		for _, r := range rs {
			if r.Void != "" {
				void++
				continue
			}
			if r.Completed {
				done++
			}
			secs = append(secs, r.Seconds)
			sendSecs = append(sendSecs, r.SendSecs)
			timeouts += r.Timeouts
			if r.Timeouts > 0 {
				withTimeout++
			}
			air += r.AirData
			airRecv += r.AirRecv
			for m, v := range r.First {
				w := rung[m]
				rung[m] = [2]int{w[0] + v[0], w[1] + v[1]}
			}
		}
		sort.Float64s(secs)
		sort.Float64s(sendSecs)
		n := len(secs)
		if n == 0 {
			continue
		}
		// Both times, because they answer different questions: seconds is
		// until the far end holds every byte, send_secs until the sender's
		// Send returned. A lost acknowledgement leaves the first unchanged and
		// costs the second a whole timeout, so reverse-path loss shows only in
		// send_secs.
		t.Logf("%-18s n=%d void=%d completed=%d  runs with a timeout %d  timeouts %d  "+
			"seconds median %.1f (min %.1f max %.1f)  send_secs median %.1f (max %.1f)  "+
			"data airtime mean %.2f s  ack airtime mean %.2f s  first copies heard %v",
			k, n, void, done, withTimeout, timeouts, secs[n/2], secs[0], secs[n-1],
			sendSecs[n/2], sendSecs[n-1], air/float64(n), airRecv/float64(n), rung)
	}
}
