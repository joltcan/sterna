package probe

import (
	"errors"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/phy"
)

// narrow is the 50-carrier geometry the tree's default data-port profile runs:
// bins 8..57, 8 pilots. Every size in the design's table is derived from it.
const (
	narrowLo = 8
	narrowHi = 57
)

// sample builds a plausible measurement of a healthy narrow-profile frame.
func sample() Measurement {
	n := Carriers(narrowLo, narrowHi)
	m := Measurement{
		CarLo: narrowLo, CarHi: narrowHi,
		ModeBits:    1, // BPSK-1/2: every probe is measured at the pinned rung
		SNRdB:       21.5,
		ClockPPM:    -1.25,
		CFOHz:       -37,
		Turnaround:  2 * time.Second,
		ChannelWait: 600 * time.Millisecond,
		Cooldown:    60 * time.Second,
		MERdB:       make([]float64, n),
		Blocks:      phy.BlockStatus{Total: 3, OK: []bool{true, true, false}},
	}
	for i := range m.MERdB {
		m.MERdB[i] = 22
	}
	m.PilotLevelDB = make([]float64, PilotCount(n))
	for i := range m.PilotLevelDB {
		m.PilotLevelDB[i] = float64(i) * 0.5
	}
	return m
}

// The pilot count is what makes the level array's length derivable from the
// two geometry octets, so it has to agree with the profiles that are actually
// on the air. The design's own size table is computed from these three.
func TestPilotCountMatchesTheProfilesOnTheAir(t *testing.T) {
	for _, c := range []struct{ nCar, pilots int }{
		{50, 8},  // dataport
		{36, 6},  // anyradio
		{99, 15}, // dataport-wide
	} {
		if got := PilotCount(c.nCar); got != c.pilots {
			t.Errorf("%d carriers: %d pilots, want %d", c.nCar, got, c.pilots)
		}
	}
}

func TestPongRoundTrips(t *testing.T) {
	want := sample()
	raw, err := EncodePong(want)
	if err != nil {
		t.Fatalf("EncodePong: %v", err)
	}
	got, err := DecodePong(raw)
	if err != nil {
		t.Fatalf("DecodePong: %v", err)
	}
	if got.CarLo != want.CarLo || got.CarHi != want.CarHi {
		t.Errorf("geometry %d..%d, want %d..%d", got.CarLo, got.CarHi, want.CarLo, want.CarHi)
	}
	if got.ModeName() != "BPSK-1/2" {
		t.Errorf("mode %q, want BPSK-1/2", got.ModeName())
	}
	if got.SNRdB != want.SNRdB {
		t.Errorf("SNR %.2f, want %.2f", got.SNRdB, want.SNRdB)
	}
	if got.ClockPPM != want.ClockPPM {
		t.Errorf("clock %.2f ppm, want %.2f", got.ClockPPM, want.ClockPPM)
	}
	if got.CFOHz != want.CFOHz {
		t.Errorf("CFO %.0f Hz, want %.0f", got.CFOHz, want.CFOHz)
	}
	if got.Turnaround != want.Turnaround || got.ChannelWait != want.ChannelWait {
		t.Errorf("turnaround %s / wait %s, want %s / %s",
			got.Turnaround, got.ChannelWait, want.Turnaround, want.ChannelWait)
	}
	if got.Cooldown != want.Cooldown {
		t.Errorf("cooldown %s, want %s", got.Cooldown, want.Cooldown)
	}
	if len(got.MERdB) != len(want.MERdB) {
		t.Fatalf("%d MER values, want %d", len(got.MERdB), len(want.MERdB))
	}
	for i := range got.MERdB {
		if got.MERdB[i] != want.MERdB[i] {
			t.Fatalf("MER[%d] = %.1f, want %.1f", i, got.MERdB[i], want.MERdB[i])
		}
	}
	for i := range want.PilotLevelDB {
		if got.PilotLevelDB[i] != want.PilotLevelDB[i] {
			t.Fatalf("level[%d] = %.1f, want %.1f", i, got.PilotLevelDB[i], want.PilotLevelDB[i])
		}
	}
	if got.Blocks.Total != 3 || got.Blocks.OK[2] {
		t.Errorf("block map %+v, want 3 blocks with the last one failed", got.Blocks)
	}
}

// The PING is the same encoder in its second role: a repeat probe carries the
// caller's measurement of the previous answer, which is how the third leg of a
// three-way exchange collapses into the second frame.
func TestPingRoundTripsWithAndWithoutAMeasurement(t *testing.T) {
	bare, err := EncodePing(Ping{FullArray: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(bare) != 2 {
		t.Fatalf("a PING with no measurement is %d octets, want 2", len(bare))
	}
	got, err := DecodePing(bare)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FullArray || got.M != nil {
		t.Fatalf("decoded %+v, want the array bit set and no measurement", got)
	}

	m := sample()
	withM, err := EncodePing(Ping{FullArray: true, M: &m})
	if err != nil {
		t.Fatal(err)
	}
	got, err = DecodePing(withM)
	if err != nil {
		t.Fatal(err)
	}
	if got.M == nil {
		t.Fatal("the measurement did not survive the round trip")
	}
	if got.M.SNRdB != m.SNRdB || got.M.CarHi != m.CarHi {
		t.Fatalf("measurement came back as %+v", *got.M)
	}
}

// The payload size the design's table predicts, so a change in the encoding
// shows up as a change in the airtime it was costed at. Twelve fixed octets,
// 25 of MER, 8 of level, and a 3-block map with its count.
func TestNarrowPayloadIsTheSizeItWasCostedAt(t *testing.T) {
	raw, err := EncodePong(sample())
	if err != nil {
		t.Fatal(err)
	}
	if want := 12 + 25 + 8 + 2; len(raw) != want {
		t.Fatalf("a narrow PONG payload is %d octets, want %d", len(raw), want)
	}
}

// Every field, one mutation each. This is the whole security argument of the
// package: the payload arrives from an unauthenticated stranger, and a decoder
// that repairs what it cannot trust is how a wrong measurement gets reported as
// a real one.
func TestDecodeRejectsEveryFieldOutOfRange(t *testing.T) {
	base, err := EncodePong(sample())
	if err != nil {
		t.Fatal(err)
	}
	oddGeom := sample()
	// 43 carriers: odd, so the MER array ends on a padding nibble, and it
	// satisfies the pilot congruence, so it is a geometry a station could run.
	oddGeom.CarHi = oddGeom.CarLo + 42
	oddGeom.MERdB = make([]float64, 43)
	oddGeom.PilotLevelDB = nil
	oddGeom.Blocks = phy.BlockStatus{}

	cases := []struct {
		name  string
		mutin func([]byte) []byte
	}{
		{"version", func(b []byte) []byte { b[0] = 2; return b }},
		{"the Stage C stale bit, reserved here", func(b []byte) []byte { b[1] |= 1 << 4; return b }},
		{"an undefined flag bit", func(b []byte) []byte { b[1] |= 1 << 7; return b }},
		{"carLo at DC", func(b []byte) []byte { b[2] = 0; return b }},
		{"carHi below carLo", func(b []byte) []byte { b[3] = b[2] - 1; return b }},
		{"carHi equal to carLo", func(b []byte) []byte { b[3] = b[2]; return b }},
		{"too few carriers to shape", func(b []byte) []byte { b[3] = b[2] + 6; return b }},
		{"a carrier count that breaks the pilot congruence",
			func(b []byte) []byte { b[3] = b[2] + 48; return b }},
		{"a mode not on the ladder", func(b []byte) []byte { b[4] = 3; return b }},
		{"BPSK at rate 3/4", func(b []byte) []byte { b[4] = 0x11; return b }},
		{"reserved bits in the mode octet", func(b []byte) []byte { b[4] |= 0x20; return b }},
		{"a carrier offset outside the sample band", func(b []byte) []byte {
			b[7], b[8] = 0x75, 0x30 // 30000 Hz, past Nyquist at 48 kHz
			return b
		}},
		{"a block count of zero", func(b []byte) []byte { b[12+25+8] = 0; return b }},
		{"a block count past the waveform's own clamp",
			func(b []byte) []byte { b[12+25+8] = 41; return b }},
		{"padding bits set past the block count", func(b []byte) []byte {
			b[12+25+8+1] |= 0xF8 // three blocks, so bits 3..7 are padding
			return b
		}},
		{"a level array that is flagged and short", func(b []byte) []byte {
			return b[:12+25+4]
		}},
		{"an octet left over", func(b []byte) []byte { return append(b, 0) }},
		{"an empty payload", func([]byte) []byte { return nil }},
	}
	for _, c := range cases {
		b := append([]byte(nil), base...)
		if _, err := DecodePong(c.mutin(b)); err == nil {
			t.Errorf("%s was accepted; it must fail closed", c.name)
		}
	}

	// The padding nibble after an odd carrier count is a field the decoder does
	// not read, which makes it a place to hide octets unless it is checked.
	odd, err := EncodePong(oddGeom)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePong(odd); err != nil {
		t.Fatalf("an odd carrier count must encode and decode: %v", err)
	}
	odd[len(odd)-1] |= 0xF0
	if _, err := DecodePong(odd); err == nil {
		t.Error("a non-zero padding nibble was accepted")
	}
}

// Truncation at every length. A decoder that reads one octet past the buffer
// on some particular prefix is the classic way this goes wrong, and it is not
// found by testing the happy path and one short case.
func TestDecodeRejectsEveryTruncation(t *testing.T) {
	full, err := EncodePong(sample())
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(full); n++ {
		if _, err := DecodePong(full[:n]); err == nil {
			t.Errorf("a %d-octet prefix of a %d-octet payload was accepted", n, len(full))
		}
	}
	pingFull, err := EncodePing(Ping{FullArray: true, M: ptr(sample())})
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(pingFull); n++ {
		if _, err := DecodePing(pingFull[:n]); err == nil {
			t.Errorf("a %d-octet PING prefix was accepted", n)
		}
	}
}

// Arbitrary octets must never panic and must never produce a measurement whose
// own fields disagree — a carLo above carHi, or an array length inconsistent
// with the geometry that describes it. Anything accepted must re-encode to
// exactly the same octets, which is what proves the decoder invented nothing.
//
// Run longer with:
//
//	go test ./internal/probe/ -run=Fuzz -fuzz=FuzzDecodePong -fuzztime=2m
func TestDecodeSurvivesArbitraryOctets(t *testing.T) {
	valid, err := EncodePong(sample())
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1)) //nolint:gosec // a corpus, not a secret
	for i := 0; i < 20000; i++ {
		b := append([]byte(nil), valid...)
		// Half the corpus is a mutated valid payload, which reaches deep into
		// the decoder; half is noise, which reaches the early guards.
		if i%2 == 0 {
			for k := 0; k < 1+rng.Intn(4); k++ {
				b[rng.Intn(len(b))] = byte(rng.Intn(256))
			}
			b = b[:rng.Intn(len(b)+1)]
		} else {
			b = make([]byte, rng.Intn(80))
			rng.Read(b)
		}
		checkDecoded(t, b)
	}
}

func FuzzDecodePong(f *testing.F) {
	valid, err := EncodePong(sample())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add(valid[:fixedLen])
	f.Add([]byte{})
	f.Add([]byte{Version, 0xFF})
	f.Fuzz(func(t *testing.T, data []byte) { checkDecoded(t, data) })
}

// checkDecoded holds the invariants every accepted payload must satisfy.
func checkDecoded(t *testing.T, b []byte) {
	t.Helper()
	m, err := DecodePong(b)
	if err != nil {
		return // refusing is the correct outcome for anything malformed
	}
	if m.CarLo >= m.CarHi {
		t.Fatalf("accepted a payload with carLo %d and carHi %d", m.CarLo, m.CarHi)
	}
	n := Carriers(m.CarLo, m.CarHi)
	if len(m.MERdB) != n {
		t.Fatalf("accepted %d MER values for %d carriers", len(m.MERdB), n)
	}
	if m.PilotLevelDB != nil && len(m.PilotLevelDB) != PilotCount(n) {
		t.Fatalf("accepted %d level values for %d pilots", len(m.PilotLevelDB), PilotCount(n))
	}
	if m.Blocks.Total != len(m.Blocks.OK) {
		t.Fatalf("accepted a %d-block map with %d results", m.Blocks.Total, len(m.Blocks.OK))
	}
	for i, v := range m.MERdB {
		if v < merFloorDB || v > MERCeilingDB {
			t.Fatalf("accepted MER[%d] = %.1f dB", i, v)
		}
	}
	again, err := EncodePong(m)
	if err != nil {
		t.Fatalf("a payload that decoded could not be re-encoded: %v", err)
	}
	if len(again) != len(b) {
		t.Fatalf("re-encoding changed the length: %d then %d", len(b), len(again))
	}
	for i := range again {
		if again[i] != b[i] {
			t.Fatalf("re-encoding changed octet %d: 0x%02x then 0x%02x", i, b[i], again[i])
		}
	}
}

// The 4-bit MER field saturates at +22 dB, four decibels under the clean
// BPSK-1/2 floor of 26.0 dB. That is what keeps a probe measurement from ever
// tripping the analyser's compression guard, which excludes a frame sitting
// within 2 dB of its own clip floor: the wire cannot express a value that
// close, so a healthy probe is analysed rather than silently discarded.
func TestSaturatedMERStaysClearOfTheCompressionGuard(t *testing.T) {
	if MERCeilingDB != 22 {
		t.Fatalf("the MER ceiling is %.1f dB; the design's table says 22", MERCeilingDB)
	}
	m := sample()
	for i := range m.MERdB {
		m.MERdB[i] = 40 // far above anything the field can carry
	}
	raw, err := EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodePong(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range got.MERdB {
		if v != MERCeilingDB {
			t.Fatalf("MER[%d] came back as %.1f dB, want the %.1f dB rail", i, v, MERCeilingDB)
		}
	}
	rep, ok := Analyse(got, time.Now(), catalogue())
	if !ok {
		t.Fatal("a saturated measurement produced no report at all")
	}
	if rep.Window != 1 {
		t.Fatalf("the measurement was excluded by a validity gate: window %d, excluded %d",
			rep.Window, rep.Excluded)
	}
	if rep.Verdict != path.VerdictNone {
		t.Fatalf("a flat, healthy shape produced verdict %s", rep.Verdict.Token())
	}
}

// The whole point of the exchange: a shape that is loud at the bottom and does
// not decode there must come back as GROUP DELAY, through the wire encoding
// rather than around it.
func TestALoudUnusableLowEndSurvivesTheWire(t *testing.T) {
	m := sample()
	for i := range m.MERdB {
		m.MERdB[i] = 22
	}
	for i := 0; i < 14; i++ {
		m.MERdB[i] = -2 // measured on the air, 2026-08-08
	}
	// Level rising towards the bottom of the band: the signature that makes any
	// level-only instrument point the wrong way.
	for i := range m.PilotLevelDB {
		m.PilotLevelDB[i] = 9 - float64(i)*1.5
	}
	raw, err := EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodePong(raw)
	if err != nil {
		t.Fatal(err)
	}
	rep, ok := Analyse(got, time.Now(), catalogue())
	if !ok {
		t.Fatal("no report")
	}
	if rep.Verdict != path.VerdictGroupDelay {
		t.Fatalf("verdict %s; the bottom carriers arrived hot and unusable, which is "+
			"group delay and not roll-off", rep.Verdict.Token())
	}
}

// Without a level array there is no discriminator between the two edge
// verdicts, and a flat curve invented to fill the gap would answer GROUP DELAY
// to every question. Refusing to analyse is the honest outcome.
func TestAMeasurementWithNoLevelArrayIsNotAnalysed(t *testing.T) {
	m := sample()
	m.PilotLevelDB = nil
	raw, err := EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodePong(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.PilotLevelDB != nil {
		t.Fatal("a level array appeared from nowhere")
	}
	if _, ok := Analyse(got, time.Now(), catalogue()); ok {
		t.Error("a measurement with no level curve was analysed anyway")
	}
}

// A sounding that cannot be stated honestly is not stated at all: nothing
// unvalidated, and nothing without the one absolute number in the payload.
func TestMeasureRefusesWhatItCannotStateHonestly(t *testing.T) {
	good := soundingFor(narrowLo, narrowHi, 22, 0)
	if _, ok := Measure(good); !ok {
		t.Fatal("a complete sounding was refused")
	}
	acquired := good
	acquired.Stage = phy.StageAcquired
	if _, ok := Measure(acquired); ok {
		t.Error("an unvalidated sounding was turned into a measurement")
	}
	noSNR := good
	noSNR.SNRValid = false
	if _, ok := Measure(noSNR); ok {
		t.Error("a sounding with no SNR was turned into a measurement")
	}
	badGeom := good
	badGeom.CarHi = badGeom.CarLo + 44 // breaks the pilot congruence
	if _, ok := Measure(badGeom); ok {
		t.Error("a geometry the encoding cannot address was accepted")
	}
}

// A dead carrier reads as an infinity in the raw channel estimate. It must not
// reach the wire as one, and it must not take the whole payload with it.
func TestMeasureSurvivesDeadCarriers(t *testing.T) {
	snd := soundingFor(narrowLo, narrowHi, 22, 0)
	snd.LevelDB[0] = math.Inf(-1)
	snd.LevelDB[7] = math.NaN()
	snd.MERdB[1] = math.NaN()
	m, ok := Measure(snd)
	if !ok {
		t.Fatal("a sounding with a dead bin was refused")
	}
	raw, err := EncodePong(m)
	if err != nil {
		t.Fatalf("a sounding with a dead bin would not encode: %v", err)
	}
	if _, err := DecodePong(raw); err != nil {
		t.Fatalf("it encoded to something undecodable: %v", err)
	}
}

func catalogue() []path.Profile {
	return []path.Profile{
		{Name: "dataport", CarLo: 8, CarHi: 57, Carriers: 50, DataCells: 42},
		{Name: "anyradio", CarLo: 22, CarHi: 57, Carriers: 36, DataCells: 30},
	}
}

// soundingFor builds a flat sounding at the given MER and level.
func soundingFor(carLo, carHi int, mer, lvl float64) phy.Sounding {
	n := carHi - carLo + 1
	s := phy.Sounding{
		At: time.Now(), Stage: phy.StagePayload,
		ProfName: "dataport", CarLo: carLo, CarHi: carHi,
		ModeName: "BPSK-1/2", ModeBits: 1,
		Pilot:   make([]bool, n),
		LevelDB: make([]float64, n),
		MERdB:   make([]float64, n),
		SNRdB:   21.5, SNRValid: true,
	}
	for i := 0; i < n; i++ {
		s.Pilot[i] = IsPilot(i)
		s.LevelDB[i] = lvl
		s.MERdB[i] = mer
	}
	return s
}

func ptr(m Measurement) *Measurement { return &m }

// The two error kinds are distinguishable because a caller's correct response
// differs: a version it does not speak is not the same as a payload that does
// not parse.
func TestErrorsAreDistinguishable(t *testing.T) {
	if _, err := DecodePong([]byte{9, 0, 8, 57, 1, 0, 0, 0, 0, 0, 0, 0}); !errors.Is(err, ErrVersion) {
		t.Errorf("a bad version reported %v, want ErrVersion", err)
	}
	if _, err := DecodePong([]byte{Version, 0}); !errors.Is(err, ErrPayload) {
		t.Errorf("a short payload reported %v, want ErrPayload", err)
	}
}

// The answer has to fit the waveform that will carry it, and on the default
// profile at its lowest ceiling (-mode BPSK-1/2) it does not: anyradio's frame
// limit is 64 octets there (2 blocks of 32; 448 at the shipped QAM16-3/4) and
// a full 36-carrier PONG between two six-character callsigns is 65, or 66 with
// the headroom octet. Shedding is what stands between those one or two octets
// and losing the whole measurement.
//
// Two properties, and both matter more than the sizes: every shed step is
// strictly smaller and still decodes, and the fields go in the design's order
// — the block map first because it is a cross-check, the pilot levels second
// because they are the discriminator, and the scalars and the MER array never.
func TestSheddingDropsTheCrossCheckBeforeTheDiscriminator(t *testing.T) {
	m := sample()
	prev, err := EncodePong(m)
	if err != nil {
		t.Fatalf("EncodePong: %v", err)
	}
	steps := 0
	for {
		next, ok := Shed(m)
		if !ok {
			break
		}
		steps++
		switch steps {
		case 1:
			if next.Blocks.Total != 0 {
				t.Fatal("the first thing shed was not the block map")
			}
			if next.PilotLevelDB == nil {
				t.Fatal("the levels went before the block map: that loses the " +
					"roll-off/group-delay discriminator to save a cross-check")
			}
		case 2:
			if next.PilotLevelDB != nil {
				t.Fatal("the second thing shed was not the pilot levels")
			}
		default:
			t.Fatalf("shedding produced a %dth step; there are two optional fields", steps)
		}
		raw, err := EncodePong(next)
		if err != nil {
			t.Fatalf("step %d does not encode: %v", steps, err)
		}
		if len(raw) >= len(prev) {
			t.Fatalf("step %d is %d octets against %d before it; shedding must shrink",
				steps, len(raw), len(prev))
		}
		got, err := DecodePong(raw)
		if err != nil {
			t.Fatalf("step %d does not decode: %v", steps, err)
		}
		// The measurement itself survives every step. A frame that fits and
		// says nothing is not an answer.
		if got.SNRdB != m.SNRdB || len(got.MERdB) != Carriers(m.CarLo, m.CarHi) ||
			got.ModeName() != m.ModeName() {
			t.Fatalf("step %d lost the measurement: SNR %.1f, %d MER values, mode %q",
				steps, got.SNRdB, len(got.MERdB), got.ModeName())
		}
		prev, m = raw, next
	}
	if steps != 2 {
		t.Fatalf("shedding stopped after %d steps, want both optional fields", steps)
	}
	// And the last one is the floor: the scalars and the shape are not optional.
	if _, ok := Shed(m); ok {
		t.Fatal("shedding went past the measurement itself")
	}
	// Without levels there is no discriminator, and Sounding says so rather
	// than inventing a flat curve that would answer GROUP DELAY to everything.
	if _, ok := m.Sounding(time.Now()); ok {
		t.Fatal("a measurement with no level array rebuilt a sounding anyway")
	}
}

// Headroom is the one figure in a PONG that is absolute and about the
// measuring station itself rather than about the path. It is here because
// everything else is relative to the frame's own median, and that
// normalisation is what let an overloaded receiver report GROUP DELAY on
// 2026-09-03 with nobody able to tell from the payload.
func TestHeadroomRoundTripsAndStaysOptional(t *testing.T) {
	for _, dB := range []float64{0, 6.5, 16, 40, 200} {
		m := sample()
		m.InputPeak = math.Pow(10, -dB/20)
		raw, err := EncodePong(m)
		if err != nil {
			t.Fatalf("%.1f dB: EncodePong: %v", dB, err)
		}
		got, err := DecodePong(raw)
		if err != nil {
			t.Fatalf("%.1f dB: DecodePong: %v", dB, err)
		}
		// 0.5 dB steps, saturating at 127.5 dB below full scale.
		want := math.Min(dB, 127.5)
		gotDB := -20 * math.Log10(got.InputPeak)
		if math.Abs(gotDB-want) > lvlStepDB/2+1e-9 {
			t.Errorf("%.1f dB in, %.1f dB out (want %.1f within half a step)", dB, gotDB, want)
		}
	}

	// Not stated is not the same as full scale, and must survive as "unknown"
	// so the headroom guard downstream stays silent rather than reading zero
	// as a catastrophic level.
	m := sample()
	m.InputPeak = 0
	raw, err := EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodePong(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.InputPeak != 0 {
		t.Errorf("an unstated headroom decoded as %v; silence must stay silence", got.InputPeak)
	}

	// A payload from a build that predates the field: the flag is clear, the
	// octet is absent, and it must decode cleanly rather than be refused.
	if len(raw) == 0 || raw[1]&flagHeadroom != 0 {
		t.Fatalf("the no-headroom encoding still set the flag: %08b", raw[1])
	}
}

// The whole point of carrying it: a caller analysing a PONG from an
// overloaded station is told the verdict is not to be trusted, exactly as if
// it had measured the overload itself.
func TestAnOverloadedPeersVerdictArrivesDowngraded(t *testing.T) {
	m := sample()
	m.InputPeak = math.Pow(10, -6.5/20) // the faulty station's own figure
	rep, ok := Analyse(m, time.Now(), nil)
	if !ok {
		t.Fatal("Analyse refused a well-formed measurement")
	}
	if rep.InputPeak == 0 {
		t.Fatal("the peer's headroom did not reach the report; the guard cannot fire")
	}
	if h := rep.HeadroomDB(); math.Abs(h-6.5) > 0.5 {
		t.Errorf("headroom %.1f dB, want ~6.5", h)
	}
}
