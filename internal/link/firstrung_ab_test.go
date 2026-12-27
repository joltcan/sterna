package link

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"time"
)

// The first data rung, measured on paths built to have the shape the air had
// on 2026-11-14: one direction that carries QAM64 and one that does not.
//
// Measured on the air that night (evidence/ceiling-2026-11-14 in the
// maintainer's notes): alder decoded none of the 25 QAM64 frames birch sent,
// 0 of 10 at QAM64-3/4 and 0 of 15 at QAM64-1/2, while QAM16-3/4 went
// through at 0.78 and QAM16-1/2 at 1.00 of first tries; the other way
// QAM64-3/4 went through at 0.72 and QAM64-1/2 at 1.00. A transfer started at
// a QAM64-3/4 ceiling paid one to three group timeouts one way and gained a
// quarter the other.
//
// Two opt-in tests, neither of which asserts a delivery figure:
//
//   - STERNA_FIRSTRUNG_CAL=1 runs TestFirstRungPathCalibration, which
//     modulates frames and decodes them offline, so it is CPU-bound rather
//     than real time, but a sweep of paths still takes a minute.
//     STERNA_FIRSTRUNG_CLIPS is a comma-separated list of clip levels to try
//     in place of the built-in four, and STERNA_FIRSTRUNG_PAIRS the frame
//     pairs per seed (10).
//   - STERNA_FIRSTRUNG_AB=1 runs TestFirstRungAB, which moves one transfer
//     between two stations in real time and prints its score, to be run
//     alternately from two trees. STERNA_FIRSTRUNG_CEIL is the mode ceiling
//     (QAM16-3/4), STERNA_FIRSTRUNG_PATH the path, STERNA_FIRSTRUNG_SEED the
//     seed (1), STERNA_FIRSTRUNG_BYTES the transfer's size (2000),
//     STERNA_FIRSTRUNG_WARM=1 sends one unscored transfer first, and
//     STERNA_FIRSTRUNG_ARM is a label copied into the result.
//
// docs/TESTING.md lists both in its table of sweeps.

// framesThrough sends pairs identical full-size frames at mode, from a
// waveform built at ceiling, through path as the cable would (100 ms chunks,
// then the receiving card's -60 dBFS floor), and reports how many failed.
func framesThrough(t *testing.T, path channel.Config, ceiling, mode string, pairs int, seed int64) (failed int) {
	t.Helper()
	w, err := ofdm.NewWaveformProfile(ceiling, ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for w.TxMode() != mode {
		if !w.StepDown() {
			t.Fatalf("%s is not below %s", mode, ceiling)
		}
	}
	rng := rand.New(rand.NewSource(seed))
	var stream []int16
	var want [][]byte
	stream = append(stream, make([]int16, audio.SampleRate)...)
	for i := 0; i < pairs; i++ {
		// The frame the session would cut at this rung, not the ceiling's.
		pref, _ := w.PayloadHint()
		p := make([]byte, pref)
		rng.Read(p)
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 2; k++ {
			want = append(want, p)
			stream = append(stream, pcm...)
			stream = append(stream, make([]int16, 2400+48*400)...)
		}
	}
	stream = append(stream, make([]int16, audio.SampleRate)...)
	cfg := path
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
	gi := 0
	for _, p := range want {
		if gi < len(got) && bytes.Equal(got[gi], p) {
			gi++
			continue
		}
		failed++
	}
	return failed
}

func TestFirstRungPathCalibration(t *testing.T) {
	if os.Getenv("STERNA_FIRSTRUNG_CAL") == "" {
		t.Skip("set STERNA_FIRSTRUNG_CAL=1 to calibrate the first-rung paths")
	}
	base := channel.NarrowFM
	base.ClockPPM = 0
	type pt struct {
		name string
		p    channel.Config
	}
	var pts []pt
	pts = append(pts, pt{"narrowfm", base})
	clips := []float64{0.2, 0.17, 0.15, 0.14}
	if v := os.Getenv("STERNA_FIRSTRUNG_CLIPS"); v != "" {
		clips = nil
		for _, f := range strings.Split(v, ",") {
			x, err := strconv.ParseFloat(f, 64)
			if err != nil {
				t.Fatal(err)
			}
			clips = append(clips, x)
		}
	}
	for _, clip := range clips {
		q := base
		q.SNRdB, q.ClipLevel = 15, clip
		pts = append(pts, pt{"clip", q})
	}
	modes := []string{"QAM64-3/4", "QAM64-1/2", "QAM16-3/4", "QAM16-1/2"}
	pairs := abEnvInt("STERNA_FIRSTRUNG_PAIRS", 10)
	for _, x := range pts {
		line := ""
		for _, m := range modes {
			f := 0
			for seed := int64(1); seed <= 3; seed++ {
				f += framesThrough(t, x.p, "QAM64-3/4", m, pairs, seed)
			}
			line += " " + m + " " + itoa(6*pairs-f) + "/" + itoa(6*pairs)
		}
		t.Logf("%-9s snr %4.1f clip %.3f evm %4.1f:%s", x.name, x.p.SNRdB, x.p.ClipLevel, x.p.EVMFloorDB, line)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if neg {
		s = "-" + s
	}
	return s
}

// The two calibrated one-way paths (TestFirstRungPathCalibration, 60 frames
// a rung over three seeds): a hard clip at 15 dB, a fixed function of the
// frame as a transmitter's audio limiter is.
const (
	// frGMClip leaves no QAM64 frame decodable (0 of 60 at either code rate),
	// QAM16-3/4 at 47 of 60 and QAM16-1/2 at 60 of 60: birch to alder.
	frGMClip = 0.135
	// frMGClip carries QAM64-3/4 at 41 of 60 and QAM64-1/2 at 60 of 60:
	// alder to birch.
	frMGClip = 0.22
	// frMsg is how much host data one Send carries: the TNC's data port reads
	// up to 4096 bytes at a time (internal/tnc serveData), and chunk size is
	// decided once per Send, so a smaller message would measure a different
	// sizing from the one a station on the air gets.
	frMsg = 4096
)

// frPath is the propagation of each direction for a named shape. The data
// goes A to B; the acknowledgements come back on the other shape, as they did
// on the bench.
func frPath(t *testing.T, name string) (fwd, back channel.Config) {
	t.Helper()
	base := channel.NarrowFM
	base.ClockPPM = 0
	gm, mg := base, base
	gm.SNRdB, gm.ClipLevel = 15, frGMClip
	mg.SNRdB, mg.ClipLevel = 15, frMGClip
	switch name {
	case "gm":
		return gm, mg
	case "mg":
		return mg, gm
	case "clean":
		return base, base
	}
	t.Fatalf("no first-rung path named %q (gm, mg or clean)", name)
	return
}

// newFRStation is newABStation at a chosen ceiling.
func newFRStation(t *testing.T, call, ceiling string, dev audio.Device) *abStation {
	t.Helper()
	modem, err := ofdm.NewWaveformProfile(ceiling, ofdm.AnyRadio)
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
	sess, err := arq.New(lcfg, x)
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
	return &abStation{sess: sess, radio: rad, tx: x, log: lg, events: events}
}

// frResult is abResult with the rung the data opened at and the ceiling.
type frResult struct {
	abResult
	Path     string `json:"path"`
	Ceiling  string `json:"ceiling"`
	Opened   string `json:"opened"`   // the rung of the first data frame on the air
	Sessions int    `json:"sessions"` // transfers in this run; the scored one is the last
	// SilentGroups and SilentLone split Timeouts by what drew no reply: a
	// transmission of two or more frames, which costs a timeout per frame, or
	// a lone frame. Acceptance 2 of the first-rung goal gates the first.
	SilentGroups int `json:"silent_groups"`
	SilentLone   int `json:"silent_lone"`
}

// frSilences splits the sender's unanswered transmissions by how many frames
// were repeated after each.
func frSilences(l *abLog) (groups, lone int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.recs {
		if r.Message != "no acknowledgement; retransmitting" {
			continue
		}
		n := int64(0)
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "seqs" {
				n = a.Value.Int64()
				return false
			}
			return true
		})
		if n > 1 {
			groups++
		} else {
			lone++
		}
	}
	return groups, lone
}

// TestFirstRungAB moves one transfer (or, with STERNA_FIRSTRUNG_WARM=1, two in
// a row between the same stations, scoring the second) and prints its score.
// Run it alternately from two trees, the change and the commit before it.
func TestFirstRungAB(t *testing.T) {
	if os.Getenv("STERNA_FIRSTRUNG_AB") == "" {
		t.Skip("set STERNA_FIRSTRUNG_AB=1 to run the first-rung comparison (real time, one transfer per run)")
	}
	ceiling := os.Getenv("STERNA_FIRSTRUNG_CEIL")
	if ceiling == "" {
		ceiling = "QAM16-3/4"
	}
	requireRealtime(t, ceiling, 0)
	pathName := os.Getenv("STERNA_FIRSTRUNG_PATH")
	seed := int64(abEnvInt("STERNA_FIRSTRUNG_SEED", 1))
	size := abEnvInt("STERNA_FIRSTRUNG_BYTES", 2000)
	warm := os.Getenv("STERNA_FIRSTRUNG_WARM") == "1"

	fwd, back := frPath(t, pathName)
	fwd.Seed, back.Seed = 100+seed, 200+seed
	c, err := New(Config{AtoB: fwd, BtoA: back, Seed: 300 + seed})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testCtx(t)
	a := newFRStation(t, "TESTA", ceiling, c.A())
	b := newFRStation(t, "TESTB", ceiling, c.B())
	c.Start(ctx)
	a.waitClear(t)
	b.waitClear(t)
	b.sess.SetListen(true)

	res := frResult{Path: pathName, Ceiling: ceiling, Sessions: 1}
	if warm {
		// A station that has already talked to this peer, as a service does:
		// the first transfer is not scored, and its records are dropped so
		// the second is scored on its own.
		_ = frMove(t, a, b, seed+1000, size)
		res.Sessions = 2
		a.log.mu.Lock()
		a.log.recs = nil
		a.log.mu.Unlock()
		for _, r := range []*abRecord{a.tx.sent, b.tx.heard} {
			r.mu.Lock()
			r.txs, r.sent, r.heard = 0, nil, nil
			r.mu.Unlock()
		}
		b.events.mu.Lock()
		b.events.data = nil
		b.events.mu.Unlock()
	}
	res.abResult = frMove(t, a, b, seed, size)
	res.Arm = os.Getenv("STERNA_FIRSTRUNG_ARM")
	res.Impair = pathName
	res.SilentGroups, res.SilentLone = frSilences(a.log)
	st := c.Stats()
	res.Overruns = st.Overruns[EndA] + st.Overruns[EndB]
	res.LateTicks = st.LateTicks
	if why := starvationReason(transferResult{completed: false, overruns: res.Overruns,
		lateTicks: res.LateTicks, stall: time.Duration(res.StallSecs * float64(time.Second)),
		elapsed: time.Duration(res.Seconds * float64(time.Second))}, 0); why != "" {
		res.Void = why
	}
	a.tx.sent.mu.Lock()
	if len(a.tx.sent.sent) > 0 {
		res.Opened = a.tx.sent.sent[0].rung
	}
	a.tx.sent.mu.Unlock()
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("FIRSTRUNG-AB %s", out)
}

// frMove connects A to B, sends size bytes from A in frMsg-sized Sends, waits
// for B to hold them all or A to give up, disconnects, and scores it.
func frMove(t *testing.T, a, b *abStation, seed int64, size int) abResult {
	t.Helper()
	res := abResult{Seed: seed, Bytes: size}
	if err := a.sess.Connect("TESTB"); err != nil {
		res.Failure = "connect: " + err.Error()
		return res
	}
	data := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(data)
	base := len(b.events.received())
	started := time.Now()
	sendDone := make(chan error, 1)
	go func() {
		for off := 0; off < len(data); off += frMsg {
			if err := a.sess.Send(data[off:min(off+frMsg, len(data))]); err != nil {
				sendDone <- fmt.Errorf("%d bytes in: %w", off, err)
				return
			}
		}
		sendDone <- nil
	}()
	// No fixed receiver timeout; the ten minutes below is a hang guard and is
	// reported as one, never scored as a loss.
	const pollEvery = 50 * time.Millisecond
	var stall time.Duration
	var sendErr error
	sendReturned := time.Duration(0)
	for {
		if got := b.events.received(); len(got)-base >= size {
			res.Completed = bytes.Equal(got[base:base+size], data)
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
	res.StallSecs = stall.Seconds()
	res.Timeouts = a.log.count("no acknowledgement; retransmitting")
	airSend, airData := a.log.airtime(100)
	airRecv, _ := b.log.airtime(100)
	res.AirSend, res.AirData, res.AirRecv = airSend.Seconds(), airData.Seconds(), airRecv.Seconds()
	res.Final = a.radio.TxMode()
	abScoreFrames(&res, a.tx.sent, b.tx.heard)
	// The session ends as a client's does, so a warm second transfer starts
	// from whatever the end of a session leaves behind.
	_ = a.sess.Disconnect()
	deadline := time.Now().Add(30 * time.Second)
	for (a.sess.State() == arq.StateConnected || a.sess.State() == arq.StateDisconnecting) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	return res
}
