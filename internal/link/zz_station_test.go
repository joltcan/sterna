package link

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// zz_ throwaway: newStation with a logger attached before Start, so the
// stall can be watched. DELETE BEFORE FINISHING.
func zzStation(t *testing.T, call, mode string, dev audio.Device,
	mut func(*radio.Config, *arq.Config, *ofdm.Waveform), log *slog.Logger) *station {
	t.Helper()

	modem, err := ofdm.NewWaveform(mode)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	rcfg := radio.DefaultConfig()
	rcfg.TXDelay = 20 * time.Millisecond
	rcfg.TXTail = 20 * time.Millisecond
	rcfg.SlotTime = 20 * time.Millisecond
	rcfg.BusyThreshold = 0.05

	lcfg := arq.DefaultConfig()
	lcfg.MyCall = call
	lcfg.Retries = 4
	if mut != nil {
		mut(&rcfg, &lcfg, modem)
	}
	if lcfg.MaxPayload == arq.DefaultConfig().MaxPayload {
		lcfg.MaxPayload = modem.MaxPayload() - dataFrameOverhead(t)
	}
	if lcfg.AckTimeout == arq.DefaultConfig().AckTimeout {
		turnaround := rcfg.TXDelay + rcfg.TXTail + rcfg.SlotTime
		lcfg.AckTimeout = 2*modem.FrameDuration(lcfg.MaxPayload) + 4*turnaround
	}
	t.Logf("%s: MaxPayload=%d AckTimeout=%v Window=%d TXDelay=%v",
		call, lcfg.MaxPayload, lcfg.AckTimeout, lcfg.Window, rcfg.TXDelay)

	k := &seqKeyer{}
	rad := radio.New(rcfg, &keyedDevice{Device: dev, t: t, call: call, keyer: k}, k, modem, nil)
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	rad.SetLogger(log.With("station", call))
	sess, err := arq.New(lcfg, rad)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	sess.SetLogger(log.With("station", call))

	ctx, cancel := context.WithCancel(context.Background())
	if err := rad.Start(ctx); err != nil {
		cancel()
		t.Fatalf("%s: %v", call, err)
	}
	lg := &eventLog{}
	go lg.drain(sess.Events())
	done := make(chan struct{})
	go func() { defer close(done); _ = sess.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: session did not stop within 10s", call)
		}
		_ = rad.Close()
	})
	return &station{call: call, radio: rad, sess: sess, modem: modem, keyer: k, events: lg}
}
