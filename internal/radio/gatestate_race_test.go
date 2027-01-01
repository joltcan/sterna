package radio

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The status line reads the burst gate while the capture loop runs it.
//
// `sterna run` prints GateState, HeaderFails and QuietedBursts from its
// heartbeat goroutine every few seconds, and the receiver those figures come
// from is being driven by the capture goroutine at the same moment. The
// receiver is single-threaded by design — phy's Receiver has one caller — so
// the radio must not hand a second goroutine its counters.
//
// The recording matters: on silence only the floor moves. This one is the
// Digirig station hearing eight keyups over open-squelch hiss, so the burst
// count, the departure gate's count and the floor are all written while the
// reader below is polling. Run under -race; without it the test only checks
// that the figures arrive.
func TestGateStateIsReadWhileTheCaptureLoopRuns(t *testing.T) {
	const fixture = "../../debug/levels-digirig-keyups-20261105.wav"
	pcm, err := audio.ReadWAV(fixture)
	if err != nil {
		t.Skipf("%s: %v (recording not in this checkout; see docs/TESTING.md, Recordings)", fixture, err)
	}
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r := New(DefaultConfig(), finiteDevice{audio: pcm}, &recordingKeyer{}, w, nil)
	r.SetLogger(slog.New(slog.NewTextHandler(&syncBuffer{}, nil)))

	// Before Start the gate has seen nothing, and says so rather than
	// reporting a zero-value snapshot as "no gate".
	if b, _, learned, ok := r.GateState(); !ok || b != 0 || learned {
		t.Fatalf("before any audio: bursts=%d learned=%v ok=%v, want 0, false, true", b, learned, ok)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		last := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			b, _, _, ok := r.GateState()
			if !ok {
				t.Error("the OFDM receiver has a gate, and GateState said it has none")
				return
			}
			if b < last {
				t.Errorf("burst count went backwards, %d after %d", b, last)
				return
			}
			last = b
			r.HeaderFails()
			r.QuietedBursts()
		}
	}()
	// The frames channel closes when the capture loop has finished the file.
	for range r.Frames() {
	}
	close(stop)
	wg.Wait()

	// The loop is finished, so what the accessors serve must be the
	// receiver's own final figures and not a snapshot one chunk behind.
	g := r.rx.(gateReporter)
	wantFloor, wantLearned := g.Floor()
	b, f, learned, _ := r.GateState()
	if b != g.Bursts() || f != wantFloor || learned != wantLearned {
		t.Errorf("GateState = %d, %g, %v; the receiver says %d, %g, %v", b, f, learned, g.Bursts(), wantFloor, wantLearned)
	}
	if b == 0 || !learned {
		t.Errorf("bursts=%d learned=%v on a recording of eight keyups: the test exercised nothing", b, learned)
	}
	if hf, _ := r.HeaderFails(); hf != g.HeaderFails() {
		t.Errorf("HeaderFails = %d, the receiver says %d", hf, g.HeaderFails())
	}
	q, qok := r.QuietedBursts()
	if !qok {
		t.Error("the OFDM receiver has a departure gate, and QuietedBursts said it has none")
	}
	t.Logf("bursts=%d quieted=%d header fails=%d", b, q, g.HeaderFails())
}
