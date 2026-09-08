package link

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A station must never acknowledge its own transmission.
//
// The mechanism is the one capturelatency_test.go measures a threshold for,
// taken to its worst conclusion. Audio recorded while keyed is delivered after
// unkey, because the capture ring is deep; whatever the rig leaks from
// transmit into receive is in that audio; and the demodulator, freshly reset,
// reads it as a peer's signal. Nothing above the waveform can tell the
// difference, because the frames that carry a session -- data, acknowledgement,
// SREJ -- carry no callsign. arq.forMe can only check the session identifier,
// and both ends of a session share it. A station therefore accepts its own
// data frames as though the far end had sent them.
//
// What makes that worth a test of its own is the consequence, which is not a
// slow link but a false one. Before internal/radio learned to recognise its own
// frames, this test's station reported the transfer to its application as
// delivered -- Send returned nil, 256 bytes "received" -- while the peer was
// deaf and had received nothing whatsoever. That breaks the property everything
// above the waveform is built on: a delivery that is reported must be real.
//
// The isolation is what makes the result unambiguous rather than suggestive.
// The forward path is cut to zero gain the instant the session is up, so the
// peer can hear nothing and can answer nothing. TXLeak is applied inside each
// station, on its own capture, and is untouched by the cut. From that moment
// every frame reaching the sender's demodulator is necessarily its own.
//
// The assertion is only that the sender must not be fooled. It is NOT asserted
// that the transfer succeeds: the peer is deaf by construction, so failing is
// the honest outcome and the only one available.
func TestStationDoesNotAcknowledgeItself(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a transfer and its retries in real time")
	}
	const (
		// Deep enough that a whole frame fits in the backlog, which is what
		// the failure needs. Inside the 800 ms an eight-period ALSA ring of
		// 100 ms periods can deliver.
		lat  = 900 * time.Millisecond
		txd  = 500 * time.Millisecond
		size = 256
	)
	c := benchCable(t, func(cfg *Config) {
		cfg.A.CaptureLatency, cfg.B.CaptureLatency = lat, lat
		// Each station hears its own transmitter, as a rig with any
		// crosstalk does.
		cfg.A.TXLeak, cfg.B.TXLeak = 0.5, 0.5
	})
	ctx := testCtx(t)
	tune := func(r *radio.Config, a *arq.Config, _ *ofdm.Waveform) {
		r.TXDelay = txd
		a.Adapt = false
	}
	a := newStation(t, "TESTA", "QAM16-3/4", c.A(), tune, false)
	b := newStation(t, "TESTB", "QAM16-3/4", c.B(), tune, false)
	c.Start(ctx)
	a.waitClear(t, 15*time.Second)
	b.waitClear(t, 15*time.Second)

	b.sess.SetListen(true)
	if err := a.sess.Connect("TESTB"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	// Cut what B can hear, and only that.
	c.SetGain(AtoB, 0)

	err := a.sess.Send(payloadOf(size, 'X'))
	if err == nil {
		t.Errorf("Send reported %d bytes delivered to a station that could not "+
			"hear them: the sender acknowledged its own transmission, heard "+
			"through its own receiver. A reported delivery has to be a real one.",
			size)
	}
	if got := len(b.events.received()); got != 0 {
		t.Fatalf("the peer received %d bytes over a cut path, so this test is "+
			"not measuring what it claims", got)
	}
	if got := len(a.events.received()); got != 0 {
		t.Errorf("the sender delivered %d bytes of its own transmission to its "+
			"own application", got)
	}
}
