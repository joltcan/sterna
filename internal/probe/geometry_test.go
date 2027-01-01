package probe

import (
	"errors"
	"math"
	"testing"

	"github.com/joltcan/sterna/phy"
)

// byHand lays a PONG out octet by octet for n carriers and a block map of
// the given count, with every array as long as those two counts say it is.
//
// TestDecodeRejectsEveryFieldOutOfRange changes one octet of a valid payload,
// so a changed carrier or block count leaves the arrays the wrong length for
// it, and the payload is refused for its length whether or not the count was
// one a station can run. Its cases named for the pilot congruence and for
// the block clamp passed with those two checks removed. Here the length is
// right for whatever is claimed, so the claim is all there is to refuse.
func byHand(t *testing.T, n, blocks int) []byte {
	t.Helper()
	base, err := EncodePong(sample())
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte(nil), base[:fixedLen]...)
	if b[1] != flagLevels|flagBlockMap {
		t.Fatalf("the sample's flags are %#02x; this layout is for levels and a block map", b[1])
	}
	b[3] = b[2] + uint8(n-1)                        //nolint:gosec // the callers stay inside an octet
	b = append(b, make([]byte, (n+1)/2)...)         // MER, two carriers an octet, padding nibble zero
	b = append(b, make([]byte, PilotCount(n))...)   // a level per pilot
	b = append(b, uint8(blocks))                    //nolint:gosec // as above
	return append(b, make([]byte, (blocks+7)/8)...) // the map, padding bits zero
}

// The level array has one entry per pilot, and its length is derivable from
// the two geometry octets only where a pilot ends the band: (n-1) a multiple
// of the stride. A count between two such values still has a length this
// layout can be given, so nothing but the rule refuses it, and a station
// accepting one would hold a level curve for pilots the sender does not have.
func TestACarrierCountOffThePilotGridIsRefusedOnItsOwn(t *testing.T) {
	const lo = narrowLo
	accepted := 0
	for n := 2; lo+n-1 <= 255; n++ {
		b := byHand(t, n, 3)
		m, err := DecodePong(b)
		want := n >= minCarriers && n <= maxCarriers && (n-1)%pilotStride == 0
		if want != (err == nil) {
			t.Errorf("%d carriers, every array the right length for it: err = %v; a station can run it: %v", n, err, want)
			continue
		}
		if err != nil {
			if !errors.Is(err, ErrPayload) {
				t.Errorf("%d carriers refused with %v; want ErrPayload", n, err)
			}
			continue
		}
		accepted++
		if Carriers(m.CarLo, m.CarHi) != n || len(m.MERdB) != n || len(m.PilotLevelDB) != PilotCount(n) {
			t.Errorf("%d carriers decoded as %d with %d MER values and %d levels",
				n, Carriers(m.CarLo, m.CarHi), len(m.MERdB), len(m.PilotLevelDB))
		}
		checkDecoded(t, b)
	}
	// The three profiles on the air are among them, or the layout above is
	// not the one the decoder reads and every refusal was for something else.
	if accepted < 3 {
		t.Fatalf("%d carrier counts were accepted", accepted)
	}
	for _, n := range []int{36, 50, 99} {
		if _, err := DecodePong(byHand(t, n, 3)); err != nil {
			t.Errorf("%d carriers, a profile on the air, was refused: %v", n, err)
		}
	}
}

// The block count is clamped by the waveform (maxBlocks), and a map claiming
// more is a map of blocks no frame has, however many octets come with it.
func TestABlockCountPastTheClampIsRefusedOnItsOwn(t *testing.T) {
	for blocks := 0; blocks <= 255; blocks++ {
		b := byHand(t, 50, blocks)
		m, err := DecodePong(b)
		want := blocks >= 1 && blocks <= maxBlocks
		if want != (err == nil) {
			t.Errorf("a %d-block map with %d octets of bits: err = %v; the waveform has such a frame: %v",
				blocks, (blocks+7)/8, err, want)
			continue
		}
		if err == nil {
			if m.Blocks.Total != blocks || len(m.Blocks.OK) != blocks {
				t.Errorf("a %d-block map decoded as %d blocks with %d results", blocks, m.Blocks.Total, len(m.Blocks.OK))
			}
			checkDecoded(t, b)
		} else if !errors.Is(err, ErrPayload) {
			t.Errorf("a %d-block map refused with %v; want ErrPayload", blocks, err)
		}
	}
}

// What a station says on the air about a measurement is decided by the
// encoder, and it says nothing rather than something its own fields
// contradict: a refused encode is a probe that goes unanswered, where an
// accepted one would be a payload the far decoder reads as some other
// measurement, or refuses after the airtime is spent.
func TestEncodeRefusesAMeasurementItsFieldsContradict(t *testing.T) {
	for _, c := range []struct {
		name string
		bend func(m *Measurement)
	}{
		{"a carrier range at DC", func(m *Measurement) { m.CarLo = 0 }},
		{"a carrier range that ends where it starts", func(m *Measurement) { m.CarHi = m.CarLo }},
		{"a carrier count off the pilot grid", func(m *Measurement) {
			m.CarHi--
			m.MERdB = m.MERdB[:len(m.MERdB)-1]
		}},
		{"a mode not on the ladder", func(m *Measurement) { m.ModeBits = 3 }},
		{"BPSK at rate 3/4", func(m *Measurement) { m.Rate34 = true }},
		{"one MER value too few", func(m *Measurement) { m.MERdB = m.MERdB[:len(m.MERdB)-1] }},
		{"one MER value too many", func(m *Measurement) { m.MERdB = append(m.MERdB, 0) }},
		{"one pilot level too few", func(m *Measurement) { m.PilotLevelDB = m.PilotLevelDB[:len(m.PilotLevelDB)-1] }},
		{"one pilot level too many", func(m *Measurement) { m.PilotLevelDB = append(m.PilotLevelDB, 0) }},
		{"a block map with a result missing", func(m *Measurement) { m.Blocks.OK = m.Blocks.OK[:2] }},
		{"a block map with a result too many", func(m *Measurement) { m.Blocks.OK = append(m.Blocks.OK, true) }},
		{"a block count past the clamp", func(m *Measurement) {
			m.Blocks = phy.BlockStatus{Total: maxBlocks + 1, OK: make([]bool, maxBlocks+1)}
		}},
		{"a negative block count", func(m *Measurement) { m.Blocks.Total = -1 }},
	} {
		m := sample()
		c.bend(&m)
		if b, err := EncodePong(m); !errors.Is(err, ErrPayload) {
			t.Errorf("%s: EncodePong returned %d octets and %v; want ErrPayload", c.name, len(b), err)
		}
	}
	// At the clamp it is a frame the waveform has.
	m := sample()
	m.Blocks = phy.BlockStatus{Total: maxBlocks, OK: make([]bool, maxBlocks)}
	if _, err := EncodePong(m); err != nil {
		t.Errorf("a %d-block map was refused: %v", maxBlocks, err)
	}
}

// Two values the quantiser has to place rather than compute. A converter at
// or over full scale has no headroom, and says zero, not the negative number
// the logarithm gives and an unsigned octet would wrap into the safest
// reading there is. And a figure that is not a number goes out at the
// negative rail, where it reads as unusable: at zero it would read as a
// measured, unremarkable value.
func TestAClippedInputAndAnUnmeasuredFigureEncodeAtTheirRails(t *testing.T) {
	headroom := func(peak float64) float64 {
		t.Helper()
		m := sample()
		m.InputPeak = peak
		b, err := EncodePong(m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodePong(b)
		if err != nil {
			t.Fatal(err)
		}
		if got.InputPeak <= 0 {
			t.Fatalf("a peak of %v was sent as no headroom figure at all", peak)
		}
		return -20 * math.Log10(got.InputPeak)
	}
	for _, peak := range []float64{1, 1.0001, 1.5, 4, math.Inf(1)} {
		if h := headroom(peak); h != 0 {
			t.Errorf("a converter peak of %v of full scale was sent as %.1f dB of headroom; it has none", peak, h)
		}
	}
	if h := headroom(0.5); math.Abs(h-6.02) > 0.5 {
		t.Errorf("half of full scale was sent as %.2f dB of headroom", h)
	}

	m := sample()
	m.SNRdB, m.ClockPPM, m.CFOHz = math.NaN(), math.NaN(), math.NaN()
	m.PilotLevelDB[0] = math.NaN()
	b, err := EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	if b[5] != 0x80 || b[6] != 0x80 {
		t.Errorf("an SNR and a clock offset that are not numbers were sent as %#02x and %#02x; want the negative rail, 0x80", b[5], b[6])
	}
	if b[7] != 0 || b[8] != 0 {
		t.Errorf("a carrier offset that is not a number was sent as %#02x%02x; the field has no rail and says 0", b[7], b[8])
	}
	if lvl := b[fixedLen+(len(m.MERdB)+1)/2]; lvl != 0x80 {
		t.Errorf("a pilot level that is not a number was sent as %#02x; want 0x80", lvl)
	}
	if got, err := DecodePong(b); err != nil || got.SNRdB != -128*snrStepDB {
		t.Errorf("the far end reads SNR %v, err %v; want the lowest figure the field has", got.SNRdB, err)
	}
}
