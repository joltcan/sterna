package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A caller whose radio is deaf for a while after it unkeys must still get
// through, because its peer notices its answers going unheard and holds
// carrier longer before modulating.
//
// This is the bench pair of 2026-09-25 in the simulator. One radio could not
// hear for a median 0.65 s after the end of its own audio (mostly its carrier
// still on the air), and its peer's replies began 0.55-0.84 s after it at the
// shipped 500 ms TXDelay, so the preambles landed in the gap: the call was repeated until its budget ran out, then the data, on a link
// with 24 dB of SNR in the direction the replies went unheard. Here the deaf
// window is 900 ms, past anything a 500 ms lead can clear, so without the
// answerer lengthening its lead every reply is lost and the call never completes.
//
// The answerer learns it from the caller repeating its call: the answer went
// out at a rung no more fragile than the call it answered, which had just
// crossed the same cable the other way, so the rung is not what was missed.
func TestADeafAfterTransmitCallerStillCompletes(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a transfer in real time")
	}
	const total = 1500 // one window: the call, the data, and an acknowledgement after it
	requireRealtime(t, "QAM16-3/4", 0)
	const deaf = 900 * time.Millisecond
	c := benchCable(t, func(cfg *Config) {
		cfg.A.DeafAfterTX = deaf
	})
	evidenceOnFailure(t, c)
	// A run that overran the simulation measured the machine, not the link.
	fail := func(format string, args ...any) {
		t.Helper()
		requireQuiet(t, c)
		t.Fatalf(format, args...)
	}
	ctx := testCtx(t)
	tune := func(r *radio.Config, a *arq.Config, _ *ofdm.Waveform) {
		r.TXDelay = radio.DefaultTXDelay
		a.Adapt = false
	}
	a := newStation(t, "TESTA", "QAM16-3/4", c.A(), tune, false)
	b := newStation(t, "TESTB", "QAM16-3/4", c.B(), tune, false)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		fail("the deaf caller could not connect — its peer never lengthened its lead enough for an answer to land: %v", err)
	}

	data := payloadOf(total, 'D')
	sendErr := make(chan error, 1)
	go func() {
		for off := 0; off < len(data); off += msgSize {
			if err := a.sess.Send(data[off:min(off+msgSize, len(data))]); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()

	started := time.Now()
	for time.Since(started) < 180*time.Second && len(b.events.received()) < total {
		select {
		case err := <-sendErr:
			if err != nil {
				fail("the sender gave up after %d of %d bytes: %v", len(b.events.received()), total, err)
			}
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(b.events.received()); n < total {
		fail("delivered %d of %d bytes to the far end", n, total)
	}
	// The acknowledgement must have reached the deaf caller too, or its Send
	// would still be waiting on it.
	select {
	case err := <-sendErr:
		if err != nil {
			fail("the sender reported: %v", err)
		}
	case <-time.After(60 * time.Second):
		fail("the far end has the data but the deaf caller never heard it acknowledged")
	}
	// And it got through for the reason this test is about, not by luck: the
	// answerer, and only the answerer, holds carrier longer.
	if got := b.radio.LeadTime(); got <= radio.DefaultTXDelay {
		// Unless there was nothing to learn. The answerer knows a reply went
		// unheard by what comes again: one repeated call is enough, and it
		// takes the same data frame repeated twice running. A reply that
		// begins after the caller's deaf time is heard, and a machine slow to
		// decode sends its replies that late, lead or no lead. Hosted runners
		// did on 2027-01-01.
		calls, data, heard := stationLogFor(t).repeats("TESTB")
		if calls == 0 && data < 2 {
			t.Skipf("the caller repeated no call and no data frame twice running, so nothing told the answerer "+
				"its replies went unheard: this run measured the machine, and its verdict is void; it heard %v", heard)
		}
		t.Logf("TESTB heard %v", heard)
		fail("the transfer completed but the answerer's lead is still %v", got)
	}
	if got := a.radio.LeadTime(); got != radio.DefaultTXDelay {
		fail("the caller's lead moved to %v; nothing it sent went unheard", got)
	}
	// The log is what excuses a run above, so it has to show the repeats in a
	// run that needed them: a line arq words differently would read as none.
	if calls, data, heard := stationLogFor(t).repeats("TESTB"); calls == 0 && data < 2 {
		t.Errorf("the answerer lengthened its lead, and its log shows nothing repeated: %v", heard)
	}
	requireQuiet(t, c)
	t.Logf("delivered %d bytes in %.0fs to a caller deaf for 900 ms after each unkey; the answerer's lead grew to %v",
		total, time.Since(started).Seconds(), b.radio.LeadTime())
}
