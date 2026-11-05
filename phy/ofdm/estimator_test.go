package ofdm

import (
	"math"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// reportedSNR applies a known SNR to the burst alone and returns the mean of
// what the receiver reports over n frames.
//
// The channel goes on the burst alone. applyNoise scales to the power of
// whatever it is handed, so padding first and applying after understates the
// noise by however much silence is in the buffer — which cost one wrong
// reading of this very table.
func reportedSNR(t *testing.T, mode string, applied float64, n int) float64 {
	t.Helper()
	w, err := NewWaveform(mode)
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	got := 0
	for i := 0; i < n; i++ {
		ch := channel.New(channel.Config{SNRdB: applied, Seed: int64(i + 1)}, sampleRate)
		p := payload(w.MaxPayload()-13, int64(i))
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		dirty := ch.Apply(pcm)
		s := make([]int16, 0, len(dirty)+sampleRate)
		s = append(s, make([]int16, sampleRate/2)...)
		s = append(s, dirty...)
		s = append(s, make([]int16, sampleRate/2)...)
		rx := w.NewRx()
		if f := rx.Process(s); len(f) > 0 {
			sum += rx.SNR()
			got++
		}
	}
	if got == 0 {
		t.Fatalf("%s did not decode at %.0f dB applied", mode, applied)
	}
	return sum / float64(got)
}

// inBandGap converts channel.Config.SNRdB into the quantity Rx.SNR() reports.
//
// They are not the same measurement. applyNoise spreads white noise across the
// whole 24 kHz sample band; the receiver's FFT keeps only the carriers the
// profile occupies — 50 of the 512 positive bins at narrow, 99 at wide — and
// throws the rest away. The ratio is fftN/(2*nCar), so the receiver reads
// 10.10 dB higher than the harness asked for at narrow, 11.53 at mic and
// 7.14 at wide, on every mode and at every level.
//
// Count carriers, not the top bin index. DataPortWide runs bins 8..106, which is 99
// carriers and not 106; using the index gives 6.84 dB and is wrong by the
// 0.30 dB between them.
//
// It takes the profile because the gap moves with it. A test that baked the
// narrow figure in would be measuring the wrong thing on a wide waveform and
// would say so as an estimator fault.
//
// Neither number is wrong and the receiver's is the useful one: on a real FM
// audio path the noise arrives already band-limited to roughly 300-3000 Hz,
// where the same gap is 0.6 dB, so an estimator taught to agree with this
// harness would be 9.5 dB pessimistic on air. The conversion therefore lives
// in the test, not in rx.go.
func inBandGap(p *Profile) float64 { return 10 * math.Log10(fftN/(2*float64(p.nCar))) }

// The reported SNR is a measurement of the path, and this test pins it.
//
// It is the difference of the two reference symbols — the same 1044 samples
// sent twice, so the signal cancels and only what the path added between them
// survives. See refPairNoise. The point of measuring it there rather than on
// the data symbols is that it cannot then depend on the constellation, which
// is what a number reported to the far end has to be true of: the channel does
// not know what is being sent through it.
//
// This replaces TestEstimatorIsNotYetTrustworthy, which pinned the previous
// estimator's three faults — a 10 dB over-read at the low end, compression of
// 24 dB of real change into 10 dB of reported change, and a 10 dB spread
// across constellations on an identical channel. The first was the bandwidth
// convention above. The other two were the transmitter's own clip-and-refilter
// distortion, which the old estimator measured on the data symbols and could
// not tell apart from the channel; its threshold is a function of the mode
// (2.6 / 3.0 / 3.2 in Modulate), which is where the density dependence came
// from. That distortion is real and still reported — by MER, which is where it
// belongs, because it describes what reached the cells and not what the path
// did.
//
// Measured 2026-08-07, 16 frames per point, all eight modes, applied 6 to
// 36 dB in 3 dB steps: reported minus in-band lay between -0.13 and +0.19 dB
// everywhere, per-frame standard deviation 0.5 dB, and the spread across the
// eight modes at any one applied level was 0.18 dB. The margins below are
// several times those, because the job is to catch the estimator losing the
// channel again rather than to freeze a decimal.
func TestReportedSNRTracksTheChannel(t *testing.T) {
	const frames = 6
	gap := inBandGap(DataPort)

	// It tracks, and it does not compress: a 24 dB change in the channel has
	// to move it by 24 dB. That is the assertion the old test inverted.
	for _, mode := range []string{"BPSK-1/2", "QAM16-1/2"} {
		var at [3]float64
		for i, applied := range []float64{6, 18, 30} {
			at[i] = reportedSNR(t, mode, applied, frames)
			if d := at[i] - (applied + gap); math.Abs(d) > 1.5 {
				t.Errorf("%s at %.0f dB applied (%.2f dB in-band) reported %.2f — off by %.2f dB",
					mode, applied, applied+gap, at[i], d)
			}
		}
		if d := at[2] - at[0]; math.Abs(d-24) > 1.5 {
			t.Errorf("%s moved %.2f dB for a 24 dB change in the channel (%.2f -> %.2f)",
				mode, d, at[0], at[2])
		}
	}

	// It says the same thing whatever is riding on it. 18 dB applied is the
	// lowest level at which all eight modes decode, QAM256-3/4 included.
	lo, hi := math.Inf(1), math.Inf(-1)
	loName, hiName := "", ""
	for _, md := range Modes {
		v := reportedSNR(t, md.Name, 18, frames)
		t.Logf("%-12s %.2f dB", md.Name, v)
		if v < lo {
			lo, loName = v, md.Name
		}
		if v > hi {
			hi, hiName = v, md.Name
		}
	}
	if hi-lo > 2 {
		t.Errorf("one channel read %.2f dB on %s and %.2f dB on %s — a %.2f dB spread "+
			"across constellations, so the reported number has become a property of "+
			"the modulation again", lo, loName, hi, hiName, hi-lo)
	}
}

// The two numbers must disagree, and the direction is worth knowing.
//
// SNR describes the path, so one unchanged channel reads the same whatever
// constellation crosses it — that is what the reference-pair measurement
// bought. MER is decision-directed: the error is taken against whichever
// constellation point is nearest, so a dense constellation absorbs error by
// snapping to a wrong neighbour and reports *optimistically*. Measured here,
// 24 dB applied: BPSK 25.2 dB, QAM64-3/4 32.1 dB — the denser mode reads
// seven decibels better on an identical channel while decoding worse. The
// same ordering shows on a noiseless wire in
// TestPerfectWireFloorIsTheTransmittersOwnClipping, 26.0 against 38.0 dB.
//
// So MER is a within-mode measure and nothing else. It answers "is this mode
// working", never "which mode should we use" and never "is my link better
// than yours" — and anything built on per-block MER, including the
// EGPRS-style dispersion measure in Part VII of the maintainer's out-of-tree
// research report, has to respect that.
// SNR is the number that compares.
func TestSNRAndMERMeasureDifferentThings(t *testing.T) {
	const applied = 24
	type reading struct{ snr, mer float64 }
	got := map[string]reading{}

	for _, name := range []string{"BPSK-1/2", "QAM64-3/4"} {
		w, err := NewWaveform(name)
		if err != nil {
			t.Fatal(err)
		}
		var snr, mer float64
		n := 0
		for i := 0; i < 6; i++ {
			ch := channel.New(channel.Config{SNRdB: applied, Seed: int64(i + 1)}, sampleRate)
			p := payload(w.MaxPayload()-13, int64(i))
			pcm, merr := w.Modulate(p)
			if merr != nil {
				t.Fatal(merr)
			}
			s := make([]int16, 0, len(pcm)+sampleRate)
			s = append(s, make([]int16, sampleRate/2)...)
			s = append(s, ch.Apply(pcm)...)
			s = append(s, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			if out := rx.Process(s); len(out) > 0 {
				snr += rx.SNR()
				var sum float64
				for _, v := range rx.MER() {
					sum += v
				}
				mer += sum / float64(len(rx.MER()))
				n++
			}
		}
		if n == 0 {
			t.Fatalf("%s did not decode at %d dB applied", name, applied)
		}
		got[name] = reading{snr: snr / float64(n), mer: mer / float64(n)}
		t.Logf("%-12s SNR %.2f dB, MER %.2f dB", name, got[name].snr, got[name].mer)
	}

	bp, qam := got["BPSK-1/2"], got["QAM64-3/4"]
	if d := math.Abs(qam.snr - bp.snr); d > 2 {
		t.Errorf("SNR read %.2f dB on BPSK and %.2f on QAM64 over one channel (%.2f dB "+
			"apart): the path measurement has become a property of the modulation",
			bp.snr, qam.snr, d)
	}
	if d := qam.mer - bp.mer; d < 2 {
		t.Errorf("MER read %.2f dB on BPSK and %.2f on QAM64, %.2f dB apart: the two "+
			"numbers have collapsed into one, and a decision-directed measure that "+
			"no longer depends on the decisions is measuring something else",
			bp.mer, qam.mer, d)
	}
}
