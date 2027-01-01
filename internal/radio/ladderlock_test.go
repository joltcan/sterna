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

// The session's other readers of the ladder, each from a goroutine that is not
// the one stepping it: TxRungIndex (the rung a relay or a probe compares
// with), PayloadHint (the host interface sizing what it hands down) and
// MaxBatch (how many frames one transmission may carry). Each takes the
// ladder's lock in Radio, and nothing held any of them to it: with the lock
// taken out of one, every other test here still passed.
//
// Each read must also be the station's own rung, whole, as BITRATE's must: a
// frame's borrowed rung is one or two below, where the index is lower, the
// preferred payload smaller and fewer frames fit a transmission.
func TestTheLaddersOtherReadersNeverSeeAFramesBorrowedRung(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: nothing captures
	cfg.Persistence = 1.0
	r := New(cfg, &recordingDevice{}, &recordingKeyer{}, w, nil)

	// More full frames than one transmission holds at this rung, so the
	// count MaxBatch returns is set by the rung's airtime and a lower rung
	// gives a smaller one.
	full := make([]int, 4096)
	for i := range full {
		full[i] = w.MaxPayload()
	}
	wantIx, ok := r.TxRungIndex()
	if !ok {
		t.Fatal("the waveform has no ladder to read")
	}
	wantPref, wantMax := r.PayloadHint()
	wantBatch := r.MaxBatch(full)
	if wantBatch == len(full) {
		t.Fatalf("all %d full frames fit one transmission; the count would not move with the rung", len(full))
	}
	if !r.StepDown() {
		t.Fatal("no rung below QAM16-3/4")
	}
	lowIx, _ := r.TxRungIndex()
	lowPref, _ := r.PayloadHint()
	lowBatch := r.MaxBatch(full)
	r.StepUp()
	if lowIx == wantIx || lowPref == wantPref || lowBatch == wantBatch {
		t.Fatalf("one rung down reads index %d, preferred payload %d, batch %d; the station's own rung "+
			"reads %d, %d, %d, so a borrowed rung could not be told from it",
			lowIx, lowPref, lowBatch, wantIx, wantPref, wantBatch)
	}

	readers := map[string]func() (any, bool){
		"TxRungIndex": func() (any, bool) {
			ix, ok := r.TxRungIndex()
			return ix, ok && ix == wantIx
		},
		"PayloadHint": func() (any, bool) {
			pref, most := r.PayloadHint()
			return [2]int{pref, most}, pref == wantPref && most == wantMax
		},
		"MaxBatch": func() (any, bool) {
			n := r.MaxBatch(full)
			return n, n == wantBatch
		},
	}
	// Every reader starts first and stops last, so every step below happens
	// while all three are reading.
	done := make(chan struct{})
	var wg, reading sync.WaitGroup
	var mu sync.Mutex
	bad := map[string]any{}
	reads := map[string]*atomic.Int64{}
	for name, read := range readers {
		n := &atomic.Int64{}
		reads[name] = n
		wg.Add(1)
		reading.Add(1)
		go func() {
			defer wg.Done()
			for {
				if got, ok := read(); !ok {
					mu.Lock()
					if _, seen := bad[name]; !seen {
						bad[name] = got
					}
					mu.Unlock()
				}
				if n.Add(1) == 1 {
					reading.Done()
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	reading.Wait()

	// The session's goroutine: groups sent with lowered frames, and the fit
	// check that decides whether to lower them. No capped acknowledgement:
	// AtRxCappedRung lowers the rung for a whole send and says a reader may
	// see it there, so these values would move with it by design.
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

	for name, got := range bad {
		t.Errorf("%s read %v while frames were lowered; the station's own rung reads "+
			"index %d, payload hint %d/%d, batch %d", name, got, wantIx, wantPref, wantMax, wantBatch)
	}
	if got := r.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the rung is %s after the groups; want it restored to QAM16-3/4", got)
	}
	t.Logf("reads across 20 groups: TxRungIndex %d, PayloadHint %d, MaxBatch %d",
		reads["TxRungIndex"].Load(), reads["PayloadHint"].Load(), reads["MaxBatch"].Load())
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
