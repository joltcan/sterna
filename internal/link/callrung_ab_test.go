package link

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"os/exec"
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

// Measuring a call, rather than arguing about it: the rung its CONNECTs go
// at, whether it connects, how long that takes, and what the session it opens
// then does with a short transfer.
//
// Two stations as cmd/sterna builds them (anyradio, a QAM16-3/4 ceiling,
// adaptive, radio.DefaultConfig and arq.DefaultConfig: a 500 ms lead, a 4 s
// reply wait, Retries 5), with one difference: the busy threshold is fixed at
// 0.05 so the squelch needs no settling. An idle channel's floor is far under
// it on every path here.
//
// It is opt-in (STERNA_CALLRUNG_AB=1) because every run is real time, one call
// a process, and it prints one JSON line and asserts nothing: the comparison
// is made by running this file in two trees, alternately, run by run, one
// process at a time. Each line carries the machine's load as the run began
// and the harness's own starvation counters; a run they void is not scored.
//
// The comparison of 2026-12-27 had three arms: a call as it then was, its
// fifth and sixth CONNECT and the whole of a call after an unanswered one at
// BPSK-1/2; every frame of a call at the calling rung; and that with the
// ladder given back by a call that opened no session. The first is the tree
// this file came into, the second the commit that added
// Session.callAtTheCallingRung, the third the one that added rater.giveBack.
// The unanswered scenario compared a call's closing identification in its
// last CONNECT's transmission, as it is, with one sent alone after it.
//
// That comparison never put the call as it then was beside the second arm on
// a marginal path: its marginal batches were all the after scenario, a call
// wholly at BPSK-1/2 against one wholly at QPSK-1/2, which the third arm
// removes by itself. The comparison of 2026-12-28 did, fresh calls and 64
// bytes, seeds 21 to 40, 20 an arm, both arms with the ladder given back: the
// call as it was and is again (four CONNECTs at QPSK-1/2, then two at
// BPSK-1/2) against all six at QPSK-1/2. Calls connected and transfers
// delivered: noise at -10 dB towards the answering station and -5 dB back, 10
// and 5 against 4 and 2; -9 dB both ways, 10 and 9 against 6 and 6; a 1 Hz
// fade to 0.9, 20 and 20 against 19 and 19; mains hum at +2 dB, 7 and 5
// against 6 and 3. The second arm's commit was reverted on that. A third arm,
// a temporary patch that alternated the two rungs from the second attempt,
// ran on the first path and the fade: 11 and 6, and 20 and 20, connecting in
// a median 8.6 s on the first path where the call as it is took 17.7 s, and
// in 10.6 s against 7.7 s on the fade. It was not adopted: it connected no
// more calls, and the times are medians of the calls that connected.
//
// The figures rater.giveBack cites for the ladder given back are the second
// arm against the third, so both called with every CONNECT at QPSK-1/2, which
// a call's fifth and sixth no longer are. They were not run again with the
// call as it is; one such call over the clean path moved its 1024 bytes in
// 3.9 s, as the third arm did.
//
//	STERNA_CALLRUNG_PATH  clean, noise (STERNA_CALLRUNG_SNR dB), hum
//	                      (STERNA_CALLRUNG_HUM dB) or fade
//	                      (STERNA_CALLRUNG_FADE "hz,depth"), the same in both
//	                      directions, unless STERNA_CALLRUNG_SNR_BACK gives
//	                      the noise of the answering station's way back
//	STERNA_CALLRUNG_SCEN  fresh: a station just started calls
//	                      after: it has first made a call nobody answered
//	                      unanswered: only the call nobody answers
//	STERNA_CALLRUNG_SEED, STERNA_CALLRUNG_BYTES, STERNA_CALLRUNG_ARM (a label)

// crKeyup is one transmission as a session handed it to the radio.
type crKeyup struct {
	at     time.Time
	frames []string // type@rung
}

type crRecord struct {
	mu     sync.Mutex
	keyups []crKeyup
	heard  []crKeyup // one frame each
}

// crTx is the radio with every frame it is handed and every frame it hears
// written down, whatever its type.
type crTx struct {
	*radio.Radio
	rec    *crRecord
	frames chan []byte
}

func crName(raw []byte) string {
	f, err := wire.Decode(raw)
	if err != nil {
		return "?"
	}
	return fmt.Sprint(f.Type)
}

func (x *crTx) note(frames [][]byte, modes []string) {
	k := crKeyup{at: time.Now()}
	cur := x.Radio.TxMode()
	for i, raw := range frames {
		rung := cur
		if i < len(modes) && modes[i] != "" {
			rung = modes[i]
		}
		k.frames = append(k.frames, crName(raw)+"@"+rung)
	}
	x.rec.mu.Lock()
	x.rec.keyups = append(x.rec.keyups, k)
	x.rec.mu.Unlock()
}

func (x *crTx) Send(ctx context.Context, frame []byte) error {
	x.note([][]byte{frame}, nil)
	return x.Radio.Send(ctx, frame)
}

func (x *crTx) SendBatch(ctx context.Context, frames [][]byte) error {
	x.note(frames, nil)
	return x.Radio.SendBatch(ctx, frames)
}

func (x *crTx) SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error {
	x.note(frames, modes)
	return x.Radio.SendBatchAt(ctx, frames, modes)
}

func (x *crTx) Frames() <-chan []byte { return x.frames }

func (x *crTx) tee() {
	defer close(x.frames)
	for raw := range x.Radio.Frames() {
		x.rec.mu.Lock()
		x.rec.heard = append(x.rec.heard, crKeyup{at: time.Now(), frames: []string{crName(raw)}})
		x.rec.mu.Unlock()
		x.frames <- raw
	}
}

// since lists the transmissions made at or after t, and counts the frames of
// one type among them.
func (r *crRecord) since(t time.Time, typ string) (story []string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range r.keyups {
		if k.at.Before(t) {
			continue
		}
		story = append(story, strings.Join(k.frames, ","))
		for _, f := range k.frames {
			if strings.HasPrefix(f, typ+"@") {
				n++
			}
		}
	}
	return story, n
}

func (r *crRecord) heardSince(t time.Time, typ string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, k := range r.heard {
		if !k.at.Before(t) && k.frames[0] == typ {
			n++
		}
	}
	return n
}

type crStation struct {
	sess   *arq.Session
	radio  *radio.Radio
	rec    *crRecord
	log    *abLog
	events *eventLog
}

func newCRStation(t *testing.T, call string, dev audio.Device) *crStation {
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
	x := &crTx{Radio: rad, rec: &crRecord{}, frames: make(chan []byte, 32)}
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
	return &crStation{sess: sess, radio: rad, rec: x.rec, log: lg, events: events}
}

func (s *crStation) waitClear(t *testing.T) {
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

// crResult is one call and the transfer that followed it.
type crResult struct {
	Arm   string  `json:"arm"`
	Path  string  `json:"path"`
	Scen  string  `json:"scen"`
	Seed  int64   `json:"seed"`
	Bytes int     `json:"bytes"`
	Load  string  `json:"load"` // the machine's load averages as the run began
	SNR   float64 `json:"snr_db,omitempty"`
	// The answering station's way back, where it differs from the way there.
	Back    bool    `json:"back,omitempty"`
	SNRBack float64 `json:"snr_back_db,omitempty"`
	Hum     float64 `json:"hum_db,omitempty"`
	Fade    string  `json:"fade,omitempty"`

	// The call nobody answered, in the after and unanswered scenarios.
	Before     []string `json:"before,omitempty"`
	BeforeSecs float64  `json:"before_secs,omitempty"` // Connect called until it returned
	BeforeAir  float64  `json:"before_air,omitempty"`  // modulated seconds it sent
	BeforeLeft string   `json:"before_left,omitempty"` // the rung it left the ladder on

	Connected   bool     `json:"connected"`
	ConnectSecs float64  `json:"connect_secs"` // Connect called until it returned
	ConnectErr  string   `json:"connect_err,omitempty"`
	Call        []string `json:"call"`         // the caller's transmissions during the call
	Connects    int      `json:"connects"`     // CONNECTs it sent
	ConnectsHrd int      `json:"connects_hrd"` // CONNECTs the answerer decoded
	Answer      []string `json:"answer"`       // the answerer's transmissions during the call
	ConnAcksHrd int      `json:"connacks_hrd"` // CONNACKs the caller decoded
	CallAir     float64  `json:"call_air"`     // modulated seconds the caller sent during the call
	RungAtOpen  string   `json:"rung_at_open"` // the caller's ladder as Connect returned

	Completed bool    `json:"completed"`
	Seconds   float64 `json:"seconds"` // first Send until the far end holds every byte
	Failure   string  `json:"failure,omitempty"`
	Timeouts  int     `json:"timeouts"`
	Final     string  `json:"final"`

	Overruns  int     `json:"overruns"`
	LateTicks int     `json:"late_ticks"`
	StallSecs float64 `json:"stall_secs"`
	Void      string  `json:"void,omitempty"`
}

func crLoad() string {
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		if b, err := os.ReadFile("/proc/loadavg"); err == nil {
			return strings.TrimSpace(string(b))
		}
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TestCallRungAB makes one call and moves one short transfer, and prints the
// score. See the top of this file.
func TestCallRungAB(t *testing.T) {
	if os.Getenv("STERNA_CALLRUNG_AB") == "" {
		t.Skip("set STERNA_CALLRUNG_AB=1 to run the call comparison (real time, one call per run)")
	}
	requireRealtime(t, "QAM16-3/4", 0)
	res := crResult{
		Arm:   os.Getenv("STERNA_CALLRUNG_ARM"),
		Path:  os.Getenv("STERNA_CALLRUNG_PATH"),
		Scen:  os.Getenv("STERNA_CALLRUNG_SCEN"),
		Seed:  int64(abEnvInt("STERNA_CALLRUNG_SEED", 1)),
		Bytes: abEnvInt("STERNA_CALLRUNG_BYTES", 512),
		Load:  crLoad(),
	}
	seed := res.Seed

	p := channel.NarrowFM
	p.ClockPPM = 0 // clocks belong to the stations on the cable
	hum := false
	switch res.Path {
	case "clean":
	case "noise":
		res.SNR = 10
		if v := os.Getenv("STERNA_CALLRUNG_SNR"); v != "" {
			if _, err := fmt.Sscanf(v, "%g", &res.SNR); err != nil {
				t.Fatal(err)
			}
		}
		p.SNRdB = res.SNR
	case "hum":
		hum = true
		res.Hum = 1
		if v := os.Getenv("STERNA_CALLRUNG_HUM"); v != "" {
			if _, err := fmt.Sscanf(v, "%g", &res.Hum); err != nil {
				t.Fatal(err)
			}
		}
	case "fade":
		res.Fade = "3,0.99"
		if v := os.Getenv("STERNA_CALLRUNG_FADE"); v != "" {
			res.Fade = v
		}
		p.SNRdB = 15
		if _, err := fmt.Sscanf(res.Fade, "%g,%g", &p.FadeHz, &p.FadeDepth); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("no path named %q (clean, noise, hum or fade)", res.Path)
	}
	fwd, back := p, p
	if v := os.Getenv("STERNA_CALLRUNG_SNR_BACK"); v != "" && res.Path == "noise" {
		if _, err := fmt.Sscanf(v, "%g", &res.SNRBack); err != nil {
			t.Fatal(err)
		}
		back.SNRdB = res.SNRBack
		res.Back = true
	}
	fwd.Seed, back.Seed = 100+seed, 200+seed
	c, err := New(Config{AtoB: fwd, BtoA: back, Seed: 300 + seed})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testCtx(t)
	var devA, devB audio.Device = c.A(), c.B()
	if hum {
		rms := frameRMS(t, "QAM16-3/4")
		devA = &humDevice{Device: devA, hum: newHumComb(seed, rms, res.Hum)}
		devB = &humDevice{Device: devB, hum: newHumComb(seed+500, rms, res.Hum)}
	}
	a := newCRStation(t, "TESTA", devA)
	b := newCRStation(t, "TESTB", devB)
	c.Start(ctx)
	a.waitClear(t)
	b.waitClear(t)
	b.sess.SetListen(true)

	var stall time.Duration
	nap := func() {
		const pollEvery = 50 * time.Millisecond
		before := time.Now()
		time.Sleep(pollEvery)
		if late := time.Since(before) - pollEvery; late > 0 {
			stall += late
		}
	}
	began := time.Now()

	switch res.Scen {
	case "fresh":
	case "after", "unanswered":
		t0 := time.Now()
		if err := a.sess.Connect("NOBODY"); err == nil {
			t.Fatal("a call to a station that does not exist succeeded")
		}
		res.BeforeSecs = time.Since(t0).Seconds()
		res.Before, _ = a.rec.since(t0, "CONNECT")
		res.BeforeLeft = a.radio.TxMode()
		air, _ := a.log.airtime(0)
		res.BeforeAir = air.Seconds()
		// The channel is clear again before the scored call, as it would be.
		a.waitClear(t)
		b.waitClear(t)
	default:
		t.Fatalf("no scenario named %q (fresh, after or unanswered)", res.Scen)
	}
	if res.Scen == "unanswered" {
		st := c.Stats()
		res.Overruns = st.Overruns[EndA] + st.Overruns[EndB]
		res.LateTicks = st.LateTicks
		out, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("CALLRUNG-AB %s", out)
		return
	}

	airBefore, _ := a.log.airtime(0)
	t0 := time.Now()
	callDone := make(chan error, 1)
	go func() { callDone <- a.sess.Connect("TESTB") }()
	var callErr error
wait:
	for {
		select {
		case callErr = <-callDone:
			break wait
		default:
			nap()
		}
	}
	res.ConnectSecs = time.Since(t0).Seconds()
	res.Connected = callErr == nil
	if callErr != nil {
		res.ConnectErr = callErr.Error()
	}
	res.RungAtOpen = a.radio.TxMode()
	res.Call, res.Connects = a.rec.since(t0, "CONNECT")
	res.Answer, _ = b.rec.since(t0, "CONNACK")
	res.ConnectsHrd = b.rec.heardSince(t0, "CONNECT")
	res.ConnAcksHrd = a.rec.heardSince(t0, "CONNACK")
	airAll, _ := a.log.airtime(0)
	res.CallAir = (airAll - airBefore).Seconds()

	if res.Connected {
		data := make([]byte, res.Bytes)
		rand.New(rand.NewSource(seed)).Read(data)
		started := time.Now()
		sendDone := make(chan error, 1)
		go func() { sendDone <- a.sess.Send(data) }()
		var sendErr error
		for {
			if got := b.events.received(); len(got) >= res.Bytes {
				res.Completed = bytes.Equal(got[:res.Bytes], data)
				break
			}
			select {
			case sendErr = <-sendDone:
				sendDone = nil
			default:
			}
			if sendDone == nil && sendErr != nil {
				res.Failure = "the sender gave up: " + sendErr.Error()
				break
			}
			// A hang guard, reported as one and never scored as a loss.
			if time.Since(started) > 10*time.Minute {
				res.Failure = "hang guard: nothing finished in ten minutes"
				break
			}
			nap()
		}
		res.Seconds = time.Since(started).Seconds()
		res.Timeouts = a.log.count("no acknowledgement; retransmitting")
		res.Final = a.radio.TxMode()
		_ = a.sess.Disconnect()
	}

	st := c.Stats()
	res.Overruns = st.Overruns[EndA] + st.Overruns[EndB]
	res.LateTicks = st.LateTicks
	res.StallSecs = stall.Seconds()
	if why := starvationReason(transferResult{overruns: res.Overruns, lateTicks: res.LateTicks,
		stall: stall, elapsed: time.Since(began)}, 0); why != "" {
		res.Void = why
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("CALLRUNG-AB %s", out)
}
