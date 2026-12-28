package radio

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/fsk"
)

// A transmission built after carrier sense has one check on how long it will
// hold the transmitter, the one in keyAndPlay: SendBatch refuses an over-long
// batch before it waits, and this path has no batch to judge until the wait
// is over. arq sends a probe answer and every relay repeat this way
// (transmitBuilt), sized upstream by its own budget, so this is the radio's
// last word on them. It could be deleted with every test passing (audit
// 2026-12-27, radio-audio-10); the PTT guard would still have bounded a keyed
// station some seconds later, and nothing bounds a VOX one.
//
// Refused means nothing reached the transmitter, the host was told nothing,
// and the keyup count that tells a caller the channel was left untouched has
// not moved.
func TestABatchBuiltAfterTheWaitObeysTheTransmitCap(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	modem := fsk.New()
	payload := []byte("an answer built after carrier sense")
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail = 0, 0
	cfg.BusyThreshold = 1.0 // never busy: nothing captures
	cfg.Persistence = 1.0
	// One frame fits with a little to spare; two do not.
	cfg.MaxTransmit = modem.FrameDuration(len(payload)) + modem.FrameDuration(len(payload))/2
	var ptt atomic.Int32
	r := New(cfg, dev, key, modem, func(bool) { ptt.Add(1) })

	built := 0
	err := r.SendBatchAfterWait(context.Background(), func(time.Duration) ([][]byte, error) {
		built++
		return [][]byte{payload, payload}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("two frames against a cap of one and a half returned %v; want the transmit-time limit", err)
	}
	if built != 1 {
		t.Errorf("the batch was built %d times", built)
	}
	if key.keys.Load() != 0 || dev.plays.Load() != 0 {
		t.Errorf("a batch over the limit reached the transmitter: keyed %d times, played %d",
			key.keys.Load(), dev.plays.Load())
	}
	if n := ptt.Load(); n != 0 {
		t.Errorf("the host was sent %d PTT notifications for a transmission that was refused", n)
	}
	if n := r.Keyups(); n != 0 {
		t.Errorf("a refused transmission was counted as %d keyups", n)
	}

	// The cap is what refused it: one frame under the same limit goes out.
	if err := r.SendBatchAfterWait(context.Background(), func(time.Duration) ([][]byte, error) {
		return [][]byte{payload}, nil
	}); err != nil {
		t.Fatalf("one frame under the limit: %v", err)
	}
	if key.keys.Load() != 1 || dev.plays.Load() != 1 {
		t.Errorf("one frame under the limit: keyed %d times, played %d", key.keys.Load(), dev.plays.Load())
	}
}

// The three ways this path ends without a transmission. A builder that fails
// or has nothing to send leaves the transmitter alone, and a caller that has
// already been told to stop is not asked to build anything.
func TestABatchThatIsNotBuiltKeysNothing(t *testing.T) {
	refused := errors.New("no measurement to answer with")
	for _, tc := range []struct {
		name      string
		cancelled bool
		frames    [][]byte
		buildErr  error
		want      error
		wantBuilt int
	}{
		{name: "the builder fails", buildErr: refused, want: refused, wantBuilt: 1},
		{name: "the builder has nothing to send", wantBuilt: 1},
		{name: "the caller was already told to stop", cancelled: true, frames: [][]byte{[]byte("pong")}, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dev, key := &recordingDevice{}, &recordingKeyer{}
			cfg := DefaultConfig()
			cfg.TXDelay, cfg.TXTail = 0, 0
			cfg.BusyThreshold = 1.0
			cfg.Persistence = 1.0
			r := New(cfg, dev, key, fsk.New(), nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			built := 0
			err := r.SendBatchAfterWait(ctx, func(time.Duration) ([][]byte, error) {
				built++
				return tc.frames, tc.buildErr
			})
			if !errors.Is(err, tc.want) {
				t.Errorf("returned %v, want %v", err, tc.want)
			}
			if built != tc.wantBuilt {
				t.Errorf("the builder was called %d times, want %d", built, tc.wantBuilt)
			}
			if key.keys.Load() != 0 || dev.plays.Load() != 0 || r.Keyups() != 0 {
				t.Errorf("the transmitter was reached: keyed %d times, played %d, %d keyups counted",
					key.keys.Load(), dev.plays.Load(), r.Keyups())
			}
		})
	}
}
