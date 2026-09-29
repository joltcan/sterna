package radio

import (
	"bytes"
	"context"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/ofdm"
)

// SendBatchAt puts each frame of one transmission at its own rung. The session
// uses it to send a group's poll one rung under the rest, because a dead poll
// draws no reply and costs the whole group's acknowledgement wait.

// tapeDevice keeps every transmission's audio, so a test can decode it or
// compare it sample for sample.
type tapeDevice struct {
	recordingDevice
	mu     sync.Mutex
	played [][]int16
}

func (d *tapeDevice) Play(s []int16) error {
	_ = d.recordingDevice.Play(s)
	d.mu.Lock()
	d.played = append(d.played, append([]int16(nil), s...))
	d.mu.Unlock()
	return nil
}

// rungRadio is an anyradio QAM16-3/4 radio that transmits at once, the rung
// and profile the measured transfers ran.
func rungRadio(t *testing.T, mut func(*Config)) (*Radio, *ofdm.Waveform, *tapeDevice, *recordingKeyer) {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: no capture runs to update the level
	cfg.Persistence = 1.0
	if mut != nil {
		mut(&cfg)
	}
	dev, key := &tapeDevice{}, &recordingKeyer{}
	return New(cfg, dev, key, w, nil), w, dev, key
}

func rungPayloads(n, size int) [][]byte {
	rng := rand.New(rand.NewSource(3))
	out := make([][]byte, n)
	for i := range out {
		out[i] = make([]byte, size)
		rng.Read(out[i])
	}
	return out
}

// modulatedAt is what a waveform built at mode produces for p: the reference a
// frame named at that rung must match exactly.
func modulatedAt(t *testing.T, mode string, p []byte, blocks int) []int16 {
	t.Helper()
	w, err := ofdm.NewWaveformProfile(mode, ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(blocks)
	pcm, err := w.Modulate(p)
	if err != nil {
		t.Fatal(err)
	}
	return pcm
}

// The transmission carries each frame at the rung named for it, and only
// that: the audio is the named rung's modulation sample for sample, the rung
// is back where it was afterwards, and a receiver built for the ceiling
// decodes all four in order — it sizes every burst from that burst's own
// header, so nothing at the far end changes.
func TestABatchPutsEachFrameAtTheRungNamedForIt(t *testing.T) {
	r, w, dev, _ := rungRadio(t, nil)
	size := w.MaxPayload()
	payloads := rungPayloads(4, size)
	modes := []string{"", "", "", "QAM16-1/2"}

	if err := r.SendBatchAt(context.Background(), payloads, modes); err != nil {
		t.Fatal(err)
	}
	if got := r.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the transmit rung is %s after the batch; want it restored to QAM16-3/4", got)
	}
	if len(dev.played) != 1 {
		t.Fatalf("%d transmissions for one batch", len(dev.played))
	}

	blocks := (size + 31) / 32
	gap := make([]int16, 48*int(DefaultConfig().InterFrameGap/time.Millisecond))
	var want []int16
	for i, p := range payloads {
		if i > 0 {
			want = append(want, gap...)
		}
		mode := modes[i]
		if mode == "" {
			mode = "QAM16-3/4"
		}
		want = append(want, modulatedAt(t, mode, p, blocks)...)
	}
	if got := dev.played[0]; len(got) != len(want) {
		t.Fatalf("the transmission is %d samples; frames at their named rungs make %d",
			len(got), len(want))
	} else if !equal16(got, want) {
		t.Fatal("the transmission is not each frame modulated at its named rung")
	}
	t.Logf("airtime %.3f s, against %.3f s with every frame at QAM16-3/4",
		float64(len(want))/48000,
		(3*float64(len(gap))+4*w.FrameDuration(size).Seconds()*48000)/48000)

	rng := rand.New(rand.NewSource(9))
	floor := func(n int) []int16 {
		s := make([]int16, n)
		for i := range s {
			s[i] = int16(rng.Intn(9) - 4)
		}
		return s
	}
	stream := append(append(floor(96000), dev.played[0]...), floor(96000)...)
	rx := w.NewRx()
	var got [][]byte
	for lo := 0; lo < len(stream); lo += 4800 {
		got = append(got, rx.Process(stream[lo:min(lo+4800, len(stream))])...)
	}
	if len(got) != 4 {
		t.Fatalf("decoded %d frames of 4", len(got))
	}
	for i := range got {
		if !bytes.Equal(got[i], payloads[i]) {
			t.Errorf("frame %d decoded wrong or out of order", i+1)
		}
	}
}

func equal16(a, b []int16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A rung above the current one could pass the operator's ceiling, and one
// not on the ladder means a caller bug: either refuses the whole transmission
// before anything is keyed, and leaves the rung alone.
func TestARungAboveTheCurrentOneIsRefusedBeforeKeying(t *testing.T) {
	for _, modes := range [][]string{
		{"", "QAM64-1/2"},
		{"", "QAM1024-9/10"},
		{"QAM16-1/2"}, // one rung for two frames
	} {
		r, w, dev, key := rungRadio(t, nil)
		payloads := rungPayloads(2, w.MaxPayload())
		if err := r.SendBatchAt(context.Background(), payloads, modes); err == nil {
			t.Errorf("rungs %q were accepted", modes)
		}
		if key.keys.Load() != 0 || dev.plays.Load() != 0 {
			t.Errorf("rungs %q keyed the transmitter", modes)
		}
		if got := r.TxMode(); got != "QAM16-3/4" {
			t.Errorf("rungs %q left the ladder at %s", modes, got)
		}
	}
}

// The step down is undone whatever the modulator says.
func TestARungIsRestoredWhenModulationFails(t *testing.T) {
	r, w, _, key := rungRadio(t, nil)
	tooBig := rungPayloads(1, w.MaxPayload()+1)
	if err := r.SendBatchAt(context.Background(), tooBig, []string{"QAM16-1/2"}); err == nil {
		t.Fatal("an oversized frame was accepted")
	}
	if got := r.TxMode(); got != "QAM16-3/4" {
		t.Errorf("a failed modulation left the rung at %s", got)
	}
	if key.keys.Load() != 0 {
		t.Error("a batch that could not be modulated keyed the transmitter")
	}
}

// BatchFitsAt judges the batch the session would actually send — lowered
// frames at their own airtime, the gaps, and any lead the session added — and
// the same batch is what the transmit-time cap then enforces.
func TestBatchFitsAtCountsTheLoweredFramesAirtime(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	size := w.MaxPayload()
	gap := DefaultConfig().InterFrameGap
	top := w.FrameDuration(size)
	w.StepDown()
	down := w.FrameDuration(size)
	even := 4*top + 3*gap
	lowered := 3*top + down + 3*gap
	t.Logf("four %d-byte frames: %v at QAM16-3/4, %v with the poll at QAM16-1/2", size, even, lowered)

	limit := (even + lowered) / 2
	r, _, _, key := rungRadio(t, func(c *Config) { c.MaxTransmit = limit })
	sizes := []int{size, size, size, size}
	modes := []string{"", "", "", "QAM16-1/2"}
	if !r.BatchFitsAt(sizes, nil) {
		t.Errorf("four frames at the rung (%v) do not fit %v", even, limit)
	}
	if r.BatchFitsAt(sizes, modes) {
		t.Errorf("a lowered poll (%v) fits %v", lowered, limit)
	}
	if err := r.SendBatchAt(context.Background(), rungPayloads(4, size), modes); err == nil {
		t.Error("the batch BatchFitsAt refused was transmitted")
	}
	if key.keys.Load() != 0 {
		t.Error("an over-limit batch keyed the transmitter")
	}
	if r.BatchFitsAt([]int{size}, []string{"QAM64-1/2"}) {
		t.Error("a rung above the current one was judged to fit")
	}

	// The session's added lead counts, as MaxBatch counts it.
	r, _, _, _ = rungRadio(t, func(c *Config) { c.MaxTransmit = even + 100*time.Millisecond })
	if !r.BatchFitsAt(sizes, nil) {
		t.Fatal("four frames at the rung do not fit with 100 ms to spare")
	}
	r.SetLeadTime(200 * time.Millisecond)
	if r.BatchFitsAt(sizes, nil) {
		t.Error("200 ms of added lead was not counted")
	}
}
