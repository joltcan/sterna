package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/cmplx"
	"math/rand"
	"slices"
	"testing"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy"
)

// underHum lays a frame over a mains comb on the grid f0 and white noise, the
// way the stations heard it: the hum rides the far station's carrier, so it
// starts at key-up, half a second ahead of the frame, and stops with the
// carrier a tenth of a second after it, with half a second of muted receiver
// either side. The comb is seventy harmonics with fixed random amplitudes and
// phases, the odd ones twice the even; humDB and noiseDB are their total
// powers against the frame's.
func underHum(frame []int16, f0, humDB, noiseDB float64, seed int64) []int16 {
	var acc float64
	for _, s := range frame {
		acc += float64(s) * float64(s)
	}
	rms := math.Sqrt(acc / float64(len(frame)))
	rng := rand.New(rand.NewSource(seed))
	type line struct{ a, ph float64 }
	lines := make([]line, 70)
	var pw float64
	for m := range lines {
		a := 1 + 0.5*rng.Float64()
		if (m+1)%2 == 0 {
			a /= 2
		}
		lines[m] = line{a, 2 * math.Pi * rng.Float64()}
		pw += a * a / 2
	}
	g := rms * math.Pow(10, humDB/20) / math.Sqrt(pw)
	sd := rms * math.Pow(10, noiseDB/20)
	mute, lead, tail := sampleRate/2, sampleRate/2, sampleRate/10
	out := make([]int16, mute+lead+len(frame)+tail+mute)
	for i := mute; i < len(out)-mute; i++ {
		v := rng.NormFloat64() * sd
		for m, l := range lines {
			v += g * l.a * math.Cos(2*math.Pi*float64(m+1)*f0*float64(i)/sampleRate+l.ph)
		}
		if j := i - mute - lead; j >= 0 && j < len(frame) {
			v += float64(frame[j])
		}
		out[i] = int16(math.Max(-32768, math.Min(32767, math.Round(v))))
	}
	return out
}

// A frame the hum killed is delivered, byte for byte, on both grids and both
// profiles, and its sounding is the path as it arrived: the first look's
// measurements under the retry's verdict. Fed in capture-sized chunks the
// streaming scan reads the frame first; fed whole, the settled pass does, and
// each counts the header its own way.
func TestTheHumRetryRecoversFramesTheHumKilled(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		for _, f0 := range []float64{50.03, 59.97} {
			t.Run(fmt.Sprintf("%s/%.2fHz", prof.name, f0), func(t *testing.T) {
				w, err := NewWaveformProfile("QAM64-3/4", prof)
				if err != nil {
					t.Fatal(err)
				}
				killed := 0
				for seed := int64(1); seed <= 6; seed++ {
					want := payload(400, seed)
					pcm, err := w.Modulate(want)
					if err != nil {
						t.Fatal(err)
					}
					air := underHum(pcm, f0, -16, -30, seed)
					for _, chunk := range []int{4800, len(air)} {
						off := w.NewRx()
						off.hum.off = true
						if got := feed(off, air, chunk); len(got) != 0 || off.Undecoded() != 1 {
							continue // the hum did not kill this one
						}
						killed++
						first, _ := off.Sounding()

						rx := w.NewRx()
						got := feed(rx, air, chunk)
						if len(got) != 1 || !bytes.Equal(got[0], want) {
							t.Errorf("seed %d, chunk %d: delivered %d frames, want the one sent", seed, chunk, len(got))
							continue
						}
						if u := rx.Undecoded(); u != 0 {
							t.Errorf("seed %d, chunk %d: Undecoded() = %d after the frame was recovered", seed, chunk, u)
						}
						snd, ok := rx.Sounding()
						if !ok || snd.Stage != phy.StagePayload {
							t.Errorf("seed %d, chunk %d: sounding stage %v, want the payload stage", seed, chunk, snd.Stage)
							continue
						}
						if snd.SNRdB != first.SNRdB || !slices.Equal(snd.MERdB, first.MERdB) ||
							!slices.Equal(snd.LevelDB, first.LevelDB) {
							t.Errorf("seed %d, chunk %d: the sounding reads %.2f dB SNR where the frame arrived at %.2f: "+
								"it describes the cleaned audio, not the path", seed, chunk, snd.SNRdB, first.SNRdB)
						}
						if rx.SNR() != snd.SNRdB || !slices.Equal(rx.MER(), snd.MERdB) {
							t.Errorf("seed %d, chunk %d: SNR() %.2f dB and MER() describe another look than the sounding's %.2f",
								seed, chunk, rx.SNR(), snd.SNRdB)
						}
						if countOK(snd.Blocks.OK) != snd.Blocks.Total {
							t.Errorf("seed %d, chunk %d: sounding blocks %v, want all passing", seed, chunk, snd.Blocks.OK)
						}
					}
				}
				if killed < 6 {
					t.Fatalf("the hum killed %d of 12 frame reads: this test is not exercising the retry", killed)
				}
			})
		}
	}
}

// On a path that shifts the audio, the comb lies where it joined: shifted
// with the frame if it rode the far station's audio, or not if it was picked
// up here. Either way, after the receiver takes the shift out, the retry
// must find it.
func TestTheHumRetryFindsTheCombOnAShiftedPath(t *testing.T) {
	shift := func(pcm []int16, seed int64) []int16 {
		// The channel's Hilbert filter delays its output, so the tail it
		// would cut off is padding rather than the frame's last symbol.
		pcm = append(slices.Clone(pcm), make([]int16, 2000)...)
		return channel.New(channel.Config{NoNoise: true, FreqOffsetHz: 3, Seed: seed}, sampleRate).Apply(pcm)
	}
	for _, prof := range []*Profile{AnyRadio, DataPort} {
		w, err := NewWaveformProfile("QAM64-3/4", prof)
		if err != nil {
			t.Fatal(err)
		}
		for _, where := range []string{"far audio", "this station"} {
			killed := 0
			for seed := int64(1); seed <= 4; seed++ {
				want := payload(400, seed)
				pcm, err := w.Modulate(want)
				if err != nil {
					t.Fatal(err)
				}
				var air []int16
				if where == "far audio" {
					air = shift(underHum(pcm, 50.03, -16, -30, seed), seed)
				} else {
					air = underHum(shift(pcm, seed), 50.03, -16, -30, seed)
				}
				off := w.NewRx()
				off.hum.off = true
				if got := feed(off, air, 4800); len(got) != 0 || off.Undecoded() != 1 {
					continue
				}
				killed++
				if got := feed(w.NewRx(), air, 4800); len(got) != 1 || !bytes.Equal(got[0], want) {
					t.Errorf("%s, hum from the %s, seed %d: delivered %d frames, want the one sent",
						prof.name, where, seed, len(got))
				}
			}
			if killed < 2 {
				t.Fatalf("%s, hum from the %s: the hum killed %d of 4 frames: this test is not exercising the retry",
					prof.name, where, killed)
			}
		}
	}
}

// A frame that white noise alone killed holds no comb, and the retry must not
// spend a second demodulation on it.
func TestTheHumRetryLeavesFramesWithoutHumAlone(t *testing.T) {
	for _, tc := range []struct {
		prof *Profile
		snr  float64
	}{{AnyRadio, 7}, {DataPort, 8}} {
		w, err := NewWaveformProfile("QAM64-3/4", tc.prof)
		if err != nil {
			t.Fatal(err)
		}
		killed := 0
		for seed := int64(1); seed <= 10; seed++ {
			ch := channel.New(channel.Config{SNRdB: tc.snr, Seed: seed}, sampleRate)
			pcm, err := w.Modulate(payload(400, seed))
			if err != nil {
				t.Fatal(err)
			}
			air := append(make([]int16, sampleRate/2), ch.Apply(pcm)...)
			air = append(air, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			if got := feed(rx, air, 4800); len(got) != 0 || rx.Undecoded() != 1 {
				continue
			}
			killed++
			if rx.hum.reruns != 0 {
				t.Errorf("%s seed %d: %d re-runs on a frame with no hum under it", tc.prof.name, seed, rx.hum.reruns)
			}
		}
		if killed < 5 {
			t.Fatalf("%s: noise killed %d of 10 frames: this test is not exercising the gate", tc.prof.name, killed)
		}
	}
}

// A deeper comb leaves more blocks wrong in the first rebuild, and the frame
// comes through only on a refit through the better decisions the first
// cleaning made.
func TestTheHumRetryRefitsThroughBetterDecisions(t *testing.T) {
	w, err := NewWaveformProfile("QAM64-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	refits := 0
	for seed := int64(1); seed <= 4; seed++ {
		want := payload(400, seed)
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		rx := w.NewRx()
		got := feed(rx, underHum(pcm, 50.03, -12, -30, seed), 960)
		if len(got) != 1 || !bytes.Equal(got[0], want) {
			t.Errorf("seed %d: delivered %d frames, want the one sent", seed, len(got))
		}
		if rx.hum.reruns > 1 {
			refits++
		}
	}
	if refits == 0 {
		t.Fatalf("every frame came through on the first cleaning: this test is not exercising the refit")
	}
}

// A frame the retry cannot save costs a re-run per pass that gains a block
// and one more, and nothing when the scan comes back to it after.
func TestTheHumRetryGivesUpOnAFrameItCannotSave(t *testing.T) {
	w, err := NewWaveformProfile("QAM64-3/4", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := w.Modulate(payload(40, 4))
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	// A short frame in small chunks, which the scan comes back to after the
	// retry has given up on it.
	if got := feed(rx, underHum(pcm, 50.03, -12, -30, 4), 960); len(got) != 0 {
		t.Fatalf("delivered %d frames: this test needs a frame the retry cannot save", len(got))
	}
	if u := rx.Undecoded(); u != 1 {
		t.Fatalf("Undecoded() = %d, want 1", u)
	}
	// Measured: the first pass gains blocks and the second gains none.
	if n := rx.hum.reruns; n != 2 {
		t.Errorf("%d re-runs, want 2: one that gained, one that did not, and no more", n)
	}
}

// A retry's payload is delivered only if every block the first look passed
// reads the same: a block CRC passed by chance must not change bytes the
// first look already had right.
func TestARetryAgreesWithTheFirstLook(t *testing.T) {
	first := payload(3*blockBytes, 1)
	c := &humFrame{ok: []bool{true, false, true}, payload: first}
	same := slices.Clone(first)
	if !c.agrees(same) {
		t.Errorf("the first look's own payload does not agree with it")
	}
	fixed := slices.Clone(first)
	fixed[blockBytes+3] ^= 0x40 // the block the first look failed
	if !c.agrees(fixed) {
		t.Errorf("a payload differing only in the failed block was refused: that block is the retry's whole point")
	}
	for _, at := range []int{0, 2*blockBytes + blockBytes - 1} {
		other := slices.Clone(first)
		other[at] ^= 0x01
		if c.agrees(other) {
			t.Errorf("a payload differing at byte %d, in a block the first look passed, was accepted", at)
		}
	}
}

// A retry that reads the frame differently from the first look — another
// header, or other bytes in a block the first look had passed — has passed a
// CRC by chance, and is refused. The forgeries stand in for that chance.
func TestARetryThatReadsTheFrameDifferentlyIsRefused(t *testing.T) {
	w, err := NewWaveformProfile("QAM64-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := payload(400, 1)
	pcm, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	air := underHum(pcm, 50.03, -16, -30, 1)
	for _, tc := range []struct {
		name  string
		forge func(*humFrame)
	}{
		{"nothing", nil},
		{"a passing block's byte", func(f *humFrame) {
			b := slices.Index(f.ok, true)
			f.payload[b*blockBytes+5] ^= 0x10
		}},
		{"the header's length", func(f *humFrame) { f.length-- }},
		{"the header's mode", func(f *humFrame) { f.mode ^= 1 }},
	} {
		rx := w.NewRx()
		peeked := false
		rx.hum.peek = func(f *humFrame) {
			peeked = true
			if tc.forge != nil {
				tc.forge(f)
			}
		}
		got := feed(rx, air, 4800)
		if !peeked {
			t.Fatalf("%s: the retry never ran: this test is not exercising it", tc.name)
		}
		if tc.forge == nil {
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				t.Fatalf("unforged: delivered %d frames, want the one sent", len(got))
			}
			continue
		}
		if len(got) != 0 || rx.Undecoded() != 1 {
			t.Errorf("first look's %s forged: delivered %d frames, Undecoded() %d; want the retry refused",
				tc.name, len(got), rx.Undecoded())
		}
	}
}

// The fit finds the grid's fundamental, each line's amplitude and phase, and
// what it subtracts leaves the noise; and noise alone does not score as hum.
func TestFitCombFindsTheMainsGrid(t *testing.T) {
	r := newReceiver(AnyRadio)
	const cfo = 0.9
	rng := rand.New(rand.NewSource(1))
	amp := func(m float64) (float64, float64) { return 10 + m/5, m * 0.37 }
	windows := func(f0 float64, hum bool) []humWin {
		var wins []humWin
		for b := 0; b < 50; b++ {
			at := 5000 + b*symLen + 10
			w := make([]float64, fftN)
			for n := range w {
				if hum {
					for m := 17.0; m <= 57; m++ {
						a, ph := amp(m)
						w[n] += a * math.Cos(2*math.Pi*(m*f0-cfo)*float64(at+n)/sampleRate+ph)
					}
				}
				w[n] += 40 * rng.NormFloat64()
			}
			wins = append(wins, humWin{at: at, res: w})
		}
		return wins
	}
	for _, f0 := range []float64{50.0371, 49.8113, 59.9517} {
		cb := r.fitComb(windows(f0, true), cfo)
		if math.Abs(cb.f0-f0) > 0.001 {
			t.Errorf("fundamental %.4f Hz, want %.4f", cb.f0, f0)
		}
		if cb.score < humGate {
			t.Errorf("%.4f Hz: comb scored %.1f dB, under the %.0f dB gate", f0, cb.score, humGate)
		}
		for j, f := range cb.freqs {
			m := math.Round((f + cfo) / cb.f0)
			if m < 17 || m > 57 {
				continue
			}
			a, ph := amp(m)
			if want := complex(a*math.Cos(ph), a*math.Sin(ph)); cmplx.Abs(cb.amps[j]-want) > 0.1*a {
				t.Errorf("%.4f Hz harmonic %v: amplitude %.2f, want %.2f", f0, m, cb.amps[j], want)
			}
		}
		// Over the span the windows cover, and the harmonics the fit spans:
		// a 60 Hz grid's harmonics above the band are not the fit's business.
		x := make([]float64, 5000+50*symLen)
		for n := range x {
			for _, f := range cb.freqs {
				m := math.Round((f + cfo) / cb.f0)
				if m < 17 || m > 57 {
					continue
				}
				a, ph := amp(m)
				x[n] += a * math.Cos(2*math.Pi*(m*f0-cfo)*float64(n)/sampleRate+ph)
			}
		}
		y := subtractComb(x, 5000, len(x), cb.freqs, cb.amps)
		var e0, e1 float64
		for n := 5000; n < len(x); n++ {
			e0 += x[n] * x[n]
			e1 += y[n] * y[n]
		}
		t.Logf("%.4f Hz: fitted %.4f, %.1f dB, comb taken down %.1f dB", f0, cb.f0, cb.score, 10*math.Log10(e0/e1))
		// Measured 26 to 34 dB. A sign or phase slip takes nothing off.
		if db := 10 * math.Log10(e0/e1); db < 25 {
			t.Errorf("%.4f Hz: the subtraction took the comb down %.1f dB, want 25", f0, db)
		}
	}
	// Noise alone reaches the gate about once in a thousand draws (measured,
	// at 8.2 dB), which costs a wasted pass; more than a few in a hundred
	// would be the gate failing.
	over := 0
	for i := 0; i < 100; i++ {
		if cb := r.fitComb(windows(50, false), cfo); cb.score >= humGate {
			over++
		}
	}
	if over > 3 {
		t.Errorf("noise alone reached the %.0f dB gate in %d of 100 draws", humGate, over)
	}
}
