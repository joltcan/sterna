package ofdm

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy"
)

func payload(n int, seed int64) []byte {
	out := make([]byte, n)
	x := uint64(seed)*6364136223846793005 + 1
	for i := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[i] = byte(x >> 33)
	}
	return out
}

// pad puts silence either side, as a real receiver always sees.
func pad(pcm []int16) []int16 {
	full := make([]int16, len(pcm)+2*sampleRate/4)
	copy(full[sampleRate/4:], pcm)
	return full
}

func TestRoundTripOnAPerfectChannel(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	want := payload(w.MaxPayload(), 1)
	pcm, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	got := w.NewReceiver().Process(pad(pcm))
	if len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("decoded %d frames, want exactly one matching the payload", len(got))
	}
}

// A sound card delivers audio in chunks, never as one buffer, so the receiver
// has to give the same answer either way.
//
// This is the test the port existed to make pass. The burst gate used to
// threshold at a fraction of the loudest block in the whole buffer, which
// changes as audio arrives — so the same transmission was gated differently
// depending on where the chunk boundaries fell, and the prototype decoded 0 of
// 16 frames when fed the way a radio actually delivers them.
func TestChunkedDeliveryDecodesTheSameAsOneShot(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	want := payload(w.MaxPayload(), 2)
	pcm, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	full := pad(pcm)

	oneShot := w.NewReceiver().Process(full)
	if len(oneShot) != 1 {
		t.Fatalf("one-shot decode produced %d frames, want 1", len(oneShot))
	}

	// 1024 is a common ALSA period; 4800 is sterna's own 100 ms chunk.
	for _, chunk := range []int{256, 1024, 4800} {
		rx := w.NewReceiver()
		var got [][]byte
		for i := 0; i < len(full); i += chunk {
			got = append(got, rx.Process(full[i:min(i+chunk, len(full))])...)
		}
		if len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Errorf("chunk %d: decoded %d frames, want exactly one matching the payload",
				chunk, len(got))
		}
	}
}

// Every mode has to survive a clean path, or the ladder has rungs that do not
// hold weight.
func TestEveryModeRoundTrips(t *testing.T) {
	for _, m := range Modes {
		w, err := NewWaveform(m.Name)
		if err != nil {
			t.Fatal(err)
		}
		want := payload(w.MaxPayload(), 3)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
		got := w.NewReceiver().Process(pad(pcm))
		if len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Errorf("%s: decoded %d frames, want one matching", m.Name, len(got))
		}
	}
}

// The waveform must survive the impairments it was designed against, measured
// through the shared simulator rather than a private copy of it.
func TestSurvivesTheFMPresets(t *testing.T) {
	for _, p := range []struct {
		name string
		cfg  channel.Config
	}{
		{"Cable", channel.Cable},
		{"GoodFM", channel.GoodFM},
		{"MarginalFM", channel.MarginalFM},
	} {
		w, err := NewWaveform("QPSK-1/2")
		if err != nil {
			t.Fatal(err)
		}
		want := payload(w.MaxPayload(), 4)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		dirty := channel.New(p.cfg, sampleRate).Apply(pad(pcm))
		got := w.NewReceiver().Process(dirty)
		if len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Errorf("%s: decoded %d frames, want one matching", p.name, len(got))
		}
	}
}

// Nothing may be emitted from noise. A frame that was never sent is worse than
// a frame that was missed, because everything above this layer trusts a
// delivered payload absolutely.
func TestHopelessEmitsNothing(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := w.Modulate(payload(w.MaxPayload(), 5))
	if err != nil {
		t.Fatal(err)
	}
	for seed := int64(0); seed < 6; seed++ {
		cfg := channel.Hopeless
		cfg.Seed = seed
		dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))
		if got := w.NewReceiver().Process(dirty); len(got) != 0 {
			t.Errorf("seed %d: emitted %d frames from an undecodable signal", seed, len(got))
		}
	}
}

// The link layer only ever sees the interfaces.
func TestSatisfiesThePhyInterfaces(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	var m phy.Modem = w
	if m.SampleRate() != sampleRate {
		t.Errorf("SampleRate() = %d, want %d", m.SampleRate(), sampleRate)
	}
	if m.FrameDuration(m.MaxPayload()) <= 0 {
		t.Error("FrameDuration must be positive")
	}
	// Level is the peak of the audio last handed over, as a fraction of full
	// scale: carrier sense reads it through this interface. It was checked
	// for being negative, which a peak of absolute values cannot be.
	var r phy.Receiver = w.NewRx()
	r.Reset()
	half := make([]int16, 4800)
	half[100], half[200] = 16384, -8192
	r.Process(half)
	if got := r.Level(); got < 0.45 || got > 0.55 {
		t.Errorf("Level() = %.3f after audio peaking at half scale, want 0.5", got)
	}
	r.Process(make([]int16, 4800))
	if got := r.Level(); got > 0.01 {
		t.Errorf("Level() = %.3f after a chunk of silence, want the level of that chunk", got)
	}
	// Two impulses cannot tell which side of the receive highpass the peak
	// is taken on, and a peak taken in front of it passed the above (review
	// of 2026-12-28). A converter's DC offset can: on anyradio, which has
	// the highpass, half-scale DC is a step in its first chunk and nothing
	// in its second.
	ar, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r = ar.NewRx()
	dc := make([]int16, 4800)
	for i := range dc {
		dc[i] = 16384
	}
	r.Process(dc)
	first := r.Level()
	if first < 0.4 || first > 0.55 {
		t.Errorf("Level() = %.3f after the first chunk of half-scale DC, want the step, about 0.48", first)
	}
	r.Process(dc)
	t.Logf("half-scale DC on anyradio: Level() %.3f after the first chunk, %.3f after the second", first, r.Level())
	if got := r.Level(); got > 0.01 {
		t.Errorf("Level() = %.3f after a second chunk of half-scale DC: the level is not taken behind the receive highpass", got)
	}
}

// Two receivers running at once is not an exotic case: a station demodulates
// continuously while it prepares a transmission, and the ARQ tests run several
// stations in one process. This package kept three package-level lazy caches —
// FFT plans, constellations and the time-domain sync symbol — each written on
// first use with no synchronisation. One turned out to be dead code, and the
// other two are now built eagerly or under a Once. Run with -race.
//
// One profile in eight goroutines is not the whole story: the sync-symbol
// cache was keyed to one carrier width as well as written lazily, so it could
// be race-free and still hand the wrong template to a receiver of a second
// profile. TestConcurrentReceiversOfTwoProfilesDoNotRace is that case.
func TestConcurrentReceiversDoNotRace(t *testing.T) {
	w, err := NewWaveform("QAM16-3/4")
	if err != nil {
		t.Fatal(err)
	}
	want := payload(w.MaxPayload(), 9)
	pcm, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	full := pad(pcm)

	const workers = 8
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			got := w.NewReceiver().Process(full)
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				errs <- fmt.Errorf("decoded %d frames, want one matching", len(got))
				return
			}
			errs <- nil
		}()
	}
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// Modulating and demodulating at the same time is what a real station does.
func TestModulateAndDemodulateConcurrently(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 4; i++ {
			if _, err := w.Modulate(payload(w.MaxPayload(), int64(i))); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	want := payload(w.MaxPayload(), 100)
	pcm, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	// The bytes as well as the count: a modulator sharing state with the
	// one in the goroutine would still produce a frame, of the wrong octets.
	if got := w.NewReceiver().Process(pad(pcm)); len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Errorf("decoded %d frames while modulating, want the one sent", len(got))
	}
	<-done
}

// A frame whose header decodes and whose payload does not must move the
// Undecoded counter — that death is otherwise indistinguishable from a
// frame that was never transmitted, which is how three dead bench
// acknowledgements read as a silent channel.
func TestUndecodedCountsHeaderOnlyDeaths(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	sent := payload(13, 11)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}
	// Silence the last quarter: the preamble, references and header survive,
	// the tail data symbols do not, so the receiver commits to the frame and
	// then loses it.
	for i := len(burst) * 3 / 4; i < len(burst); i++ {
		burst[i] = 0
	}
	var stream []int16
	stream = append(stream, make([]int16, sampleRate)...)
	stream = append(stream, burst...)
	stream = append(stream, make([]int16, sampleRate)...)

	rx := w.NewRx()
	if got := feed(rx, stream, 4800); len(got) != 0 {
		t.Fatalf("the mutilated frame decoded (%d frames); the test proves nothing", len(got))
	}
	if n := rx.Undecoded(); n != 1 {
		t.Fatalf("Undecoded() = %d after a header-only death; want 1", n)
	}
}

// A zero-length payload encodes header length 0, which every receiver rejects
// at the header gate. Modulating it would key the transmitter, spend the
// airtime and put a burst on the air that cannot be decoded by construction.
func TestModulateRefusesTheEmptyPayload(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Modulate(nil); err == nil {
		t.Fatal("Modulate accepted an empty payload; every receiver rejects length 0, so this is airtime spent on an undecodable burst")
	}
	if _, err := w.Modulate([]byte{0x01}); err != nil {
		t.Fatalf("a one-byte payload must still modulate: %v", err)
	}
}

// The frame ceiling is octets, not blocks. The transmitter used to stop at
// 127 blocks "because that is what the header can describe", which misread
// the header: the length field counts octets, and 4095 octets is 128 blocks
// with the last part-used. Every receiver in the tree already accepted such a
// frame; only the sender refused to build one, giving away 31 octets per
// maximum frame.
func TestTheFrameCeilingIsOctetsNotWholeBlocks(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	if got := w.MaxPayload(); got != maxFrameBytes {
		t.Fatalf("MaxPayload at the ceiling is %d, want %d — the block arithmetic must not promise what the length field cannot state", got, maxFrameBytes)
	}

	// A maximum-length frame must survive the round trip, part-used final
	// block and all.
	sent := payload(maxFrameBytes, 3)
	pcm, err := w.Modulate(sent)
	if err != nil {
		t.Fatalf("modulating a %d-octet payload: %v", len(sent), err)
	}
	rx := w.NewRx()
	var got [][]byte
	// Leading quiet first: the burst gate's floor is learned from
	// sub-threshold blocks, so a receiver handed a burst as its very first
	// sample has nothing to measure a floor against and gates nothing. Every
	// real capture has a floor before the signal; a test without one is
	// testing the harness.
	rng := rand.New(rand.NewSource(21))
	quiet := make([]int16, 4800)
	for i := 0; i < 20; i++ {
		for j := range quiet {
			quiet[j] = int16(rng.Intn(64) - 32)
		}
		rx.Process(quiet)
	}
	for lo := 0; lo < len(pcm); lo += 4800 {
		got = append(got, rx.Process(pcm[lo:min(lo+4800, len(pcm))])...)
	}
	for i := 0; i < 10; i++ {
		for j := range quiet {
			quiet[j] = int16(rng.Intn(64) - 32)
		}
		got = append(got, rx.Process(quiet)...)
	}
	if len(got) != 1 || !bytes.Equal(got[0], sent) {
		t.Fatalf("a maximum-length frame did not round-trip: got %d frames", len(got))
	}

	// One octet more is refused, because the header could not state it.
	if _, err := w.Modulate(payload(maxFrameBytes+1, 3)); err == nil {
		t.Fatal("a payload one octet past the header's reach was accepted")
	}
}
