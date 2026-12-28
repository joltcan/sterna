package ofdm

import (
	"bytes"
	"math"
	"os"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Real capture chains do not deliver a constant clock ratio. Measured on a
// bench recording (debug/ofdm-longframe-undecodable-session.wav): the
// effective TX/RX clock ratio wandered along smooth sign-reversing curves
// spanning -670 to +766 ppm, moving symbol timing +-5 to 12 samples within a
// single 2.3 s frame — several cyclic prefixes — while a 0.19 s control frame
// accrued a sample or two and decoded fine. A straight-line timing model
// cannot represent that; every long frame died at the band-edge blocks. The
// receiver now switches to a local-median timing track when the line's
// residuals say the line is lying.

// resampleWander resamples src through a smoothly varying rate error
// ppm(t) = amp*sin(2*pi*t/period) — the shape the bench capture measured.
func resampleWander(src []int16, ampPPM, periodSec float64) []int16 {
	var out []int16
	pos := 0.0
	for n := 0; ; n++ {
		i := int(pos)
		if i+1 >= len(src) {
			return out
		}
		fr := pos - float64(i)
		v := float64(src[i])*(1-fr) + float64(src[i+1])*fr
		out = append(out, int16(math.Round(v)))
		t := float64(n) / sampleRate
		pos += 1 + ampPPM*1e-6*math.Sin(2*math.Pi*t/periodSec)
	}
}

// A 2.4 s frame under wander of the measured magnitude must decode. Before
// the median track this failed at the band-edge block CRCs with the line's
// residual at many samples; short frames never see the model and pass either
// way, which is exactly the bench's "control frames fine, data frames dead"
// signature.
func TestTimingWanderIsTracked(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(32)
	sent := payload(w.MaxPayload(), 11)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}
	// +-500 ppm over a 3 s period integrates to +-11.5 samples of timing
	// excursion across the 2.4 s frame — the top of the measured range.
	warped := resampleWander(burst, 500, 3)

	noise := newFloorNoise(w, t)
	var stream []int16
	stream = append(stream, noise(sampleRate/2)...)
	bed := noise(len(warped))
	for i, s := range warped {
		stream = append(stream, s+bed[i])
	}
	stream = append(stream, noise(sampleRate/2)...)

	rx := w.NewRx()
	for _, f := range feed(rx, stream, 4800) {
		if bytes.Equal(f, sent) {
			return
		}
	}
	t.Fatal("a frame under +-500 ppm timing wander did not decode; " +
		"the straight-line timing model is back, or the median track broke")
}

// The frame's own ramp-down into digital silence must not invent a frequency
// offset. The Schmidl & Cox statistic in precorrectCFO is |P|^2/(e1*e2): at
// the end of a burst followed by digital-zero gap, the trailing window holds
// only the Hilbert transformer's ringing (e2/e1 measured down to 1e-16), a
// combined-energy gate still passes the pair, the "coefficient" reaches 16.3,
// and its phase reads as one whole carrier spacing of offset — measured
// -46.1 to +45.1 Hz on channels configured with none. The gate now demands
// energy in the *smaller* window, and coefficients above 1 are disbelieved
// outright. Found by simulation at specific clock offsets where the lag
// lottery lands badly; ClockPPM 160 was the worst measured (2 of 4 frames in
// a group lost).
func TestCFOIgnoresRampDownIntoSilence(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(32)

	gap := make([]int16, sampleRate/4) // 250 ms of digital zero, as SendBatch sends
	var stream []int16
	stream = append(stream, make([]int16, sampleRate)...)
	var sents [][]byte
	for k := 0; k < 4; k++ {
		sent := payload(w.MaxPayload(), int64(20+k))
		sents = append(sents, sent)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Fatal(err)
		}
		if k > 0 {
			stream = append(stream, gap...)
		}
		stream = append(stream, burst...)
	}
	stream = append(stream, make([]int16, sampleRate)...)

	for _, ppm := range []float64{80, 140, 160} {
		ch := channel.New(channel.Config{NoNoise: true, ClockPPM: ppm}, sampleRate)
		warped := ch.Apply(stream)

		rx := w.NewRx()
		got := feed(rx, warped, 4800)
		ok := 0
		for _, sent := range sents {
			for _, f := range got {
				if bytes.Equal(f, sent) {
					ok++
					break
				}
			}
		}
		if ok != 4 {
			t.Errorf("ClockPPM %v: %d of 4 frames in the group decoded; "+
				"the ramp-down lag is being believed again", ppm, ok)
		}
	}
}

// The recording that found all of this. Not in the repository — 22.8 MB of
// bench audio lives in debug/, which is gitignored — so the test runs only
// where the file is present. The capture
// contains 24 data-frame transmissions of which 5 carry seamless sample
// excisions (240-340 samples removed by the capture chain, unrecoverable by
// any smooth timing model); the median track recovers most of the rest,
// where the straight line recovered none.
func TestBenchCaptureDecodes(t *testing.T) {
	const path = "../../debug/ofdm-longframe-undecodable-session.wav"
	if _, err := os.Stat(path); err != nil {
		t.Skip("recording not in this checkout; see docs/TESTING.md, Recordings")
	}
	// The bar is a count over the whole sample, so -race skips this rather
	// than thinning it; see sweep.
	if testing.Short() || raceEnabled {
		t.Skip("238 s of audio through the demodulator")
	}
	samples, err := readWAVForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	w, werr := NewWaveform("QAM16-1/2")
	if werr != nil {
		t.Fatal(werr)
	}
	rx := w.NewRx()
	frames := feed(rx, samples, 4800)
	data := 0
	for _, f := range frames {
		if len(f) > 100 { // the session's data frames are 1024 B; control is ~23
			data++
		}
	}
	if data < 10 {
		t.Fatalf("decoded %d data frames from the bench capture; the median "+
			"track recovered 13+ when it landed, and 0 means the line model is back", data)
	}
}

// The new bench host's capture chain runs ~1000 ppm fast — the same fob read
// ~200 ppm on the previous host, so the pacing belongs to the host's USB
// stack, and the modem has to survive whatever pacing a host imposes. At
// 2.4 s of airtime that is ~115 samples of real timing excursion, past the
// pilot estimator's 146.29/2-sample alias ceiling: without temporal
// unwrapping the measurements wrap to the wrong alias, the track follows
// them, and every block of every long frame dies while short frames pass.
func TestStaticClockOffsetBeyondTheAlias(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(32)
	sent := payload(w.MaxPayload(), 31)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}

	for _, ppm := range []float64{1000, -1000} {
		ch := channel.New(channel.Config{NoNoise: true, ClockPPM: ppm}, sampleRate)
		var stream []int16
		stream = append(stream, make([]int16, sampleRate)...)
		stream = append(stream, burst...)
		stream = append(stream, make([]int16, sampleRate)...)
		warped := ch.Apply(stream)

		rx := w.NewRx()
		ok := false
		for _, f := range feed(rx, warped, 4800) {
			if bytes.Equal(f, sent) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("a 2.4 s frame at %+.0f ppm did not decode; the timing "+
				"measurements are wrapping at the fftN/pilotStride alias again", ppm)
		}
	}
}

// The MacBook-era capture: a capture chain pacing about 1000 ppm fast, plus
// smooth wander, no excisions, audio otherwise pristine. Fast is more samples
// than were sent, so the receiver's reading is negative: Rx.ClockPPM over the
// 25 frames it decodes here ran from -1633 to -249, median -1066 (read on
// 2026-12-28; this said "+1000 ppm"). Stock open-loop timing decoded 1 data
// frame of 24; the closed pass-1 loop recovers most of the rest. Runs where
// debug/ holds the recording.
func TestMacBookCaptureDecodes(t *testing.T) {
	const path = "../../debug/ofdm-macbook-1000ppm-session.wav"
	if _, err := os.Stat(path); err != nil {
		t.Skip("recording not in this checkout; see docs/TESTING.md, Recordings")
	}
	// The bar is a count over the whole sample, so -race skips this rather
	// than thinning it; see sweep.
	if testing.Short() || raceEnabled {
		t.Skip("233 s of audio through the demodulator")
	}
	samples, err := readWAVForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	w, werr := NewWaveform("QAM16-1/2")
	if werr != nil {
		t.Fatal(werr)
	}
	rx := w.NewRx()
	data := 0
	for _, f := range feed(rx, samples, 4800) {
		if len(f) > 100 {
			data++
		}
	}
	if data < 12 {
		t.Fatalf("decoded %d data frames from the capture; 16 when the closed "+
			"loop landed, 1 without it — the pass-1 window has stopped following", data)
	}
}

// A 13-byte acknowledgement at QAM16-1/2 is four data symbols, which until
// 2026-08-07 was below the timing model's nsym gate — so a host whose
// playback timebase slews past ~1000 ppm killed every ack while the long
// data frames it was acknowledging sailed through on their tracked model.
// That asymmetry wedged real transfers: data delivered, acks dead, link
// lost. The synthetic reproduction of the bench capture's +1500 ppm.
func TestShortFrameSurvivesHostPacing(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	sent := payload(13, 47)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}

	for _, ppm := range []float64{1500, -1500} {
		ch := channel.New(channel.Config{NoNoise: true, ClockPPM: ppm}, sampleRate)
		var stream []int16
		stream = append(stream, make([]int16, sampleRate)...)
		stream = append(stream, burst...)
		stream = append(stream, make([]int16, sampleRate)...)
		warped := ch.Apply(stream)

		rx := w.NewRx()
		ok := false
		for _, f := range feed(rx, warped, 4800) {
			if bytes.Equal(f, sent) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("a 13-byte frame at %+.0f ppm did not decode; frames "+
				"under six symbols have lost their timing model again", ppm)
		}
	}
}

// The real thing: the laptop's capture of the 2026-08-07 session whose two
// acknowledgements arrived at -15 dBFS, 26 dB over the floor, and decoded
// nowhere. Four control frames decode on any build; the two acks and the
// closing DISC need the short-frame timing model.
func TestAckSessionCaptureDecodes(t *testing.T) {
	const path = "../../debug/ofdm-ack-undecodable-session-20260807.wav"
	if _, err := os.Stat(path); err != nil {
		t.Skip("recording not in this checkout; see docs/TESTING.md, Recordings")
	}
	if testing.Short() {
		t.Skip("212 s of audio through the demodulator")
	}
	samples, err := readWAVForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	w, werr := NewWaveform("QAM16-1/2")
	if werr != nil {
		t.Fatal(werr)
	}
	rx := w.NewRx()
	frames := len(feed(rx, samples, 4800))
	if frames < 7 {
		t.Fatalf("decoded %d frames from the capture; 7 with the short-frame "+
			"timing model, 4 without it — nsym<6 frames have lost their model again", frames)
	}
}

// The header symbol was the last one nothing tracked: its window sat on the
// fixed acquisition grid while every data symbol was nudged onto a measured
// track, so past about 2000 ppm it drifted out from under the channel
// estimate taken a symbol and a half earlier. Acquisition, CFO and reference
// SNR all stayed healthy — 17.4 dB with hdrOK=false — and the whole frame
// was lost at the one symbol with no correction.
//
// 3000 ppm is well past anything a real converter pair does; the bench
// host's worst measured pacing is about 1800, and this leaves margin over
// it for both frame lengths.
func TestHeaderSurvivesLargeClockOffsets(t *testing.T) {
	for _, blocks := range []int{0, 32} {
		w, err := NewWaveform("QAM16-1/2")
		if err != nil {
			t.Fatal(err)
		}
		if blocks > 0 {
			w.SetPayloadBlocks(blocks)
		}
		size := 13
		if blocks > 0 {
			size = w.MaxPayload()
		}
		sent := payload(size, 23)
		burst, merr := w.Modulate(sent)
		if merr != nil {
			t.Fatal(merr)
		}

		for _, ppm := range []float64{3000, -3000} {
			ch := channel.New(channel.Config{NoNoise: true, ClockPPM: ppm}, sampleRate)
			var stream []int16
			stream = append(stream, make([]int16, sampleRate)...)
			stream = append(stream, burst...)
			stream = append(stream, make([]int16, sampleRate)...)
			warped := ch.Apply(stream)

			rx := w.NewRx()
			ok := false
			for _, f := range feed(rx, warped, 4800) {
				if bytes.Equal(f, sent) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("a %d-byte frame at %+.0f ppm did not decode; the header "+
					"window has stopped following the clock estimate", size, ppm)
			}
		}
	}
}
