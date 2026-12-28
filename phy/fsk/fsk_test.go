package fsk

import (
	"bytes"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/phy"
)

func roundTrip(t *testing.T, payload []byte, transform func([]int16) []int16) [][]byte {
	t.Helper()
	m := New()
	samples, err := m.Modulate(payload)
	if err != nil {
		t.Fatalf("modulate: %v", err)
	}
	if transform != nil {
		samples = transform(samples)
	}
	rx := m.NewReceiver()
	// Feed in chunks to prove the receiver survives arbitrary chunk boundaries.
	var got [][]byte
	for off := 0; off < len(samples); off += 997 {
		end := off + 997
		if end > len(samples) {
			end = len(samples)
		}
		got = append(got, rx.Process(samples[off:end])...)
	}
	return got
}

func TestRoundTripClean(t *testing.T) {
	payload := []byte("MBL TNR:0001 PRI:R DT:2026-07-23 TXT:Test message over the bring-up waveform")
	got := roundTrip(t, payload, nil)
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 frame, got %d", len(got))
	}
	if !bytes.Equal(got[0], payload) {
		t.Fatalf("payload mismatch:\n got %q\nwant %q", got[0], payload)
	}
}

func TestRoundTripEmptyAndMax(t *testing.T) {
	for _, n := range []int{0, 1, 255, 1024} {
		payload := make([]byte, n)
		for i := range payload {
			payload[i] = byte(i * 7)
		}
		got := roundTrip(t, payload, nil)
		if len(got) != 1 || !bytes.Equal(got[0], payload) {
			t.Fatalf("length %d: got %d frames, equal=%v", n, len(got), len(got) == 1 && bytes.Equal(got[0], payload))
		}
	}
}

func TestOversizedPayloadRejected(t *testing.T) {
	if _, err := New().Modulate(make([]byte, maxPayload+1)); err == nil {
		t.Fatal("expected an error for an oversized payload")
	}
}

// The receiver must find a frame that does not start at sample zero and is
// surrounded by silence, which is what happens on the air.
func TestRoundTripWithLeadingSilence(t *testing.T) {
	payload := []byte("hello from the far end")
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := make([]int16, 3000)
		out = append(out, s...)
		return append(out, make([]int16, 3000)...)
	})
	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("got %d frames, want 1 matching frame", len(got))
	}
}

// A noisy but usable channel should still decode. This is a sanity check on the
// detector, not a performance claim: the waveform built for performance is
// phy/ofdm.
func TestRoundTripWithNoise(t *testing.T) {
	payload := []byte("noise tolerance check")
	rng := rand.New(rand.NewSource(1))
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := make([]int16, len(s))
		for i, v := range s {
			n := rng.NormFloat64() * 0.25 * amplitude
			x := float64(v) + n
			out[i] = int16(math.Max(-32768, math.Min(32767, x)))
		}
		return out
	})
	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("got %d frames, want 1 matching frame", len(got))
	}
}

// Corrupting the middle of a frame must not produce a frame: a bad decode has
// to be silent, never wrong. Everything above the PHY trusts this.
func TestCorruptedFrameIsDropped(t *testing.T) {
	payload := []byte("this frame will be damaged in transit")
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := append([]int16(nil), s...)
		mid := len(out) / 2
		for i := mid; i < mid+SamplesPerSymbol*8 && i < len(out); i++ {
			out[i] = 0
		}
		return out
	})
	// Nothing at all, not merely nothing equal to what was sent: a frame
	// delivered with other contents is the wrong decode this rule forbids,
	// and "differs from the original" is the assertion that lets it through.
	if len(got) != 0 {
		t.Fatalf("a damaged frame delivered %d frame(s): %q", len(got), got)
	}
}

// toneEnergy is how much of one stretch of audio sits at a frequency, by
// quadrature correlation. The test's own detector, with the frequencies
// written out as numbers, so it does not move if the modem's constants do.
func toneEnergy(s []int16, hz float64) float64 {
	var c, q float64
	for i, v := range s {
		a := 2 * math.Pi * hz * float64(i) / 48000
		c += float64(v) * math.Cos(a)
		q += float64(v) * math.Sin(a)
	}
	return c*c + q*q
}

// symbolAt is the 40 samples of symbol k of a burst that starts at sample 0.
func symbolAt(s []int16, k int) []int16 { return s[k*40 : (k+1)*40] }

// flipSymbol replaces symbol k with the other tone at full level: one bit
// received wrong, and received confidently.
func flipSymbol(s []int16, k int) {
	sym := symbolAt(s, k)
	hz := 1200.0
	if toneEnergy(sym, 1200) > toneEnergy(sym, 2400) {
		hz = 2400
	}
	for i := range sym {
		sym[i] = int16(18000 * math.Sin(2*math.Pi*hz*float64(i)/48000))
	}
}

// The CRC is the whole of "a delivered frame is one that was sent" for this
// waveform: wire.Decode has no integrity check of its own, so whatever the
// receiver hands up is acted on. With the comparison removed the receiver
// delivered whatever bits followed a sync word and every test passed,
// because the only test of damage asked that no frame equal the original
// and 3 s of noise never reaches a sync word.
//
// Each damage here is one a channel does: a dropout, a single bit received
// wrong in the payload, and a single bit received wrong in the CRC itself.
// The last delivers the original payload if the check is missing, which is
// still a frame nothing vouches for.
func TestDamagedFrameDeliversNothing(t *testing.T) {
	// Frame layout in symbols: 24 octets of preamble, 2 of sync, 2 of length,
	// then the payload, then 2 of CRC; 8 symbols an octet.
	const payloadAt = (24 + 2 + 2) * 8
	text := []byte("this frame will be damaged in transit")
	ones := bytes.Repeat([]byte{0xFF}, 40) // silence reads as 0, so the dropout must land on 1s

	if got := roundTrip(t, text, nil); len(got) != 1 || !bytes.Equal(got[0], text) {
		t.Fatalf("the undamaged frame did not decode (%d frames); the cases below would prove nothing", len(got))
	}
	for _, tc := range []struct {
		name    string
		payload []byte
		damage  func(s []int16)
	}{
		{"eight symbols of dropout in the payload", ones, func(s []int16) {
			for i := (payloadAt + 20*8) * 40; i < (payloadAt+21*8)*40; i++ {
				s[i] = 0
			}
		}},
		{"one payload bit received wrong", text, func(s []int16) { flipSymbol(s, payloadAt+5*8+3) }},
		{"the last payload bit received wrong", text, func(s []int16) { flipSymbol(s, payloadAt+len(text)*8-1) }},
		{"the first CRC bit received wrong", text, func(s []int16) { flipSymbol(s, payloadAt+len(text)*8) }},
		{"the last CRC bit received wrong", text, func(s []int16) { flipSymbol(s, payloadAt+len(text)*8+15) }},
	} {
		got := roundTrip(t, tc.payload, func(s []int16) []int16 {
			out := append([]int16(nil), s...)
			tc.damage(out)
			// Trailing silence, so a decoder still collecting bits at the
			// end of the burst has every chance to finish and deliver.
			return append(out, make([]int16, 4000)...)
		})
		if len(got) != 0 {
			t.Errorf("%s: delivered %d frame(s), first %q; a damaged frame must deliver nothing", tc.name, len(got), got[0])
		}
	}
}

// feedOctets pushes octets into one phase decoder, most significant bit
// first as they are sent, and returns what it delivered.
func feedOctets(d *phaseDecoder, octets ...byte) [][]byte {
	var out [][]byte
	for _, o := range octets {
		for bit := 7; bit >= 0; bit-- {
			if f := d.feed(o&(1<<uint(bit)) != 0); f != nil {
				out = append(out, f)
			}
		}
	}
	return out
}

// body is what follows the sync word: length, payload and the CRC over both.
func body(payload []byte) []byte {
	b := []byte{byte(len(payload) >> 8), byte(len(payload))}
	b = append(b, payload...)
	crc := phy.CRC16(b)
	return append(b, byte(crc>>8), byte(crc))
}

// The same rule one layer down, on the bits, where no amount of audio luck
// can hide it: preamble, sync, length and payload exactly as sent, and a CRC
// one bit out. Then the reverse, a payload one bit out under the CRC of the
// original.
func TestPhaseDecoderDeliversOnlyWhatTheCRCVouchesFor(t *testing.T) {
	start := []byte{0x55, 0x55, 0x2D, 0xD4}
	payload := []byte("vouched for")
	good := body(payload)

	var d phaseDecoder
	if got := feedOctets(&d, append(start, good...)...); len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("an intact frame fed as bits delivered %q; the refusals below would prove nothing", got)
	}

	for bit := 0; bit < 16; bit++ {
		bad := append([]byte(nil), good...)
		bad[len(bad)-2+bit/8] ^= 0x80 >> uint(bit%8)
		d = phaseDecoder{}
		if got := feedOctets(&d, append(start, bad...)...); len(got) != 0 {
			t.Errorf("CRC bit %d wrong: delivered %q", bit, got)
		}
	}
	for bit := 0; bit < len(payload)*8; bit++ {
		bad := append([]byte(nil), good...)
		bad[2+bit/8] ^= 0x80 >> uint(bit%8)
		d = phaseDecoder{}
		if got := feedOctets(&d, append(start, bad...)...); len(got) != 0 {
			t.Errorf("payload bit %d wrong: delivered %q", bit, got)
		}
	}
}

func TestPureNoiseProducesNoFrames(t *testing.T) {
	m := New()
	rx := m.NewReceiver()
	rng := rand.New(rand.NewSource(7))
	noise := make([]int16, SampleRate*3) // three seconds
	for i := range noise {
		noise[i] = int16(rng.NormFloat64() * 4000)
	}
	if got := rx.Process(noise); len(got) != 0 {
		t.Fatalf("decoded %d frames from pure noise", len(got))
	}
}

func TestBackToBackFrames(t *testing.T) {
	m := New()
	var stream []int16
	want := [][]byte{[]byte("first"), []byte("second"), []byte("third")}
	for _, p := range want {
		s, err := m.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, s...)
		stream = append(stream, make([]int16, 2000)...) // inter-frame gap
	}
	rx := m.NewReceiver()
	got := rx.Process(stream)
	if len(got) != len(want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("frame %d: got %q want %q", i, got[i], want[i])
		}
	}
}
