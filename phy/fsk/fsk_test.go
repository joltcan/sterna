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

// flipSymbol replaces symbol k with the other tone: one bit received wrong,
// and received confidently. It is written half again as loud as the burst
// around it, because the receiver reads at forty symbol phases and one that
// straddles two symbols evenly goes to the louder: at the burst's own level
// such a phase can still read the original bit, and the damage the test
// means to do would depend on a tie.
func flipSymbol(s []int16, k int) {
	peak := 0.0
	for _, v := range s {
		peak = math.Max(peak, math.Abs(float64(v)))
	}
	sym := symbolAt(s, k)
	hz := 1200.0
	if toneEnergy(sym, 1200) > toneEnergy(sym, 2400) {
		hz = 2400
	}
	for i := range sym {
		sym[i] = int16(math.Min(32767, 1.5*peak) * math.Sin(2*math.Pi*hz*float64(i)/48000))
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

// Level is what the station's carrier sense reads on this waveform: the radio
// layer has no other meter for an FSK receiver, and compares this figure with
// its squelch threshold before every transmission. Stuck at zero it reads the
// channel clear for ever and the station transmits over traffic, and carrier
// sense is one of the rules that cannot be switched off. Nothing executed it.
//
// The figures: a frame is a constant-envelope tone at 0.55 of full scale, so
// its RMS is 0.55/sqrt(2) = 0.389; the smoothing has a time constant of about
// 42 ms, so half a second either way is settled.
func TestLevelFollowsTheSignal(t *testing.T) {
	m := New()
	rx := m.NewReceiver()

	rx.Process(make([]int16, 24000))
	if l := rx.Level(); l != 0 {
		t.Errorf("Level after half a second of silence = %v, want 0", l)
	}

	frame, err := m.Modulate(bytes.Repeat([]byte{0xA5}, 200))
	if err != nil {
		t.Fatal(err)
	}
	rx.Process(frame)
	if l := rx.Level(); l < 0.37 || l > 0.40 {
		t.Errorf("Level at the end of a frame = %.4f; a tone at 0.55 of full scale is 0.389 RMS", l)
	}

	rx.Process(make([]int16, 24000))
	if l := rx.Level(); l > 0.01 {
		t.Errorf("Level half a second after the carrier dropped = %.4f; a channel that has gone quiet must read quiet", l)
	}

	// Full scale is 1, and nothing reads above it.
	loud := make([]int16, 24000)
	for i := range loud {
		loud[i] = 32767
		if i%40 >= 20 {
			loud[i] = -32768
		}
	}
	rx.Process(loud)
	if l := rx.Level(); l < 0.99 || l > 1 {
		t.Errorf("Level on a full-scale square wave = %.4f, want 1", l)
	}
}

// The radio layer calls Reset after its own transmission, so that whatever
// the receiver had begun to collect before the station keyed is not finished
// off with audio from after it. Emptied, Reset passed every test in the tree.
//
// Half a frame, then Reset, then the other half: with no Reset the two
// halves are one frame and it is delivered, which the first run here shows.
//
// That case alone holds Reset only as a whole. With the forty decoders left
// as they were and only the window count cleared, the old frame resumes one
// symbol out of step and dies on its CRC, so the case passed with the half of
// Reset that matters most removed. The two halves therefore have a case each
// below.
func TestResetDiscardsAPartialFrame(t *testing.T) {
	m := New()
	a, err := m.Modulate([]byte("begun before the reset"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Modulate([]byte("sent after it"))
	if err != nil {
		t.Fatal(err)
	}
	rest := append(append(append([]int16(nil), a[len(a)/2:]...), make([]int16, 2000)...), b...)
	rest = append(rest, make([]int16, 2000)...)

	rx := m.NewReceiver()
	got := append(rx.Process(a[:len(a)/2]), rx.Process(rest)...)
	if len(got) != 2 || string(got[0]) != "begun before the reset" || string(got[1]) != "sent after it" {
		t.Fatalf("without a reset the stream should deliver both frames, got %q", got)
	}

	rx = m.NewReceiver()
	got = rx.Process(a[:len(a)/2])
	rx.Reset()
	got = append(got, rx.Process(rest)...)
	if len(got) != 1 || string(got[0]) != "sent after it" {
		t.Errorf("after a reset in mid-frame the receiver delivered %q; want only the frame sent after it", got)
	}

	// The decoders themselves. The station keys in the middle of a long frame
	// and the reply to its own transmission is the next thing on the channel.
	// A decoder still in the long frame takes the reply's preamble, sync word
	// and payload as that frame's payload, and the reply is gone. The long
	// frame is cut on a symbol boundary so that the reply arrives at the
	// phase those same decoders read; at any other phase it could be decoded
	// by decoders the long frame never held, and would show nothing.
	long, err := m.Modulate(bytes.Repeat([]byte{0xA5}, maxPayload))
	if err != nil {
		t.Fatal(err)
	}
	cut := len(long) / 2 / SamplesPerSymbol * SamplesPerSymbol
	reply := append(append([]int16(nil), b...), make([]int16, 2000)...)

	rx = m.NewReceiver()
	if got := append(rx.Process(long[:cut]), rx.Process(reply)...); len(got) != 0 {
		t.Fatalf("with no reset the decoders in the long frame should swallow the reply, "+
			"or this case shows nothing; delivered %q", got)
	}
	rx = m.NewReceiver()
	got = rx.Process(long[:cut])
	rx.Reset()
	got = append(got, rx.Process(reply)...)
	if len(got) != 1 || string(got[0]) != "sent after it" {
		t.Errorf("after a reset inside a long frame the receiver delivered %q; want the frame sent after it", got)
	}

	// The window. It holds the last symbol's worth of audio from before the
	// reset, and until a whole symbol has arrived since, every decision would
	// be made on a mixture of the two. No such decision may reach a decoder:
	// thirty-nine samples after a reset, none of them has been given a bit.
	//
	// This is checked on the decoders and not on what is delivered because,
	// with the sync word wanted behind 0x55, it cannot be seen in a delivered
	// frame: the one stray bit would have to be the 0 that leads the preamble
	// octet, which is what an empty decoder holds there already. Only the
	// 0xAA the decoder also takes before a sync word (see the false-sync test)
	// lets a stray 1 from before the reset complete a frame start.
	mark := make([]int16, 10*SamplesPerSymbol)
	for i := range mark {
		mark[i] = int16(amplitude * math.Sin(2*math.Pi*ToneOne*float64(i)/SampleRate))
	}
	r := newReceiver()
	r.Process(mark)
	for i := range r.phases {
		if r.phases[i].shift == 0 {
			t.Fatalf("phase %d read no 1 from ten symbols of mark tone, so this case shows nothing", i)
		}
	}
	r.Reset()
	r.Process(mark[:SamplesPerSymbol-1])
	for i := range r.phases {
		if d := r.phases[i]; d.shift != 0 || d.inFrame {
			t.Errorf("%d samples after a reset, phase %d has been given a bit decided on audio from before it (shift %#x)",
				SamplesPerSymbol-1, i, d.shift)
		}
	}
	if r.Process(mark[:1]); r.phases[r.count%SamplesPerSymbol].shift != 1 {
		t.Errorf("a whole symbol after a reset, the phase it falls on has still not been given its bit")
	}
}

// The two guards against a false sync. Forty phase decoders hunt at once and
// a sync word is only sixteen bits, so the decoder also wants an octet of
// preamble in front of it, and abandons a frame whose length field claims
// more than the waveform carries. Without the second, one false sync and a
// random length hold a decoder "in frame" for up to 65535 octets, seven
// minutes at 1200 baud, through any real frame that arrives meanwhile.
// Neither branch was executed by a test.
func TestAFalseSyncDoesNotHoldADecoder(t *testing.T) {
	payload := []byte("the frame behind the false sync")
	genuine := append([]byte{0x55, 0x55, 0x2D, 0xD4}, body(payload)...)

	// 1025 is the first length the waveform cannot carry; 0xFFFF the worst.
	for _, length := range [][]byte{{0x04, 0x01}, {0xFF, 0xFF}} {
		var d phaseDecoder
		got := feedOctets(&d, 0x55, 0x2D, 0xD4, length[0], length[1])
		if d.inFrame || len(got) != 0 {
			t.Errorf("a length field of % x left the decoder in a frame (delivered %q)", length, got)
		}
		if got := feedOctets(&d, genuine...); len(got) != 1 || !bytes.Equal(got[0], payload) {
			t.Errorf("after a false sync claiming % x octets, the real frame behind it delivered %q", length, got)
		}
	}
	// 1024 is carried, so the guard is not a guard against the maximum.
	var d phaseDecoder
	if feedOctets(&d, 0x55, 0x2D, 0xD4, 0x04, 0x00); !d.inFrame {
		t.Error("a length field of 1024, the maximum payload, was treated as a false sync")
	}

	// The sync word with no preamble in front of it is not a frame start,
	// whatever follows; behind the preamble octet it is.
	//
	// The decoder also takes 0xAA, the preamble one bit out of step, in that
	// place. That is not asserted here. No burst can put it there: the
	// preamble is 0x55 repeated and the sync word follows it on an octet
	// boundary, so the eight bits before a real sync word are always 0x55.
	// It is a leniency of the code as it stands, not something a receiver
	// has to do, and a test that required it would only be in the way of
	// taking it out.
	for _, before := range []byte{0x00, 0xFF, 0x2D, 0x54} {
		d = phaseDecoder{}
		got := feedOctets(&d, append([]byte{before, 0x2D, 0xD4}, body(payload)...)...)
		if len(got) != 0 {
			t.Errorf("a sync word preceded by %#02x, not preamble, started a frame and delivered %q", before, got)
		}
	}
	d = phaseDecoder{}
	if feedOctets(&d, 0x55, 0x2D, 0xD4); !d.inFrame {
		t.Error("a sync word preceded by the preamble octet 0x55 did not start a frame")
	}
}
