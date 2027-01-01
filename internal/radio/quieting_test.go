package radio

import (
	"bytes"
	"context"
	"math"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Carrier sense through an open squelch: a station idles on hiss, and a far
// station's carrier arrives as quieting below it. The levels here are the
// measured ones, as 100 ms peaks after the receive highpass: birch's hiss at
// -20.6 dBFS, alder's carrier heard there at -44.6 and its frames at -41, the
// radio's mute at -80; alder's hiss at -26.3, birch's frames heard there at
// -28.2, and the noise band there at -40.8 dB with the frames at -52.5
// (medians, on the normal path).
func dbfs(db float64) float64 { return math.Pow(10, db/20) }
func dbp(db float64) float64  { return math.Pow(10, db/10) }

// hissLevels is idle hiss with the spread measured on it: within about 2 dB.
func hissLevels(s *squelch, db float64, n int) {
	for i := 0; i < n; i++ {
		s.observe(dbfs(db + 1.5*math.Sin(float64(i))))
	}
}

// The case the rule exists for, the way birch heard it: the carrier and the
// frames on it far under the hiss, then the radio's mute, then the hiss. Every
// reading under the carrier is busy, the mute and the hiss are clear, and the
// floor is where the hiss left it.
func TestAQuietedCarrierReadsBusyAndTheMuteClear(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	before, _, _ := s.state()

	keyup := []struct {
		what string
		db   float64
		n    int
	}{
		{"the carrier ahead of the frames", -44.6, 5},
		{"the frames on it", -41.0, 10},
		{"the carrier after them", -44.6, 3},
	}
	for _, k := range keyup {
		for i := 0; i < k.n; i++ {
			if !s.busy(dbfs(k.db)) {
				t.Fatalf("%s, %.1f dBFS under a hiss of -20.6, reads clear: "+
					"a station would key over the far carrier", k.what, k.db)
			}
			s.observe(dbfs(k.db))
		}
	}
	for i := 0; i < 9; i++ {
		if s.busy(dbfs(-80)) {
			t.Fatalf("reading %d of the radio's mute reads busy: every reply "+
				"would wait out the mute", i)
		}
		s.observe(dbfs(-80))
	}
	if s.busy(dbfs(-20.6)) {
		t.Fatal("the hiss back after the mute reads busy")
	}
	after, _, _ := s.state()
	if d := 20 * math.Log10(after/before); math.Abs(d) > 0.5 {
		t.Errorf("the floor moved %.1f dB over one transmission; the quieting "+
			"and the mute belong to no floor", d)
	}
}

// alder heard birch's frames as loud as its own hiss, so the level cannot see
// them; the noise band can.
func TestFramesAtTheHissLevelNeedTheNoiseBand(t *testing.T) {
	s := newSquelch()
	for i := 0; i < squelchWindow; i++ {
		j := 1.5 * math.Sin(float64(i))
		s.observeBand(dbfs(-26.3+j), dbp(-40.8+j))
	}
	frame, frameBand := dbfs(-28.2), dbp(-52.5)
	if s.busy(frame) {
		t.Fatal("the level alone now sees frames at the hiss level; this test " +
			"documents that it does not, and needs revisiting")
	}
	for i := 0; i < 30; i++ {
		if !s.busyBand(frame, frameBand) {
			t.Fatalf("reading %d: frames 1.9 dB under the hiss, their noise band "+
				"11.7 dB under the hiss's, read clear; a relay that decoded the "+
				"first would key over the rest", i)
		}
		s.observeBand(frame, frameBand)
	}
	if s.busyBand(dbfs(-26.3), dbp(-40.8)) {
		t.Fatal("the hiss after the frames reads busy: the band's floor followed them down")
	}
}

// The regression the reservoir rule prevents. With the mute and the quieting
// fed to a floor taken as a low percentile, a station that hears a lot of
// traffic learns them as its floor, and then its own hiss reads busy: 20 of
// birch's requests on a clear channel held for 48 s in all, replayed from the
// recordings of 2026-09-25 to 28, and seven up to 4.4 s measured live in
// August.
func TestQuietingDoesNotDragTheFloorDown(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	for group := 0; group < 12; group++ {
		// A four-frame data group and its mute: 4.5 s of quieting, far more
		// than the tenth of the reservoir the floor percentile tolerates.
		for i := 0; i < 45; i++ {
			s.observe(dbfs(-42))
		}
		for i := 0; i < 9; i++ {
			s.observe(dbfs(-80))
		}
		for i := 0; i < 20; i++ {
			lvl := dbfs(-20.6 + 1.5*math.Sin(float64(i)))
			if s.busy(lvl) {
				floor, _, _ := s.state()
				t.Fatalf("group %d, %.1f s later: the station's own hiss reads busy "+
					"against a floor of %.1f dBFS", group, float64(i)/10, dBFS(floor))
			}
			s.observe(lvl)
		}
	}
}

// A closed squelch idles on the chain's own silence, and the busy decision is
// the old one there: nothing lies between squelchSilence and the floor.
func TestAClosedSquelchIsLeftAlone(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -80, squelchWindow) // birch's closed squelch
	for _, db := range []float64{-78, -90, -120} {
		if s.busy(dbfs(db)) {
			t.Errorf("%.0f dBFS under a closed squelch reads busy", db)
		}
	}
	if s.busy(0) {
		t.Error("digital silence under a closed squelch reads busy")
	}
	if !s.busy(dbfs(-20)) {
		t.Error("a carrier opening a closed squelch reads clear")
	}
}

// The silence line sits between the loudest reading of the capture chain's
// own silence and the quietest quieted carrier, both measured on birch: its
// keyed floor still coming out of the capture after it unkeys, at -66.6 dBFS
// at the loudest, and alder's carrier at -58.9 at the quietest.
func TestTheSilenceLineSitsBetweenTheKeyedFloorAndTheQuietestCarrier(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	if s.busy(dbfs(-66.6)) {
		t.Error("birch's keyed floor after its own keyup reads busy: every keyup " +
			"would be followed by a phantom")
	}
	if !s.busy(dbfs(-58.9)) {
		t.Error("the quietest quieted carrier measured reads clear")
	}
}

// A squelch closed mid-run is silence, not a departure: it never reads busy,
// and it is adopted as the floor in the three seconds a rebaseline takes.
func TestASquelchClosedMidRunIsAdoptedWithoutReadingBusy(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	for i := 0; i < squelchRebaseline+squelchMinSamples+5; i++ {
		if s.busy(dbfs(-80)) {
			t.Fatalf("reading %d after the squelch closed reads busy", i)
		}
		s.observe(dbfs(-80))
	}
	if floor, _, _ := s.state(); dBFS(floor) > -75 {
		t.Errorf("the floor is %.1f dBFS after five seconds of a closed squelch at -80", dBFS(floor))
	}
	if !s.busy(dbfs(-60)) {
		t.Error("a carrier 20 dB over the closed squelch reads clear")
	}
}

// A departure is the channel changing once nothing has read at the floor for
// squelchDepartureAdopt: a volume turned down is adopted, however much
// traffic and however many of the radio's mutes it is heard through, and a
// transmission — which the hiss follows when it ends — is not.
func TestADepartureIsAdoptedAfterThirtySecondsOffTheFloor(t *testing.T) {
	// The longest run with nothing at the floor in the recordings of
	// 2026-09-25 to 28 was 16.5 s, one far transmission and what followed
	// it (on a degraded-path recording; 16.0 s on the normal path); carried
	// across our own keyups it reached 29.5 s.
	if d := time.Duration(squelchDepartureAdopt) * 100 * time.Millisecond; d < 30*time.Second {
		t.Fatalf("a departure is adopted after %s, under 30 s: less than twice the "+
			"16.5 s longest run measured with our own keyups restarting it", d)
	}
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	// The volume turned down 9 dB, with the far station's traffic going on:
	// its frames heard and, as each carrier drops, the radio's mute.
	for i := 0; i < squelchDepartureAdopt-1; i++ {
		lvl := dbfs(-29.6)
		switch i % 40 {
		case 10, 11, 12, 13, 14, 15:
			lvl = dbfs(-50) // a far carrier
			if i%40 == 15 {
				s.heardTraffic()
			}
		case 16, 17, 18, 19, 20, 21, 22, 23:
			lvl = dbfs(-80) // the mute as it drops
		}
		s.observe(lvl)
	}
	if !s.busy(dbfs(-29.6)) {
		t.Fatal("a level 9 dB down was adopted before squelchDepartureAdopt")
	}
	for i := 0; i < squelchMinSamples+1; i++ {
		s.observe(dbfs(-29.6))
	}
	if s.busy(dbfs(-29.6)) {
		t.Error("a volume turned down 9 dB still reads busy after " +
			"squelchDepartureAdopt: while traffic goes on, it never would")
	}

	// A reading back at the floor starts the count again: a transmission
	// longer than any keyup, with the hiss after it, is never adopted.
	s = newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	for round := 0; round < 3; round++ {
		for i := 0; i < squelchDepartureAdopt-10; i++ {
			s.observe(dbfs(-44.6))
		}
		s.observe(dbfs(-20.6))
	}
	if !s.busy(dbfs(-44.6)) {
		t.Error("a carrier the hiss came back between was adopted as the floor")
	}

	// So does our own keyup: an exchange that never lets the hiss back, far
	// transmission, our answer, far transmission, is still an exchange.
	s = newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	for round := 0; round < 3; round++ {
		for i := 0; i < squelchDepartureAdopt-10; i++ {
			s.observe(dbfs(-44.6))
		}
		s.ownKeyupEnded()
	}
	if !s.busy(dbfs(-44.6)) {
		t.Error("an exchange of far carriers and our own keyups was adopted as the floor")
	}
}

// A receive volume turned up is followed in the three seconds of
// squelchRebaseline, counted from the threshold. Counted from 12 dB, as in
// 3ebcaca, the hiss read busy until the reservoir rolled over: replayed with
// the volume up 9 dB, a median 53.0 s per recording at birch and 51.5 s at
// alder; this way 4.8 s at both, and the same at 7 dB.
func TestAVolumeTurnedUpIsFollowed(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -20.6, squelchWindow)
	if !s.busy(dbfs(-11.6)) {
		t.Fatal("hiss 9 dB up reads clear at once: the threshold is not 6 dB")
	}
	for i := 0; i < squelchRebaseline+squelchMinSamples+1; i++ {
		s.observe(dbfs(-11.6 + 1.5*math.Sin(float64(i))))
	}
	if s.busy(dbfs(-11.6)) {
		t.Error("five seconds after the volume went up 9 dB its hiss still reads busy")
	}
}

// ...but a transmission this station hears frames in is not the channel
// changing, however loud and however long: a data group through a closed
// squelch was adopted after three seconds before, and its rest read clear.
func TestFramesHeardAreNeverAdopted(t *testing.T) {
	s := newSquelch()
	hissLevels(s, -80, squelchWindow) // a closed squelch
	for i := 0; i < 150; i++ {
		if i%10 == 9 {
			s.heardTraffic() // a frame a second
		}
		s.observe(dbfs(-20))
		if !s.busy(dbfs(-20)) {
			t.Fatalf("reading %d of a 15 s group with frames heard reads clear", i)
		}
	}
}

// A configured threshold is the whole rule, as it always was.
func TestAnOverriddenThresholdIgnoresDepartures(t *testing.T) {
	s := newSquelch()
	s.override(0.05)
	if s.busyBand(0.001, 1e-9) {
		t.Error("an overridden squelch reads a level far under its threshold as busy")
	}
}

// The meter measures the band between anyradio's receive highpass and its
// lowest carrier, and keeps the carriers out of it.
func TestTheNoiseBandSitsUnderTheCarriers(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	gain := func(hz float64) float64 {
		n := noiseBandFor(w.NewReceiver(), 48000)
		tone := make([]int16, 48000)
		for i := range tone {
			tone[i] = int16(10000 * math.Sin(2*math.Pi*hz*float64(i)/48000))
		}
		n.power(tone[:24000]) // let the filter settle
		p := n.power(tone[24000:])
		return 10 * math.Log10(p/(0.5*math.Pow(10000.0/32768, 2)))
	}
	if g := gain(705); math.Abs(g) > 1 {
		t.Errorf("705 Hz, the band's centre, passes at %.1f dB; want 0", g)
	}
	lo, _, _ := ofdm.AnyRadio.Carriers()
	lowest := ofdm.AnyRadio.TopHz() - ofdm.AnyRadio.OccupiedHz()
	if g := gain(lowest); g > -12 {
		t.Errorf("the lowest carrier (bin %d, %.0f Hz) passes at %.1f dB; want under -12", lo, lowest, g)
	}
	if g := gain(300); g > -20 {
		t.Errorf("300 Hz, under the receive highpass, passes at %.1f dB; want under -20", g)
	}
}

// Only a profile with a gap below its carriers has a band.
func TestANoiseBandOnlyWhereAProfileLeavesOne(t *testing.T) {
	for _, p := range []*ofdm.Profile{ofdm.DataPort, ofdm.DataPortWide} {
		w, err := ofdm.NewWaveformProfile("QPSK-1/2", p)
		if err != nil {
			t.Fatal(err)
		}
		if noiseBandFor(w.NewReceiver(), 48000) != nil {
			t.Errorf("%s has carriers from 375 Hz and no band under them, but got a meter", p.Name())
		}
	}
	if noiseBandFor(fsk.New().NewReceiver(), 48000) != nil {
		t.Error("the FSK receiver has no profile, but got a meter")
	}
	var n *noiseBand
	if n.power(make([]int16, 4800)) != noBand {
		t.Error("a nil meter must report noBand")
	}
}

// chunkCounter plays audio in 100 ms chunks and then silence, counting the
// chunks the capture loop has taken. The channel is unbuffered, but the count
// is bumped after the send returns, so while chunk k is being processed it is
// k or k+1: an edge is placed on its own chunk or the one before. The tests
// below keep a chunk away from every boundary for that reason.
type chunkCounter struct {
	audio []int16
	taken atomic.Int64
}

func (d *chunkCounter) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		for off := 0; ; off += 4800 {
			b := make([]int16, 4800)
			if off < len(d.audio) {
				copy(b, d.audio[off:])
			}
			select {
			case <-ctx.Done():
				return
			case ch <- b:
				d.taken.Add(1)
			}
		}
	}()
	return ch, nil
}
func (d *chunkCounter) Play([]int16) error { return nil }
func (d *chunkCounter) Close() error       { return nil }
func (d *chunkCounter) String() string     { return "chunks" }

// busyByChunk runs a radio over audio and reports the busy latch after each
// chunk, from the edges the radio publishes, to within a chunk (see
// chunkCounter).
func busyByChunk(t *testing.T, air []int16, band bool) []bool {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	dev := &chunkCounter{audio: air}
	r := New(DefaultConfig(), dev, &recordingKeyer{}, w, nil)
	if !band {
		r.band = nil
	}
	n := (len(air) + 4799) / 4800
	var mu sync.Mutex
	edges := map[int]bool{}
	r.SetBusyHandler(func(b bool) {
		// The radio reports busy while its squelch is still learning, and that
		// first edge can arrive before the capture loop has taken a chunk. Filed
		// under chunk -1 it was never read, and the whole opening busy stretch,
		// far carrier included, read clear: on Linux under Go 1.23 often
		// enough to fail the on-air recordings test, never on darwin.
		i := max(int(dev.taken.Load())-1, 0)
		mu.Lock()
		edges[i] = b
		mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for dev.taken.Load() < int64(n+2) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	_ = r.Close()
	mu.Lock()
	defer mu.Unlock()
	out, latch := make([]bool, n), false
	for i := range out {
		if b, ok := edges[i]; ok {
			latch = b
		}
		out[i] = latch
	}
	return out
}

// The whole path, from the capture loop's chunks through the noise band to
// the busy edges a client sees, on a station hearing frames as loud as its
// hiss: broadband hiss, then a far keyup — a quieted carrier 25 dB under it
// carrying two anyradio frames whose peaks sit 2 dB under the hiss's — then
// the hiss again.
func TestTheRadioHearsFramesAtTheHissLevel(t *testing.T) {
	// Hiss the way a radio's audio chain delivers it, rolled off above 3 kHz.
	// White to 24 kHz, a hundredth of its power would fall in the noise band,
	// where both measured radios put 5 to 6 dB under the whole, and the
	// frames' own skirt, 21 dB under theirs, would read like hiss there.
	rng := rand.New(rand.NewSource(1))
	const sigma = 0.03 * 32768 // about -30 dBFS of hiss
	noise := func(n int, gain float64) []float64 {
		w := 2 * math.Pi * 3000 / 48000
		alpha := math.Sin(w) / math.Sqrt2
		a0 := 1 + alpha
		b0, b1 := (1-math.Cos(w))/2/a0, (1-math.Cos(w))/a0
		a1, a2 := -2*math.Cos(w)/a0, (1-alpha)/a0
		x := make([]float64, n+4800)
		for i := range x {
			x[i] = rng.NormFloat64()
		}
		for pass := 0; pass < 2; pass++ {
			var x1, x2, y1, y2 float64
			for i, v := range x {
				y := b0*v + b1*x1 + b0*x2 - a1*y1 - a2*y2
				x2, x1, y2, y1 = x1, v, y1, y
				x[i] = y
			}
		}
		x = x[4800:] // the filters' start-up
		var p float64
		for _, v := range x {
			p += v * v
		}
		g := gain * sigma / math.Sqrt(p/float64(len(x)))
		for i := range x {
			x[i] *= g
		}
		return x
	}
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	var frames []float64
	for i := 0; i < 2; i++ {
		pcm, err := w.Modulate(bytes.Repeat([]byte{byte(i + 1)}, w.MaxPayload()))
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			frames = append(frames, make([]float64, 2400)...)
		}
		for _, s := range pcm {
			frames = append(frames, float64(s))
		}
	}
	peak := func(x []float64) float64 {
		hp, pk := ofdm.NewReceiveFilter(ofdm.AnyRadio), 0.0
		for _, v := range x {
			pk = math.Max(pk, math.Abs(hp.Step(v)))
		}
		return pk
	}
	scale := 0.8 * peak(noise(4800, 1)) / peak(frames)
	for i := range frames {
		frames[i] *= scale
	}

	const hissChunks, leadChunks, tailChunks = 30, 5, 3
	var air []float64
	air = append(air, noise(hissChunks*4800, 1)...)
	keyStart := len(air) / 4800
	keyup := noise(leadChunks*4800+len(frames)+tailChunks*4800, math.Pow(10, -25.0/20))
	for i, v := range frames {
		keyup[leadChunks*4800+i] += v
	}
	air = append(air, keyup...)
	keyEnd := (len(air)+4799)/4800 - 1 // the chunk the carrier drops in
	air = append(air, noise(20*4800, 1)...)
	pcm := make([]int16, len(air))
	for i, v := range air {
		pcm[i] = int16(math.Max(-32768, math.Min(32767, v)))
	}
	framesFrom, framesTo := keyStart+leadChunks+1, keyStart+leadChunks+len(frames)/4800-1

	got := busyByChunk(t, pcm, true)
	for i := keyStart + 1; i < keyEnd-1; i++ {
		if !got[i] {
			t.Errorf("chunk %d of the far keyup (%d to %d) reads clear", i, keyStart, keyEnd-1)
		}
	}
	for i := keyEnd + 2; i < len(got); i++ {
		if got[i] {
			t.Errorf("chunk %d, hiss after the far carrier dropped, reads busy", i)
		}
	}
	for i := squelchMinSamples + 1; i < keyStart-1; i++ {
		if got[i] {
			t.Errorf("chunk %d of idle hiss reads busy", i)
		}
	}
	// ...and it is the band that does it: without it the frames read clear,
	// which is what a station on a profile with no band is left with.
	levelOnly := busyByChunk(t, pcm, false)
	clears := 0
	for i := framesFrom + 1; i < framesTo; i++ {
		if !levelOnly[i] {
			clears++
		}
	}
	if clears == 0 {
		t.Error("the level alone read the frames busy, so this test no longer shows what the noise band is for")
	}
}

// The same on the air. carrier-sense-frames-at-hiss-level-20260928.wav is
// 4.1 s of alder's capture (idkeyup g2m-2, from 5.0 s): alder idle in its hiss,
// then birch's first keyup, its carrier from chunk 26 and its ID and CONNECT
// in chunks 30-37 at 1.1-3.4 dB under alder's hiss, the recording ending just
// before alder keyed its answer. The two ofdm-first-keyup-over-hiss recordings
// are birch's, of alder's first keyup (M5, phy/ofdm departure_test.go): the
// carrier, the radio's mute, then the hiss and the unmute thump the old rule
// already read busy.
func TestCarrierSenseOnAirRecordings(t *testing.T) {
	for _, c := range []struct {
		path             string
		chunks           int
		busyFrom, busyTo int // the far carrier: every chunk busy
		clear            []int
	}{
		// A chunk away from each boundary; see chunkCounter.
		{"../../debug/carrier-sense-frames-at-hiss-level-20260928.wav", 41, 27, 40, span(20, 24)},
		{"../../debug/ofdm-first-keyup-over-hiss-20260928.wav", 46, 23, 34, append(span(20, 20), append(span(37, 41), 44, 45)...)},
		{"../../debug/ofdm-first-keyup-over-hiss-2-20260928.wav", 46, 21, 31, append(span(34, 39), span(43, 45)...)},
	} {
		pcm, err := audio.ReadWAV(c.path)
		if err != nil {
			t.Skipf("%s: %v (recording not in this checkout; see docs/TESTING.md, Recordings)", c.path, err)
		}
		if len(pcm) != c.chunks*4800 {
			t.Fatalf("%s holds %d samples, want %d", c.path, len(pcm), c.chunks*4800)
		}
		got := busyByChunk(t, pcm, true)
		for i := c.busyFrom; i <= c.busyTo; i++ {
			if !got[i] {
				t.Errorf("%s: chunk %d, under the far carrier, reads clear", c.path, i)
			}
		}
		for _, i := range c.clear {
			if got[i] {
				t.Errorf("%s: chunk %d, hiss or the radio's mute, reads busy", c.path, i)
			}
		}
	}
}

func span(a, b int) []int {
	var s []int
	for i := a; i <= b; i++ {
		s = append(s, i)
	}
	return s
}

// scriptDev hands the capture loop exactly the chunks a test sends it; the
// channel is unbuffered, so once a send returns every chunk before it has
// been processed.
type scriptDev struct{ ch chan []int16 }

func (d *scriptDev) Capture(context.Context) (<-chan []int16, error) { return d.ch, nil }
func (d *scriptDev) Play([]int16) error                              { return nil }
func (d *scriptDev) Close() error                                    { return nil }
func (d *scriptDev) String() string                                  { return "script" }

// The radio restarts the adoption count on the first reading after its own
// keyup (see ownKeyupEnded), which is what keeps an exchange from reading as
// the channel changing.
func TestTheRadioRestartsTheAdoptionCountAfterItsKeyup(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.TXDelay, cfg.TXTail, cfg.Persistence = 0, 0, 1
	dev := &scriptDev{ch: make(chan []int16)}
	r := New(cfg, dev, &recordingKeyer{}, w, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(4))
	chunk := func(db float64) []int16 {
		c := make([]int16, 4800)
		for i := range c {
			c[i] = int16(math.Pow(10, db/20) * 32768 / 4 * rng.NormFloat64())
		}
		return c
	}
	for i := 0; i < 30; i++ {
		dev.ch <- chunk(-20) // hiss: learn the floor
	}
	// A far carrier, then the radio's mute as it drops, which reads clear and
	// still counts as nothing at the floor. Each send returns while its
	// chunk is still being processed, so the count is set with a mute in
	// flight.
	dev.ch <- chunk(-44)
	dev.ch <- make([]int16, 4800)
	dev.ch <- make([]int16, 4800)
	r.sq.mu.Lock()
	r.sq.departRun = squelchDepartureAdopt - 10 // as if heard for a while
	r.sq.mu.Unlock()
	if err := r.Send(ctx, []byte("own")); err != nil {
		t.Fatal(err)
	}
	dev.ch <- chunk(-44) // a departure, the first reading after our keyup
	dev.ch <- chunk(-44)
	r.sq.mu.Lock()
	run := r.sq.departRun
	r.sq.mu.Unlock()
	if run > 2 {
		t.Errorf("the departure count is %d after our own keyup; it should have "+
			"started again from it", run)
	}
}
