package channel

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// settle is how much of each measurement is thrown away before anything is
// counted. A band limit is a filter and a filter rings on when it is switched
// on; the ring is broadband and lands in every bin, so measuring through it
// reports the transient and calls it the response. 100 ms is far longer than
// any of these filters takes.
const settle = rate / 10

// bandResponse returns the power gain in dB that the configured channel
// delivers to a steady tone at hz.
//
// Measured, never predicted. The whole reason this file is written this way is
// that the first PassbandTiltDB was a three-tap FIR that delivered 0.2 dB where
// it claimed 12, and the mode screen it fed reported every mode surviving. So
// generate a tone, push it through Apply, and compare the power that comes out
// with the power that went in.
//
// Amplitude 16000 rather than the 8000 the tilt test uses: this filter only
// ever attenuates, so there is no clipping risk in the headroom, and 55 dB down
// the output is still 30 dB clear of int16 quantisation noise.
func bandResponse(cfg Config, hz float64) float64 {
	cfg.NoNoise = true
	ch := New(cfg, rate)
	const n = rate
	in := make([]int16, n)
	for i := range in {
		in[i] = int16(16000 * math.Sin(2*math.Pi*hz*float64(i)/rate))
	}
	out := ch.Apply(in)
	var pin, pout float64
	for i := settle; i < n; i++ {
		pin += float64(in[i]) * float64(in[i])
		pout += float64(out[i]) * float64(out[i])
	}
	return 10 * math.Log10(pout/pin)
}

// The delivered shape, at the frequencies that decide something. These are the
// numbers to argue with; the coefficients are not evidence of anything.
//
//	Hz               375     500    1000    1500    2000    2672    3000    4000    5000    6000    8000
//	off            +0.00   +0.00   +0.00   +0.00   +0.00   +0.00   +0.00   +0.00   +0.00   +0.00   +0.00
//	mic 300-3000   -1.49   -0.53   -0.04   -0.01   -0.03   -0.94   -3.01  -15.65  -27.87  -38.27  -55.65
//	data port 6000 -0.00   -0.00   -0.00   -0.00   -0.00   -0.00   -0.00   -0.02   -0.38   -3.01  -17.39
//
// Four things to read off it.
//
// The narrow profile's top carrier at 2671.875 Hz loses 0.94 dB through a
// nominally 3 kHz microphone path. Small — but it is a pilot, it feeds the
// channel estimate and the noise weight for every cell in its symbol, and no
// screening run so far has charged it anything at all.
//
// The bottom carrier at 375 Hz loses 1.49 dB to a 300 Hz lower edge, and 500 Hz
// loses 0.53. That is more than the top edge takes, and it is also a pilot.
// This is the evidence for having a lower edge at all.
//
// A 6 kHz wide profile through the same microphone path would have its top
// 38 dB down. That is the whole point of the exercise: a cable passes 6 kHz
// happily and a radio does not.
//
// And the two sockets are 35 dB apart at 6 kHz while being within 0.05 dB of
// each other everywhere the narrow profile lives, which is exactly the claim
// docs/HARDWARE.md makes about them.
func TestBandLimitDeliversTheShapeItClaims(t *testing.T) {
	freqs := []float64{375, 500, 1000, 1500, 2000, 2672, 3000, 4000, 5000, 6000, 8000}

	cases := []struct {
		name string
		cfg  Config
	}{
		{"off", Config{}},
		{"mic 300-3000", Config{PassbandLowHz: 300, PassbandHighHz: 3000}},
		{"data port 6000", Config{PassbandHighHz: 6000}},
	}

	var header strings.Builder
	for _, f := range freqs {
		fmt.Fprintf(&header, " %7.0f", f)
	}
	t.Logf("%-15s%s", "Hz", header.String())

	got := make(map[string]map[float64]float64, len(cases))
	for _, c := range cases {
		got[c.name] = make(map[float64]float64, len(freqs))
		var row strings.Builder
		for _, f := range freqs {
			r := bandResponse(c.cfg, f)
			got[c.name][f] = r
			fmt.Fprintf(&row, " %+7.2f", r)
		}
		t.Logf("%-15s%s", c.name, row.String())
	}

	// The instrument first. With the knob at zero the measured response has to
	// be flat, or every number above is the measurement's own shape rather than
	// the filter's. Zero is a bit-exact wire, so this is 0.00 dB and not merely
	// small.
	for _, f := range freqs {
		if r := got["off"][f]; math.Abs(r) > 0.01 {
			t.Errorf("no band limit: %.0f Hz measured %+.3f dB; the instrument is not flat", f, r)
		}
	}

	mic := got["mic 300-3000"]
	data := got["data port 6000"]

	// Flat where the path is meant to be flat. Butterworth is maximally flat
	// below its corner, so a quarter of a dB is generous.
	for _, tc := range []struct {
		name string
		r    float64
	}{{"mic path", mic[1000]}, {"data port", data[1000]}} {
		if math.Abs(tc.r) > 0.25 {
			t.Errorf("%s: 1000 Hz measured %+.2f dB, want flat", tc.name, tc.r)
		}
	}
	// The corner means what it says: 3 dB down, at both settings. If it drifts,
	// then "a 3 kHz path" in a screening record stops naming a real radio.
	for _, tc := range []struct {
		name string
		at   float64
		r    float64
	}{{"mic path", 3000, mic[3000]}, {"data port", 6000, data[6000]}} {
		if math.Abs(tc.r+3.01) > 0.5 {
			t.Errorf("%s: %.0f Hz measured %+.2f dB, want -3.0 — the corner is not where "+
				"the config says it is", tc.name, tc.at, tc.r)
		}
	}
	// And it really falls away above the corner. An octave above a six-pole
	// corner is the claim that has to be made good; the failure guarded against
	// is a knob that shapes nothing where the carriers are.
	if r := mic[6000]; r > -30 {
		t.Errorf("mic path: 6000 Hz only %+.1f dB down; that is not a 3 kHz path, and "+
			"wide would screen as survivable through it", r)
	}
	if r := data[8000]; r > -12 {
		t.Errorf("data port: 8000 Hz only %+.1f dB down; the roll-off is too shallow to "+
			"be a bandwidth", r)
	}

	// Monotonic above 1000 Hz, in both settings. A bow that comes back up —
	// which is precisely what PassbandTiltDB does, asymptoting to 0 dB — would
	// let a carrier above the corner be treated better than one below it, and
	// no audio path does that.
	for name, curve := range map[string]map[float64]float64{"mic path": mic, "data port": data} {
		prev := math.Inf(1)
		for _, f := range freqs {
			if f < 1000 {
				continue // below the lower edge's shelf, where the response rises
			}
			r := curve[f]
			if r > prev+0.05 {
				t.Errorf("%s: %.0f Hz measured %+.2f dB, above the %+.2f dB before it; "+
					"the roll-off is not monotonic", name, f, r, prev)
			}
			prev = r
		}
	}
}

// Prove it can fail: moving the corner has to move the delivered curve, and by
// something like the right amount. Without this, the test above would pass on a
// filter whose response happened to be identical at every setting.
//
// Measured: at 3000 Hz the mic path is 3.01 dB down and the data port 0.00,
// 3.0 dB apart; at 6000 Hz it is 38.26 against 3.01, 35.2 dB apart. And on the
// narrow profile's top carrier at 2672 Hz —
//
//	corner 2500 Hz -> -5.13 dB
//	corner 2750 Hz -> -2.31 dB
//	corner 3000 Hz -> -0.94 dB
//	corner 3500 Hz -> -0.15 dB
//	corner 6000 Hz -> -0.00 dB
//
// — a radio 500 Hz short of its nominal 3 kHz passband costs that carrier
// 4.2 dB more than a nominal one. docs/HARDWARE.md says the only way to know
// which of those a given radio is, is to measure it; this is the knob that
// makes the difference cost something in the simulator.
func TestBandLimitCornerMovesTheDeliveredShape(t *testing.T) {
	mic3k := bandResponse(Config{PassbandHighHz: 3000}, 3000)
	data3k := bandResponse(Config{PassbandHighHz: 6000}, 3000)
	t.Logf("3000 Hz: corner 3000 -> %+.2f dB, corner 6000 -> %+.2f dB (%.1f dB apart)",
		mic3k, data3k, data3k-mic3k)
	if data3k-mic3k < 2.0 {
		t.Errorf("moving the corner from 3000 to 6000 changed the response at 3000 Hz by "+
			"only %.2f dB; the knob is not doing what its name says", data3k-mic3k)
	}

	mic6k := bandResponse(Config{PassbandHighHz: 3000}, 6000)
	data6k := bandResponse(Config{PassbandHighHz: 6000}, 6000)
	t.Logf("6000 Hz: corner 3000 -> %+.2f dB, corner 6000 -> %+.2f dB (%.1f dB apart)",
		mic6k, data6k, data6k-mic6k)
	if data6k-mic6k < 20 {
		t.Errorf("at 6000 Hz the two sockets differ by only %.1f dB; the model cannot tell "+
			"a microphone path from a data port and is no use for screening wide", data6k-mic6k)
	}

	const top = 2672.0 // the narrow profile's top carrier, and a pilot
	prev := math.Inf(-1)
	for _, corner := range []float64{2500, 2750, 3000, 3500, 6000} {
		r := bandResponse(Config{PassbandHighHz: corner}, top)
		t.Logf("top carrier %.0f Hz through a %.0f Hz path: %+.2f dB", top, corner, r)
		if r < prev {
			t.Errorf("a %.0f Hz path cost the top carrier %+.2f dB, more than the narrower "+
				"path before it (%+.2f)", corner, r, prev)
		}
		prev = r
	}
	short := bandResponse(Config{PassbandHighHz: 2500}, top)
	nominal := bandResponse(Config{PassbandHighHz: 3000}, top)
	if nominal-short < 2.0 {
		t.Errorf("500 Hz of difference in the path's upper edge moved the top carrier by "+
			"only %.2f dB; the model is too blunt to tell two radios apart", nominal-short)
	}
}

// The lower edge has to earn its place, or it should not be here.
//
// The bottom carrier is 375 Hz — bin 8 of the 1024-point FFT, and pilot index 0
// — which is a third of an octave above a microphone path's 300 Hz corner, not
// comfortably clear of it. Measured, a 300 Hz lower edge costs the bottom
// carrier 1.49 dB and costs 1000 Hz 0.04 dB, so it is a real effect and
// specifically a bottom-of-band one rather than a level error wearing a
// filter's clothes. It is also larger than what the upper edge takes from the
// top carrier, which was not the expected answer.
//
// Against corner frequency, at 375 Hz: 200 Hz -0.34, 250 Hz -0.78, 300 Hz
// -1.49, 350 Hz -2.45, 400 Hz -3.61.
func TestBandLimitLowerEdgeReachesTheBottomCarrier(t *testing.T) {
	cfg := Config{PassbandLowHz: 300}
	bottom := bandResponse(cfg, 375)
	middle := bandResponse(cfg, 1000)
	t.Logf("low edge 300 Hz: 375 Hz %+.2f dB, 1000 Hz %+.2f dB", bottom, middle)
	if bottom > -1.0 {
		t.Errorf("a 300 Hz lower edge cost the 375 Hz carrier only %+.2f dB; if that is "+
			"all it is worth then the knob should be deleted rather than shipped", bottom)
	}
	if math.Abs(middle) > 0.1 {
		t.Errorf("the lower edge moved 1000 Hz by %+.2f dB; it is supposed to be a "+
			"bottom-of-band effect, not a gain error", middle)
	}
	prev := 0.0
	for _, corner := range []float64{200, 250, 300, 350, 400} {
		r := bandResponse(Config{PassbandLowHz: corner}, 375)
		t.Logf("low edge %.0f Hz -> 375 Hz %+.2f dB", corner, r)
		if r > prev+0.01 {
			t.Errorf("low edge %.0f Hz cost %+.2f dB, less than the %+.2f dB of the corner "+
				"below it", corner, r, prev)
		}
		prev = r
	}
}

// bandGroupDelay returns the delivered group delay in samples at hz, from the
// phase slope of two tones straddling it. 25 Hz either side keeps the phase
// difference well inside a half turn at every delay these filters produce, so
// there is nothing to unwrap and nothing to get wrong.
func bandGroupDelay(cfg Config, hz float64) float64 {
	cfg.NoNoise = true
	phase := func(f float64) float64 {
		ch := New(cfg, rate)
		in := make([]int16, settle+rate)
		for i := range in {
			in[i] = int16(16000 * math.Sin(2*math.Pi*f*float64(i)/rate))
		}
		out := ch.Apply(in)[settle:]
		var re, im float64
		for i, v := range out {
			th := 2 * math.Pi * f * float64(settle+i) / rate
			re += float64(v) * math.Cos(th)
			im += float64(v) * math.Sin(th)
		}
		return math.Atan2(im, re)
	}
	const d = 25.0
	dp := phase(hz+d) - phase(hz-d)
	for dp > math.Pi {
		dp -= 2 * math.Pi
	}
	for dp < -math.Pi {
		dp += 2 * math.Pi
	}
	return dp / (2 * math.Pi * 2 * d) * rate
}

// A band limit is a filter, so it delivers dispersion as well as attenuation,
// and anyone screening through it needs the number before they attribute a
// failure to the roll-off.
//
// Delivered group delay in samples at 48 kHz:
//
//	Hz               375     500    1000    1500    2000    2400    2672   spread
//	mic 300-3000   36.63   25.47   13.69   12.40   13.23   15.25   16.88    24.23
//	data port 6000  4.67    4.68    4.73    4.81    4.94    5.07    5.18     0.51
//
// The microphone path's 24.2 samples of spread, 505 us, is *more* than the
// narrow profile's cyclic prefix of 20 samples, and almost all of it comes from
// the 300 Hz lower edge: a second-order high-pass peaks at about 2Q/w0 of delay
// just above its corner, which is 36 samples at 375 Hz, exactly where the
// bottom pilot sits. So a screen run with PassbandLowHz set is testing
// inter-symbol interference at the bottom of the band as well as attenuation,
// and the two must not be conflated. That is a property of real coupling
// networks and not a modelling artefact, but it is not obvious from the config
// line, so it is measured here and written down.
//
// The data port setting is nearly dispersionless by comparison, which is also
// the arming assertion: the measurement is not manufacturing delay of its own.
func TestBandLimitDeliversGroupDelayTooAndSaysHowMuch(t *testing.T) {
	freqs := []float64{375, 500, 1000, 1500, 2000, 2400, 2672}

	var header strings.Builder
	for _, f := range freqs {
		fmt.Fprintf(&header, " %7.0f", f)
	}
	t.Logf("%-15s%s  spread", "Hz", header.String())

	spread := make(map[string]float64)
	for _, c := range []struct {
		name string
		cfg  Config
	}{
		{"mic 300-3000", Config{PassbandLowHz: 300, PassbandHighHz: 3000}},
		{"data port 6000", Config{PassbandHighHz: 6000}},
	} {
		lo, hi := math.Inf(1), math.Inf(-1)
		var row strings.Builder
		for _, f := range freqs {
			v := bandGroupDelay(c.cfg, f)
			lo, hi = math.Min(lo, v), math.Max(hi, v)
			fmt.Fprintf(&row, " %7.2f", v)
		}
		spread[c.name] = hi - lo
		t.Logf("%-15s%s  %6.2f samples (%.0f us)",
			c.name, row.String(), hi-lo, (hi-lo)/rate*1e6)
	}

	if s := spread["data port 6000"]; s > 2 {
		t.Errorf("a flat 6 kHz path delivered %.2f samples of group-delay spread across "+
			"375-2672 Hz; either the model or the measurement is inventing dispersion", s)
	}
	if s := spread["mic 300-3000"]; s < 5 {
		t.Errorf("a 300-3000 Hz path delivered only %.2f samples of group-delay spread; "+
			"a real voice path is dispersive at its edges and this one is not", s)
	}
}

// Zero must be a bit-exact wire, or every result recorded before this knob
// existed changes meaning.
func TestBandLimitZeroIsATransparentPath(t *testing.T) {
	in := tone(4800, 1000, 0.4)
	out := New(Config{NoNoise: true}, rate).Apply(in)
	for i := range in {
		if in[i] != out[i] {
			t.Fatalf("zero band limit changed sample %d: %d -> %d", i, in[i], out[i])
		}
	}
}

// A corner at or above Nyquist is not a band limit — there is no room above it
// to roll anything off — and it must not be quietly turned into one. Clamping
// it to something representable would deliver an impairment nobody asked for,
// which is the same class of mistake as delivering none when one was asked for.
func TestBandLimitOutsideNyquistIsNotSilentlyReshaped(t *testing.T) {
	in := tone(4800, 1000, 0.4)
	for _, cfg := range []Config{
		{PassbandHighHz: 24000, NoNoise: true},
		{PassbandHighHz: 96000, NoNoise: true},
		{PassbandLowHz: 30000, NoNoise: true},
		{PassbandHighHz: -3000, NoNoise: true},
	} {
		out := New(cfg, rate).Apply(in)
		for i := range in {
			if in[i] != out[i] {
				t.Fatalf("low %.0f high %.0f: sample %d changed %d -> %d; an unrepresentable "+
					"corner was turned into a filter", cfg.PassbandLowHz, cfg.PassbandHighHz,
					i, in[i], out[i])
			}
		}
	}
}

// Audio arrives from a sound card in chunks, so the band limit has to give the
// same answer whatever the chunk size. This repo has already paid for the other
// outcome twice: a shaping filter that was very nearly a no-op and said nothing
// about it, and a resampler that dropped its fractional read position at every
// boundary and leaked 400 ppm of slip that looked exactly like the impairment
// being requested. Direct Form I with all four state variables carried makes
// this exact rather than approximate, so the assertion is bit equality.
func TestBandLimitIsIndependentOfChunkSize(t *testing.T) {
	const total = 24000
	in := tone(total, 1500, 0.5)
	for _, cfg := range []Config{
		{PassbandLowHz: 300, PassbandHighHz: 3000, NoNoise: true},
		// And alongside the resampler and the Hilbert transformer, which carry
		// state of their own: a boundary bug in one shows up as a boundary bug
		// in whichever was added last.
		{PassbandLowHz: 300, PassbandHighHz: 3000, ClockPPM: 200, FreqOffsetHz: 12,
			NoNoise: true, Seed: 9},
	} {
		oneShot := New(cfg, rate).Apply(in)
		for _, chunk := range []int{256, 1024, 4800} {
			c := New(cfg, rate)
			var got []int16
			for i := 0; i < total; i += chunk {
				got = append(got, c.Apply(in[i:min(i+chunk, total)])...)
			}
			if len(got) != len(oneShot) {
				t.Errorf("ppm %.0f chunk %d: produced %d samples, one shot produced %d",
					cfg.ClockPPM, chunk, len(got), len(oneShot))
				continue
			}
			for i := range got {
				if got[i] != oneShot[i] {
					t.Errorf("ppm %.0f chunk %d: diverges from the one-shot result at sample "+
						"%d (%d vs %d) — the filter is resetting at the boundary",
						cfg.ClockPPM, chunk, i, got[i], oneShot[i])
					break
				}
			}
		}
	}
}

// binSNR estimates the signal-to-noise ratio at one frequency, by comparing the
// power in that bin with the mean power of nearby bins holding nothing but
// noise. With a whole number of cycles in the window the bins are orthogonal,
// so the tone stays in its own bin and its neighbours are a clean reference.
func binSNR(x []int16, hz float64) float64 {
	const refs = 16
	sig := binPower(x, hz)
	var noise float64
	for k := 1; k <= refs; k++ {
		noise += binPower(x, hz+float64(37*k)) + binPower(x, hz-float64(37*k))
	}
	return 10 * math.Log10(sig/(noise/(2*refs)))
}

// The impairment has to cost signal-to-noise ratio at the top of the band, not
// merely gain.
//
// This is the trap. applyNoise scales the noise to the chunk's power *after*
// the filter has run, so an attenuating impairment removes noise in proportion
// to the signal it removed. A test that measured only per-carrier gain would
// pass on a filter that changed no carrier's signal-to-noise ratio at all,
// which is the tilt mistake in a new costume: the response looks shaped and the
// thing that decides whether a constellation decodes is untouched.
//
// Two tones, 1000 Hz and 2672 Hz, through a deliberately harsh 2000 Hz path so
// the effect cannot be mistaken for scatter. At 20 dB requested:
//
//	no band limit  1000 Hz  61.7 dB  2672 Hz  60.4 dB  gap   1.3 dB
//	2000 Hz path   1000 Hz  64.6 dB  2672 Hz  47.8 dB  gap  16.8 dB
//
// (The absolute figures are per-bin and much larger than the requested 20 dB,
// which is spread over the whole 24 kHz; only the differences mean anything.)
//
// The gap widened by 15.46 dB against 15.46 dB of measured attenuation at that
// frequency — every dB of gain the filter took became a dB of signal-to-noise
// ratio the receiver lost, which is the property that makes this an impairment
// and not a tone control. The 2.9 dB *rise* at 1000 Hz is the renormalisation,
// and it matches the 2.89 dB of total power the filter removed. It is the
// number to quote alongside any SNR measured through a band limit: SNRdB
// silently becomes "signal-to-noise averaged over whatever survived the path",
// and the surviving carriers are better off than the config says.
//
// Note the settling skip. Without it the filter's broadband switch-on transient
// lands in the reference bins — and, being low-pass filtered itself, lands only
// in the ones below the corner — which hid the renormalisation entirely,
// reporting 0.3 dB where the true figure is 2.9.
func TestBandLimitCostsSignalToNoiseAtTheTop(t *testing.T) {
	const n = settle + rate
	const f1, f2 = 1000.0, 2672.0
	in := make([]int16, n)
	for i := range in {
		s := float64(i) / rate
		in[i] = int16(8000*math.Sin(2*math.Pi*f1*s) + 8000*math.Sin(2*math.Pi*f2*s))
	}

	// Same seed, so the two runs see the same noise realisation scaled by
	// whatever applyNoise decided; and the same settling skip, so the filter's
	// switch-on transient is not counted as noise in one run and absent in the
	// other.
	flat := New(Config{SNRdB: 20, Seed: 1}, rate).Apply(in)[settle:]
	limited := New(Config{SNRdB: 20, Seed: 1, PassbandHighHz: 2000}, rate).Apply(in)[settle:]

	flatLo, flatHi := binSNR(flat, f1), binSNR(flat, f2)
	limLo, limHi := binSNR(limited, f1), binSNR(limited, f2)
	t.Logf("no band limit  %.0f Hz %5.1f dB  %.0f Hz %5.1f dB  gap %5.1f dB",
		f1, flatLo, f2, flatHi, flatLo-flatHi)
	t.Logf("2000 Hz path   %.0f Hz %5.1f dB  %.0f Hz %5.1f dB  gap %5.1f dB",
		f1, limLo, f2, limHi, limLo-limHi)

	// Arm the comparison absolutely first. Without a band limit the two
	// carriers must see the same signal-to-noise ratio — flat noise cannot do
	// anything else — or the instrument has a slope of its own and the
	// comparison below means nothing.
	if math.Abs(flatLo-flatHi) > 1.5 {
		t.Fatalf("with no band limit the two carriers differ by %.1f dB; flat noise cannot "+
			"produce that, so the measurement is at fault", flatLo-flatHi)
	}
	// Then the claim: the band limit made the channel frequency-selective in
	// signal-to-noise ratio, which is the only property that makes it worth
	// having. Compare against the attenuation it delivered at the same
	// frequency, so the two are known to agree rather than merely both moving.
	att := -bandResponse(Config{PassbandHighHz: 2000}, f2)
	widened := (limLo - limHi) - (flatLo - flatHi)
	t.Logf("attenuation at %.0f Hz %.2f dB, SNR gap widened by %.2f dB", f2, att, widened)
	if widened < att-2 {
		t.Errorf("the filter took %.1f dB of gain from %.0f Hz but only %.1f dB of "+
			"signal-to-noise ratio; if attenuation does not become SNR loss this is a "+
			"level control and not an impairment", att, f2, widened)
	}
	// And bound the renormalisation, so it stays a documented quirk rather than
	// growing into a global gain the config never asked for. Two equal tones,
	// one of them removed, accounts for 3 dB.
	if rise := limLo - flatLo; rise > 4 {
		t.Errorf("the surviving carrier gained %.1f dB of signal-to-noise ratio, more than "+
			"the energy the filter removed can account for", rise)
	}
}

// BenchmarkBandLimit records what the impairment costs to run, because a
// channel model too expensive to switch on in a test does not get switched on.
//
// On an Apple M3, per 4800-sample chunk — 100 ms of audio:
//
//	off               6.6 us
//	upper edge only  42.0 us   (three sections)
//	both edges       53.8 us   (four sections)
//
// So 2.5 ns per sample per biquad section, which is about what the serial
// dependency between one output sample and the next allows, and 47 us of added
// work per 100 ms of audio: five parts in ten thousand of real time. Cheap
// enough that there is no reason to leave it out of a screening run.
func BenchmarkBandLimit(b *testing.B) {
	in := tone(4800, 1500, 0.5) // 100 ms of audio
	for _, c := range []struct {
		name string
		cfg  Config
	}{
		{"off", Config{NoNoise: true}},
		{"upper edge only", Config{NoNoise: true, PassbandHighHz: 3000}},
		{"both edges", Config{NoNoise: true, PassbandLowHz: 300, PassbandHighHz: 3000}},
	} {
		b.Run(c.name, func(b *testing.B) {
			ch := New(c.cfg, rate)
			for i := 0; i < b.N; i++ {
				ch.Apply(in)
			}
		})
	}
}

// The band limit runs before the clip, and that ordering is a decision, not an
// accident of where the call landed. It models a path that filters and a
// limiter that then squares off whatever arrives — so the limiter's harmonics
// are *not* filtered, and land above the passband where a receiver looking at
// an adjacent channel would see them.
//
// Clipping first and filtering second would model the opposite radio and would
// hide the splatter, which is the more flattering of the two and therefore the
// one worth guarding against. The signature is measurable: drive a tone well
// inside the passband hard enough to clip, and ask how much energy sits an
// octave above the corner. Filter-then-clip leaves it there; clip-then-filter
// removes it. Measured on this ordering the gap is over 20 dB, so the check
// does not need a delicate threshold.
func TestBandLimitRunsBeforeTheLimiter(t *testing.T) {
	const (
		toneHz = 1500
		// The third harmonic. A symmetric clip produces odd harmonics only,
		// so 4500 is the first one that exists, and it sits well above the
		// 3000 Hz corner where the filter would have removed it.
		outHz = 4500
		n     = rate
	)
	in := make([]int16, n)
	for i := range in {
		in[i] = int16(24000 * math.Sin(2*math.Pi*toneHz*float64(i)/rate))
	}

	energyAt := func(cfg Config) float64 {
		cfg.NoNoise = true
		out := New(cfg, rate).Apply(in)
		var re, im float64
		for i := settle; i < n; i++ {
			w := 2 * math.Pi * outHz * float64(i) / rate
			re += float64(out[i]) * math.Cos(w)
			im -= float64(out[i]) * math.Sin(w)
		}
		return 10 * math.Log10(re*re+im*im+1e-12)
	}

	band := Config{PassbandHighHz: 3000}
	clipped := band
	clipped.ClipLevel = 0.25

	quiet := energyAt(band)
	loud := energyAt(clipped)
	t.Logf("energy at %d Hz: band limit alone %.1f dB, band limit then clip %.1f dB",
		outHz, quiet, loud)
	if loud-quiet < 20 {
		t.Errorf("clipping raised the out-of-band energy by only %.1f dB: the limiter "+
			"is being filtered, so it now runs before the band limit rather than "+
			"after it, and the model has stopped showing a transmitter's splatter",
			loud-quiet)
	}
}
