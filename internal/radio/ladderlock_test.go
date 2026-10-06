package radio

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The waveform's transmit rung is stepped in place by the session's goroutine
// — rate control, the calling and probe rungs, the acknowledgement cap, and a
// group's poll borrowing the rung below for one frame — and read by others:
// the host interface answering BITRATE, and the capture loop naming the
// waveform.
// ofdm.Waveform is not safe for that, and nothing above it used to make it
// so. These tests put a reader on each of those goroutines against stepping
// shaped like a real group's; under -race they fail on the unguarded ladder.

// lowerings are the per-frame rungs a group goes out with: the poll one rung
// down, and repeats of lost frames one or two rungs down with it.
var lowerings = [][]string{
	{"", "", "", "QAM16-1/2"},
	{"QAM16-1/2", "", "QPSK-3/4", "QAM16-1/2"},
}

// BITRATE describes the rung this station transmits at. A rung one frame
// borrows is not that, and a mode from one rung with a rate from another is
// not anything: the answer must be the current rung's, whole, however often
// the session is lowering frames underneath it.
func TestBitrateNeverSeesAFramesBorrowedRung(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	n := w.MaxPayload()
	wantMode, wantBPS := w.TxMode(), int(float64(n*8)/w.FrameDuration(n).Seconds())

	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: nothing captures
	cfg.Persistence = 1.0
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, w, nil)

	// The host interface's goroutine. It starts first and stops last, so every
	// step below happens while it is reading.
	reading, done := make(chan struct{}), make(chan struct{})
	var reads atomic.Int64
	var bad atomic.Value
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			mode, bps, ok := r.Bitrate()
			if (!ok || mode != wantMode || bps != wantBPS) && bad.Load() == nil {
				bad.Store([]any{mode, bps, ok})
			}
			if reads.Add(1) == 1 {
				close(reading)
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	<-reading

	// The session's goroutine: groups sent with lowered frames, and the fit
	// check that decides whether to lower them.
	payloads := rungPayloads(4, 64)
	sizes := []int{64, 64, 64, 64}
	for i := 0; i < 20; i++ {
		modes := lowerings[i%len(lowerings)]
		if err := r.SendBatchAt(context.Background(), payloads, modes); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 10; k++ {
			if !r.BatchFitsAt(sizes, modes) {
				t.Fatal("four short frames do not fit the default transmit limit")
			}
		}
	}
	close(done)
	wg.Wait()

	if v := bad.Load(); v != nil {
		got := v.([]any)
		t.Errorf("BITRATE read mode=%v bps=%v ok=%v while frames were lowered; "+
			"the station transmits at %s, %d bps", got[0], got[1], got[2], wantMode, wantBPS)
	}
	if got := r.TxMode(); got != wantMode {
		t.Errorf("the rung is %s after the groups; want it restored to %s", got, wantMode)
	}
	t.Logf("%d BITRATE reads across 20 groups and 200 fit checks", reads.Load())
}

// ladderModem is a real waveform — its ladder, its name, its profile probes
// — heard through a stand-in receiver, so the capture loop can be steered
// down each path that reads the modem without a channel to steer it.
type ladderModem struct {
	*ofdm.Waveform
	rx     phy.Receiver
	probes atomic.Int32
}

func (m *ladderModem) NewReceiver() phy.Receiver { return m.rx }

func (m *ladderModem) ForeignProfileProbes() map[string]phy.Receiver {
	m.probes.Add(1)
	return m.Waveform.ForeignProfileProbes()
}

// spellRx hears spells of carrier that never decode — loud for busyChunks
// chunks, then quiet for two — and counts nothing undecodable, which is the
// shape the foreign-profile probe exists for.
type spellRx struct{ n atomic.Int64 }

const busyChunks = 20

func (r *spellRx) Process([]int16) [][]byte { r.n.Add(1); return nil }
func (r *spellRx) Reset()                   {}
func (r *spellRx) Level() float64 {
	if r.n.Load()%(busyChunks+2) < busyChunks {
		return 0.5
	}
	return 0
}

// spellDevice delivers 100 ms chunks as fast as they are taken, so a busy
// spell is long enough to probe after.
type spellDevice struct{ feedingDevice }

func (spellDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case ch <- make([]int16, 4800):
			}
		}
	}()
	return ch, nil
}

// The capture loop reads the modem twice over: narrowBand names the waveform
// on every chunk of a run of dead payloads, and the profile probe builds its
// receivers from the waveform at the end of a busy spell nothing decoded. Both
// happen while the session may be stepping the ladder.
func TestTheCaptureLoopReadsTheModemWhileFramesAreLowered(t *testing.T) {
	for _, tc := range []struct {
		name string
		rx   phy.Receiver
		dev  audio.Device
		// threshold is BusyThreshold: never busy for the dead-payload run, a
		// low fixed line for the spells.
		threshold float64
		// ran reports how many times the capture loop reached the read.
		ran  func(m *ladderModem) int64
		want int64
	}{
		{
			// Anyradio is not a profile the mic-path advice applies to, so the
			// advice is never latched and narrowBand runs on every chunk once
			// the run is long enough: the most reads a dead run can produce.
			name: "mic-path hint", rx: &deafRx{}, dev: feedingDevice{}, threshold: 1,
			ran:  func(m *ladderModem) int64 { return m.rx.(*deafRx).dead.Load() },
			want: 100,
		},
		{
			name: "profile probe", rx: &spellRx{}, dev: spellDevice{}, threshold: 0.01,
			ran:  func(m *ladderModem) int64 { return int64(m.probes.Load()) },
			want: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			m := &ladderModem{Waveform: w, rx: tc.rx}
			cfg := DefaultConfig()
			cfg.BusyThreshold = tc.threshold
			r := New(cfg, tc.dev, &recordingKeyer{}, m, nil)
			// The far end's data decoded two rungs down, so every
			// acknowledgement is capped there and back.
			r.pathMu.Lock()
			r.rxMode = "QPSK-3/4"
			r.pathMu.Unlock()

			// The session's goroutine, stepping as a group does — each lowered
			// frame modulated, the fit judged, an acknowledgement capped, and
			// rate control's own steps — from before the capture loop starts
			// until it has read enough.
			stepping, done := make(chan struct{}), make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				payloads := rungPayloads(4, 64)
				sizes := []int{64, 64, 64, 64}
				for i := 0; ; i++ {
					modes := lowerings[i%len(lowerings)]
					if _, _, err := r.modulate(payloads, modes); err != nil {
						t.Error(err)
						return
					}
					r.BatchFitsAt(sizes, modes)
					if err := r.AtRxCappedRung(func() error { return nil }); err != nil {
						t.Error(err)
						return
					}
					if r.StepDown() {
						r.StepUp()
					}
					if i == 0 {
						close(stepping)
					}
					select {
					case <-done:
						return
					default:
					}
				}
			}()
			<-stepping

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := r.Start(ctx); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(20 * time.Second)
			for tc.ran(m) < tc.want && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			close(done)
			wg.Wait()
			cancel()
			_ = r.Close()

			if got := tc.ran(m); got < tc.want {
				t.Fatalf("the capture loop reached the read %d times in 20 s; want %d", got, tc.want)
			}
			if got := r.TxMode(); got != "QAM16-3/4" {
				t.Errorf("the rung is %s after stepping; want QAM16-3/4", got)
			}
		})
	}
}
