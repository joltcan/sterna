package link

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// zz_ throwaway: sweep the knobs looking for a deterministic reproduction of
// the one-window ack stall. DELETE BEFORE FINISHING.

type zzCfg struct {
	lat        time.Duration
	leak       float64
	txd        time.Duration
	txtail     time.Duration
	slot       time.Duration
	window     int
	mode       string
	total      int
	maxPayload int
	ackTimeout time.Duration
	adapt      bool
	deadline   time.Duration
	measured   bool
	msg        int // bytes per host Send; 0 means msgSize (256)
}

type zzRes struct {
	sent                bool
	hist                string
	got, total          int
	elapsed             time.Duration
	gaveUp              error
	dataAB, ackBA       int
	dataBA, ackAB       int
	overruns, lateTicks int
	aKeys, bKeys        int
	chunkBytes          int
}

func (r zzRes) ok() bool { return r.got >= r.total && r.sent }

func (r zzRes) String() string {
	v := "PASS"
	if !r.ok() {
		v = "FAIL"
	}
	return fmt.Sprintf("%s %d/%d sent=%v in %v  keys A=%d B=%d  ov=%d late=%d  %s  err=%v",
		v, r.got, r.total, r.sent, r.elapsed.Round(time.Millisecond),
		r.aKeys, r.bKeys, r.overruns, r.lateTicks, r.hist, r.gaveUp)
}

func zzHist(fs []TapFrame) string {
	order := []wire.Type{wire.TypeConnect, wire.TypeConnAck, wire.TypeData, wire.TypeAck,
		wire.TypeSREJ, wire.TypeDisc, wire.TypeDiscAck, wire.TypeID}
	n := map[wire.Type]int{}
	for _, f := range fs {
		n[f.Frame.Type]++
	}
	out := ""
	for _, ty := range order {
		if n[ty] > 0 {
			if out != "" {
				out += " "
			}
			out += fmt.Sprintf("%s=%d", ty, n[ty])
			delete(n, ty)
		}
	}
	for ty, k := range n {
		out += fmt.Sprintf(" %s=%d", ty, k)
	}
	return out
}

func zzRun(t *testing.T, cfg zzCfg) zzRes {
	t.Helper()
	if cfg.mode == "" {
		cfg.mode = "QAM16-3/4"
	}
	if cfg.deadline == 0 {
		cfg.deadline = 180 * time.Second
	}
	if cfg.txtail == 0 {
		cfg.txtail = 20 * time.Millisecond
	}
	if cfg.slot == 0 {
		cfg.slot = 20 * time.Millisecond
	}
	c := benchCable(t, func(k *Config) {
		if cfg.lat > 0 {
			k.A.CaptureLatency, k.B.CaptureLatency = cfg.lat, cfg.lat
		}
		k.A.TXLeak, k.B.TXLeak = cfg.leak, cfg.leak
	})
	ctx := testCtx(t)
	tune := func(r *radio.Config, a *arq.Config, _ *ofdm.Waveform) {
		if cfg.txd > 0 {
			r.TXDelay = cfg.txd
		}
		r.TXTail = cfg.txtail
		r.SlotTime = cfg.slot
		a.Adapt = cfg.adapt
		if cfg.window > 0 {
			a.Window = cfg.window
		}
		if cfg.maxPayload > 0 {
			a.MaxPayload = cfg.maxPayload
		}
		if cfg.ackTimeout > 0 {
			a.AckTimeout = cfg.ackTimeout
		}
	}
	var lg *slog.Logger
	if v := os.Getenv("ZZ_LOG"); v != "" {
		lvl := slog.LevelInfo
		if v == "debug" {
			lvl = slog.LevelDebug
		}
		lg = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
	}
	a := zzStation(t, "TESTA", cfg.mode, c.A(), tune, lg)
	b := zzStation(t, "TESTB", cfg.mode, c.B(), tune, lg)
	c.Start(ctx)
	a.waitClear(t, 15*time.Second)
	b.waitClear(t, 15*time.Second)

	res := zzRes{total: cfg.total}
	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		res.gaveUp = fmt.Errorf("connect: %w", err)
		res.dataAB = c.Tap(AtoB).Count(wire.TypeData)
		res.ackBA = c.Tap(BtoA).Count(wire.TypeAck)
		return res
	}

	data := payloadOf(cfg.total, 'X')
	ms := cfg.msg
	if ms == 0 {
		ms = msgSize
	}
	sendErr := make(chan error, 1)
	go func() {
		for off := 0; off < len(data); off += ms {
			end := min(off+ms, len(data))
			if err := a.sess.Send(data[off:end]); err != nil {
				sendErr <- fmt.Errorf("gave up %d bytes in: %w", off, err)
				return
			}
		}
		sendErr <- nil
	}()

	started := time.Now()
	var sent bool
	for time.Since(started) < cfg.deadline {
		if sent && len(b.events.received()) >= cfg.total {
			break
		}
		select {
		case err := <-sendErr:
			if err != nil {
				res.gaveUp = err
			}
			sent = true
			sendErr = nil // never selected again
		default:
		}
		if res.gaveUp != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	res.elapsed = time.Since(started)
	res.got = len(b.events.received())
	res.sent = sent && res.gaveUp == nil
	res.dataAB = c.Tap(AtoB).Count(wire.TypeData)
	res.ackBA = c.Tap(BtoA).Count(wire.TypeAck)
	res.dataBA = c.Tap(BtoA).Count(wire.TypeData)
	res.ackAB = c.Tap(AtoB).Count(wire.TypeAck)
	res.hist = "A>B[" + zzHist(c.Tap(AtoB).Frames()) + "] B>A[" + zzHist(c.Tap(BtoA).Frames()) + "]"
	res.aKeys, _ = a.keyer.counts()
	res.bKeys, _ = b.keyer.counts()
	for _, n := range c.Stats().Overruns {
		res.overruns += n
	}
	res.lateTicks = c.Stats().LateTicks
	pref, maxp := a.radio.PayloadHint()
	res.chunkBytes = pref
	_ = maxp
	return res
}

// Modes and their payload capacity, so the on-air 448/435 numbers can be
// matched to a mode.
func TestZZModeSizes(t *testing.T) {
	for _, m := range []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4", "QAM64-1/2", "QAM64-3/4"} {
		w, err := ofdm.NewWaveform(m)
		if err != nil {
			t.Fatal(err)
		}
		pref, maxp := w.PayloadHint()
		t.Logf("%-10s MaxPayload=%d hint pref=%d max=%d frameDur(max)=%v overhead=%d",
			m, w.MaxPayload(), pref, maxp, w.FrameDuration(w.MaxPayload()).Round(time.Millisecond),
			dataFrameOverhead(t))
	}
}

// A single configurable cell, driven from the environment so one built test
// binary can be swept from a shell loop.
func TestZZCell(t *testing.T) {
	if os.Getenv("ZZ") == "" {
		t.Skip("set ZZ=1")
	}
	env := func(k string, d float64) float64 {
		if v := os.Getenv(k); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		return d
	}
	envd := func(k string, d time.Duration) time.Duration {
		if v := os.Getenv(k); v != "" {
			x, err := time.ParseDuration(v)
			if err != nil {
				t.Fatal(err)
			}
			return x
		}
		return d
	}
	envi := func(k string, d int) int { return int(env(k, float64(d))) }

	cfg := zzCfg{
		lat:        envd("ZZ_LAT", 100*time.Millisecond),
		leak:       env("ZZ_LEAK", 0),
		txd:        envd("ZZ_TXD", 500*time.Millisecond),
		txtail:     envd("ZZ_TXTAIL", 20*time.Millisecond),
		slot:       envd("ZZ_SLOT", 20*time.Millisecond),
		window:     envi("ZZ_WINDOW", 4),
		mode:       os.Getenv("ZZ_MODE"),
		total:      envi("ZZ_TOTAL", 2500),
		maxPayload: envi("ZZ_PAYLOAD", 0),
		ackTimeout: envd("ZZ_ACK", 0),
		deadline:   envd("ZZ_DEADLINE", 180*time.Second),
		msg:        envi("ZZ_MSG", 0),
		adapt:      env("ZZ_ADAPT", 0) != 0,
	}
	reps := envi("ZZ_REPS", 1)
	pass, fail := 0, 0
	for i := 0; i < reps; i++ {
		r := zzRun(t, cfg)
		if r.ok() {
			pass++
		} else {
			fail++
		}
		fmt.Printf("ZZ\trep=%d\tlat=%v\tleak=%.2f\ttxd=%v\twin=%d\tpay=%d\tmsg=%d\ttotal=%d\t%s\n",
			i+1, cfg.lat, cfg.leak, cfg.txd, cfg.window, cfg.maxPayload, cfg.msg, cfg.total, r)
	}
	fmt.Printf("ZZSUM\tlat=%v\tleak=%.2f\ttxd=%v\twin=%d\tpay=%d\tmsg=%d\ttotal=%d\tpass=%d\tfail=%d\n",
		cfg.lat, cfg.leak, cfg.txd, cfg.window, cfg.maxPayload, cfg.msg, cfg.total, pass, fail)
}
