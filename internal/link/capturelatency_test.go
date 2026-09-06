package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// How late may captured audio arrive before ARQ stops working?
//
// This is the harness's founding failure class — "audio recorded during our
// own transmission is delivered after unkey, into a freshly reset
// demodulator" — measured as a threshold rather than reproduced as an anecdote.
//
// It matters because of what it says about real hardware. The ALSA capture
// ring is alsaPeriods (8) periods of 100 ms, so a station that falls behind
// can be reading audio up to 800 ms old, and the moment it is most likely to
// fall behind is while transmitting. On the air, transfers stall after exactly
// one window of four frames: the data arrives, the receiver acknowledges it,
// and the sender never hears the acknowledgement. Below is the offline
// equivalent, and it puts the boundary between 300 ms and 600 ms — inside what
// an 800 ms ring can deliver.
//
// THE DEMOTION ABOVE THIS LINE WAS WRONG, AND IS WITHDRAWN. This comment used
// to say the reproduction was probably not the on-air cause, on the grounds
// that the acknowledgements were never in the sender's audio -- which was true,
// but only because one station's interface had failed and the return path was
// carrying 3 frames for every 12 the other way.
//
// That hardware was replaced on 2026-09-06 and the link now measures 100% and
// 96% one-way in the two directions. The stall did not go with it: an ARQ
// transfer still stops at exactly 1740 bytes, one window of four frames, with
// the receiver logging nothing undecodable and the sender retrying five or six
// times and giving up. The acknowledgement is lost at the turnaround on a link
// whose one-way delivery is essentially perfect.
//
// So this reproduces the real thing after all, and it is the only place the
// failure can be studied without radios.
//
// The assertion is deliberately one-sided. 300 ms must work, because that is
// well inside what any sane capture path delivers and a regression there is a
// real one. 600 ms is NOT asserted to fail: making the receiver survive it
// would be a fix, not a break, and this test must not stand in the way of one.
func TestARQSurvivesLateCapturedAudio(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a multi-window transfer in real time")
	}
	// 2500 bytes is two windows at the default of four frames, which is the
	// least that can show the failure: the first window always arrives, and
	// it is the acknowledgement before the second that goes missing. Kept as
	// small as that on purpose -- this runs in real time, and a slow test in
	// this package loads the machine that its neighbours are timing against.
	const (
		total = 2500
		txd   = 500 * time.Millisecond
	)

	got := runLateCapture(t, 300*time.Millisecond, txd, total)
	if got < total {
		t.Errorf("with captured audio 300 ms late, the transfer delivered %d of %d bytes. "+
			"That is well inside what an ALSA ring delivers after a station falls behind "+
			"while transmitting, so a link that cannot survive it cannot survive a "+
			"turnaround on real hardware.", got, total)
	}
}

// runLateCapture moves total bytes across a cable whose captured audio is
// delivered lat late, and reports how many arrived.
func runLateCapture(t *testing.T, lat, txd time.Duration, total int) int {
	t.Helper()
	c := benchCable(t, func(cfg *Config) {
		cfg.A.CaptureLatency = lat
		cfg.B.CaptureLatency = lat
		// Each station hears its own transmission, as a rig with any
		// crosstalk does. Zero is the cross-wired bench and is the easier
		// case; this is the one that produced the on-air failure.
		cfg.A.TXLeak = 0.5
		cfg.B.TXLeak = 0.5
	})
	ctx := testCtx(t)
	tune := func(r *radio.Config, a *arq.Config, _ *ofdm.Waveform) {
		// The harness normally runs 20 ms to keep tests quick, which hides
		// this entirely: a turnaround that short never overlaps the capture
		// backlog. 500 ms is what a station actually ships.
		r.TXDelay = txd
		a.Adapt = false
	}
	a := newStation(t, "TESTA", "QAM16-3/4", c.A(), tune, false)
	b := newStation(t, "TESTB", "QAM16-3/4", c.B(), tune, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect at %v capture latency: %v", lat, err)
	}

	data := payloadOf(total, 'X')
	sendErr := make(chan error, 1)
	go func() {
		for off := 0; off < len(data); off += msgSize {
			end := min(off+msgSize, len(data))
			if err := a.sess.Send(data[off:end]); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()

	started := time.Now()
	const deadline = 180 * time.Second
	var gaveUp error
	for time.Since(started) < deadline {
		if len(b.events.received()) >= total {
			break
		}
		if gaveUp != nil {
			break
		}
		select {
		case err := <-sendErr:
			gaveUp = err
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	n := len(b.events.received())
	t.Logf("capture %v late, txdelay %v: %d/%d bytes in %.0fs (sender: %v)",
		lat, txd, n, total, time.Since(started).Seconds(), gaveUp)
	return n
}
