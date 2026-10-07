package radio

import (
	"context"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

func dbfsOf(x float64) float64 { return 20 * math.Log10(x) }

// hissChunk is 100 ms of open-squelch hiss at birch's measured level, -28 dBFS
// RMS, whose peaks land near -19 dBFS as they do on that capture.
func hissChunk(rng *rand.Rand) []int16 {
	s := make([]int16, 4800)
	sigma := 32768 * math.Pow(10, -28.0/20)
	for i := range s {
		s[i] = int16(math.Round(rng.NormFloat64() * sigma))
	}
	return s
}

// withPop adds a switching pop at sample at, shaped as captured on birch's
// Digirig on 2026-09-28 at a turnover from transmit to receive: two samples at
// the negative rail, then a positive DC step of about +9000 that decays by
// some 10 dB every 20 ms.
func withPop(s []int16, at int) []int16 {
	out := append([]int16(nil), s...)
	out[at], out[at+1] = -32768, -32738
	for i := at + 2; i < len(out); i++ {
		v := float64(out[i]) + 9000*math.Exp(-float64(i-at-2)/(0.017*48000))
		out[i] = int16(math.Max(-32768, math.Min(32767, math.Round(v))))
	}
	return out
}

// samplePeak is what Level reports for the same chunk: the loudest sample
// after the same receive filter.
func samplePeak(chunk []int16) float64 {
	f := ofdm.NewReceiveFilter(ofdm.AnyRadio)
	pk := 0.0
	for _, s := range chunk {
		pk = math.Max(pk, math.Abs(f.Step(float64(s))))
	}
	return pk / 32768
}

func anyRadioMeter(t *testing.T) *peakMeter {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	m := newPeakMeter(w.NewReceiver())
	if m == nil {
		t.Fatal("no peak meter for an OFDM receiver")
	}
	return m
}

// The pop that sent a station to its gain control. On birch every tick in
// which a transmission ended read 0 dBFS, decoded or not, and a deaf-receiver
// warning drawn from that told it to reduce receive gain while the signal it
// could not hear sat near -50 dBFS. The pop is two samples; the hold must
// read the hiss around it.
func TestThePeakHoldIgnoresASwitchingPop(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	hiss := hissChunk(rng)
	popped := withPop(hiss, 2400)

	if pk := dbfsOf(samplePeak(popped)); pk < -1 {
		t.Fatalf("the modelled pop peaks at %.1f dBFS; it was captured at full scale, "+
			"so the test proves nothing", pk)
	}
	plain := dbfsOf(anyRadioMeter(t).held(hiss))
	got := dbfsOf(anyRadioMeter(t).held(popped))
	if got > -14.5 {
		t.Errorf("held %.1f dBFS through a two-sample pop into hiss that peaks at %.1f "+
			"dBFS: under the waveform's crest factor, which is 'reduce receive gain'",
			got, plain)
	}
	if math.Abs(got-plain) > 1 {
		t.Errorf("held %.1f dBFS with the pop and %.1f dBFS without: the pop moved the "+
			"hold by more than the hiss's own spread", got, plain)
	}
}

// A signal that is really too hot clips on every cycle, not once, and the
// hold must say so exactly as loudly as before: the crest guard's calibration
// rests on the sample peak of a real signal.
func TestThePeakHoldStillSeesClipping(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	s := make([]int16, 4800)
	sigma := 32768 * math.Pow(10, -6.0/20)
	for i := range s {
		s[i] = int16(math.Max(-32768, math.Min(32767, math.Round(rng.NormFloat64()*sigma))))
	}
	if got, want := anyRadioMeter(t).held(s), samplePeak(s); got != want {
		t.Errorf("held %.2f dBFS of a clipping signal whose sample peak is %.2f dBFS",
			dbfsOf(got), dbfsOf(want))
	}
}

// For a chunk of signal or channel the held and sample peaks are one number,
// not merely close: the crest guard was calibrated on sample peaks, and a
// meter that shaved a decibel off every real signal would move it.
func TestThePeakHoldIsTheSamplePeakOfARealChunk(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	m := anyRadioMeter(t)
	f := ofdm.NewReceiveFilter(ofdm.AnyRadio)
	for i := 0; i < 50; i++ {
		c := hissChunk(rng)
		pk := 0.0
		for _, s := range c {
			pk = math.Max(pk, math.Abs(f.Step(float64(s))))
		}
		if got := m.held(c); got != pk/32768 {
			t.Fatalf("chunk %d: held %.3f dBFS, sample peak %.3f dBFS", i, dbfsOf(got), dbfsOf(pk/32768))
		}
	}
}

// closingDevice delivers its chunks and then ends the capture, so the loop
// that measured them is finished when the radio's frames channel closes.
type closingDevice struct{ chunks [][]int16 }

func (d closingDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		for _, c := range d.chunks {
			select {
			case <-ctx.Done():
				return
			case ch <- c:
			}
		}
	}()
	return ch, nil
}
func (closingDevice) Play([]int16) error { return nil }
func (closingDevice) Close() error       { return nil }
func (closingDevice) String() string     { return "closing" }

// Through a running radio: the status line's peak, which every level verdict
// reads, holds the hiss; carrier sense's level still hears the pop, because a
// click that reads busy costs a chunk of waiting and carrier sense errs busy.
func TestARadioHoldsTheHissNotThePop(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	hiss := hissChunk(rng)
	popped := withPop(hissChunk(rng), 2400)
	w, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r := New(DefaultConfig(), closingDevice{chunks: [][]int16{hiss, popped}}, &recordingKeyer{}, w, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for range r.Frames() {
	}
	if got := dbfsOf(r.PeakLevel()); got > -14.5 {
		t.Errorf("the peak hold read %.1f dBFS over hiss and one pop; the hiss peaks at "+
			"%.1f dBFS", got, dbfsOf(samplePeak(hiss)))
	}
	if lvl := dbfsOf(r.Level()); lvl < -1 {
		t.Errorf("carrier sense's level read %.1f dBFS on the chunk with the pop; it is "+
			"the sample peak and should have heard it", lvl)
	}
}

func profileMeter(t *testing.T, p *ofdm.Profile) *peakMeter {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QPSK-1/2", p)
	if err != nil {
		t.Fatal(err)
	}
	m := newPeakMeter(w.NewReceiver())
	if m == nil {
		t.Fatal("no peak meter for an OFDM receiver")
	}
	return m
}

// The same pop through every profile's meter. dataport and dataport-wide have
// no receive filter at all, so before the meter had a highpass of its own the
// pop's DC step reached it whole: tens of milliseconds near full scale, which
// no click test can call a click.
func TestThePeakHoldIgnoresASwitchingPopOnEveryProfile(t *testing.T) {
	for _, p := range []*ofdm.Profile{ofdm.AnyRadio, ofdm.DataPort, ofdm.DataPortWide} {
		rng := rand.New(rand.NewSource(1))
		hiss := hissChunk(rng)
		popped := withPop(hiss, 2400)
		plain := dbfsOf(profileMeter(t, p).held(hiss))
		got := dbfsOf(profileMeter(t, p).held(popped))
		if got > -14.5 || math.Abs(got-plain) > 1 {
			t.Errorf("%s: held %.1f dBFS through a pop into hiss it holds at %.1f dBFS",
				p.Name(), got, plain)
		}
	}
}

// heldTicks feeds a recording through a fresh meter and returns, per
// five-second status tick, the held peak and the sample peak through the same
// filter, in dBFS.
func heldTicks(t *testing.T, p *ofdm.Profile, pcm []int16) (held, sample []float64) {
	m, ref := profileMeter(t, p), profileMeter(t, p)
	var h, s float64
	for off, c := 0, 0; off+4800 <= len(pcm); off, c = off+4800, c+1 {
		chunk := pcm[off : off+4800]
		h = math.Max(h, m.held(chunk))
		for _, v := range chunk {
			s = math.Max(s, math.Abs(ref.filter.Step(float64(v)))/32768)
		}
		if (c+1)%50 == 0 {
			held, sample = append(held, dbfsOf(h)), append(sample, dbfsOf(s))
			h, s = 0, 0
		}
	}
	return held, sample
}

// On air 2026-10-07 birch on dataport heard alder key six frames over hiss
// peaking at -18 dBFS. Each keyup brings a -8.6 dBFS thump as the carrier
// arrives and a two-sample pop at the rail as the receive mute ends; through
// no filter the hold read -8 dBFS on six ticks, and the deaf-receiver warning
// told the operator to reduce receive gain.
func TestADataportStationHoldsTheHissNotTheKeyupTransients(t *testing.T) {
	const fixture = "../../debug/ofdm-dataport-hears-keyup-transients-20261007.wav"
	pcm, err := audio.ReadWAV(fixture)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", fixture, err)
	}
	held, _ := heldTicks(t, ofdm.DataPort, pcm)
	for i, h := range held {
		if h > -15 {
			t.Errorf("tick %d (%d-%d s): held %.1f dBFS over hiss that peaks at -18", i, 5*i, 5*i+5, h)
		}
	}
}

// And a real dataport signal still holds its sample peak: in the August
// session recordings, every status tick with anything over -30 dBFS.
func TestADataportSignalStillHoldsItsSamplePeak(t *testing.T) {
	for _, f := range []string{
		"ofdm-macbook-1000ppm-session.wav",
		"ofdm-longframe-undecodable-session.wav",
		"ofdm-ack-undecodable-session-20260807.wav",
		"ofdm-ack-session-20260807-macbook-side.wav",
	} {
		pcm, err := audio.ReadWAV("../../debug/" + f)
		if err != nil {
			t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", f, err)
		}
		held, sample := heldTicks(t, ofdm.DataPort, pcm)
		for i := range held {
			if sample[i] > -30 && sample[i]-held[i] > 0.5 {
				t.Errorf("%s tick %d: held %.1f dBFS of a signal whose sample peak is %.1f", f, i, held[i], sample[i])
			}
		}
	}
}
