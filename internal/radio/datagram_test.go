package radio

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// The radio is what the program hands the link layer (cmd/sterna), so it is
// the radio that has to say how long a transmission keys for: without this
// the datagram's keyed-time bound would silently not apply.
var _ arq.KeyedTimer = (*Radio)(nil)

// linkOver runs the real link layer over r until the test ends.
func linkOver(t *testing.T, r *Radio, call string, adapt bool) *arq.Session {
	t.Helper()
	cfg := arq.DefaultConfig()
	cfg.MyCall = call
	cfg.Adapt = adapt
	s, err := arq.New(cfg, r)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	go func() {
		for range s.Events() {
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

// A datagram is a transmission, so the monitor interlock refuses it where
// it refuses everything: the link layer takes the datagram, builds both
// frames and offers them, and the radio keys nothing, plays nothing and
// counts no keyup. The link layer in turn reports that nothing was keyed,
// which is what keeps a monitor station's refusals from starting an
// interval.
func TestMonitorOnlyRefusesADatagram(t *testing.T) {
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.Monitor = true
	r := New(cfg, dev, key, fsk.New(), nil)
	s := linkOver(t, r, "SM0ABC", false)
	for i := 0; i < 2; i++ {
		err := s.SendDatagram(arq.DatagramKindOctets, []byte("hi"))
		if !errors.Is(err, ErrMonitorOnly) || !errors.Is(err, arq.ErrNotKeyed) {
			t.Fatalf("attempt %d: %v; want the interlock's refusal, marked as having keyed nothing", i, err)
		}
	}
	if k, p, n := key.keys.Load(), dev.plays.Load(), r.Keyups(); k != 0 || p != 0 || n != 0 {
		t.Errorf("a monitor-only station keyed %d times, played %d times and counted %d keyups for a datagram", k, p, n)
	}
}

func datagramFrames(t *testing.T, call string, content int) (id, dg []byte) {
	t.Helper()
	id, err := (&wire.Frame{Type: wire.TypeID, Src: call, Payload: []byte(call)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	dg, err = (&wire.Frame{Type: wire.TypeBeacon, Src: call, Dst: "ALL",
		Payload: append([]byte{arq.DatagramKindOctets}, make([]byte, content)...)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	return id, dg
}

// KeyedTime is the figure the datagram's bound is judged by, so it has to be
// what the radio will key for: the lead in force, the audio it would
// modulate for those frames with the gap between them, and the tail. Here
// against the modulator's own sample count, at every rung and at the
// longest lead.
func TestKeyedTimeIsTheLeadTheAudioAndTheTail(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	var modem phy.Modem = w
	r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, modem, nil)
	id, dg := datagramFrames(t, "SM0ABC-123", arq.DatagramMaxContent)
	for _, lead := range []time.Duration{0, MaxLeadTime} {
		lead = r.SetLeadTime(lead)
		for {
			_, audio, err := r.modulate([][]byte{id, dg}, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := lead + audio + r.cfg.TXTail
			got := r.KeyedTime([]int{len(id), len(dg)})
			if d := got - want; d < -time.Millisecond || d > time.Millisecond {
				t.Errorf("%s, lead %s: KeyedTime says %s; lead, modulated audio and tail are %s", r.TxMode(), lead, got, want)
			}
			// One frame alone has no gap in it.
			_, one, err := r.modulate([][]byte{dg}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d := r.KeyedTime([]int{len(dg)}) - (lead + one + r.cfg.TXTail); d < -time.Millisecond || d > time.Millisecond {
				t.Errorf("%s: KeyedTime of the datagram alone is off by %s", r.TxMode(), d)
			}
			if !r.StepDown() {
				break
			}
		}
		for r.StepUp() {
		}
	}
	if r.KeyedTime(nil) != 0 {
		t.Error("no frames key for no time")
	}
}

// The real radio behind the real link layer: a full datagram from a
// ten-character callsign, on anyradio as shipped, keys once, at the calling
// rung, for the 2.01 s the documents give, and leaves the ladder where it
// stood. TestWhatTheDatagramIntervalCosts in internal/tnc computes the
// figure from the waveform's samples; here the transmitter is held for it.
func TestADatagramKeysForWhatTheDocumentsSay(t *testing.T) {
	if testing.Short() {
		t.Skip("keys a datagram in real time")
	}
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	key := &spanKeyer{}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.5 // marks the squelch ready
	cfg.Persistence = 1     // a clear channel is taken at the first slot
	r := New(cfg, &pacedDevice{rate: w.SampleRate()}, key, w, nil)
	s := linkOver(t, r, "SM0ABC-123", true)
	if err := s.SendDatagram(arq.DatagramKindOctets, make([]byte, arq.DatagramMaxContent)); err != nil {
		t.Fatalf("SendDatagram: %v", err)
	}
	key.mu.Lock()
	spans := append([]time.Duration(nil), key.spans...)
	key.mu.Unlock()
	if len(spans) != 1 {
		t.Fatalf("%d transmissions for one datagram; the identification and the datagram share one", len(spans))
	}
	const want = 2010 * time.Millisecond
	t.Logf("keyed %.2f s", spans[0].Seconds())
	// Never shorter than the figure, and longer only by what a loaded
	// machine adds to three sleeps.
	if spans[0] < want-10*time.Millisecond || spans[0] > want+time.Second {
		t.Errorf("keyed for %.2f s; the waveform's samples make it %.2f s at the calling rung", spans[0].Seconds(), want.Seconds())
	}
	if got := r.TxMode(); got != "QAM16-3/4" {
		t.Errorf("the datagram left the ladder at %s", got)
	}
	// The next is refused by the interval, with nothing keyed.
	if err := s.SendDatagram(arq.DatagramKindOctets, []byte("x")); !errors.Is(err, arq.ErrDatagramRate) {
		t.Errorf("a second datagram at once: %v; want the interval's refusal", err)
	}
	if n := r.Keyups(); n != 1 {
		t.Errorf("%d keyups after a refused datagram", n)
	}
}

// The keyed-time bound on the real radio, where the callsign, the lead and
// the rung all come from outside the link layer: a 24-character callsign,
// pinned at BPSK-1/2 with the longest lead, would key for 5.53 s with a full
// datagram, and is refused with nothing keyed; the same station sends a
// shorter one. No setting of the three takes a datagram past five seconds.
func TestADatagramThatWouldKeyPastFiveSecondsIsRefusedByTheRadiosOwnFigures(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for w.StepDown() {
	}
	dev, key := &recordingDevice{}, &recordingKeyer{}
	cfg := DefaultConfig()
	cfg.TXDelay = MaxLeadTime
	cfg.BusyThreshold = 0.5
	cfg.Persistence = 1
	cfg.TXTail = time.Millisecond // nothing here needs the tail waited out
	r := New(cfg, dev, key, w, nil)
	call := strings.Repeat("A", 24)
	id, dg := datagramFrames(t, call, arq.DatagramMaxContent)
	// The documents' 5.53 s is at the default 30 ms tail.
	if got := (r.KeyedTime([]int{len(id), len(dg)}) - cfg.TXTail + DefaultConfig().TXTail).Round(10 * time.Millisecond); got != 5530*time.Millisecond {
		t.Errorf("a full datagram from a 24-character callsign at BPSK-1/2 and a 2 s lead keys for %s; SPEC 30.15.2 says 5.53 s", got)
	}
	s := linkOver(t, r, call, false)
	err = s.SendDatagram(arq.DatagramKindOctets, make([]byte, arq.DatagramMaxContent))
	if !errors.Is(err, arq.ErrDatagramTooLong) || !errors.Is(err, arq.ErrNotKeyed) {
		t.Fatalf("got %v; want it refused as too long, with nothing keyed", err)
	}
	if n := r.Keyups(); n != 0 || key.keys.Load() != 0 {
		t.Fatalf("the radio keyed %d times for a datagram refused as too long", n)
	}
	// How much does fit under the limit at this callsign, lead and rung.
	fits := 0
	for n := 1; n <= arq.DatagramMaxContent; n++ {
		_, f := datagramFrames(t, call, n)
		if r.KeyedTime([]int{len(id), len(f)}) > arq.DatagramMaxKeyed {
			break
		}
		fits = n
	}
	t.Logf("a 24-character callsign at BPSK-1/2 and a 2 s lead can send %d content octets", fits)
	if fits == 0 || fits >= arq.DatagramMaxContent {
		t.Fatalf("%d content octets fit; the case is meant to sit between none and all", fits)
	}
}
