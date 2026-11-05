package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Which profile needs the least SNR depends, in the simulator, on what the
// noise does between frames, because that decides whether the receiver's burst
// gate or its demodulator is the limit. Both cases put the noise at the stated
// SNR against each burst's own power — equal transmit power, which is the
// comparison an operator choosing a profile is making.
//
// With the noise continuing between frames at the level it has during them,
// as through an open squelch — and a data port has none to close — the three
// profiles share one floor, to within the sweep's half-decibel steps. The gate
// has learned that noise, and a frame it does not hand on is not decoded
// however robust its mode. FM's quieting, which lowers the hiss while a
// carrier is up, is not modelled.
//
// With the noise only around the frame, as through a closed squelch that the
// far station's carrier opens, the gate has learned silence and hands every
// frame on, so the demodulator is the limit. There a profile with fewer
// carriers never needs more SNR and in most cells needs less, the direction
// the same power spread over fewer carriers predicts: each one is stronger.
//
// From 2026-09-05 this file asserted that the wider profiles were the more
// sensitive, and -profile told operators that dataport was about 2 dB more
// sensitive than anyradio and dataport-wide a further 1 dB. That was the
// harness, not the waveform. It put the burst between half a second of
// silence each side and handed the whole stream to channel.Apply, whose noise
// is scaled to the average power of what it is given, silence included. A
// burst of d seconds therefore met 10*log10((d+1)/d) dB less noise than the
// nominal figure, and the shorter the burst the larger the gift: at 60 bytes
// of QPSK-1/2, 4.72 dB for anyradio's 0.508 s, 5.44 for dataport's 0.400 s and
// 7.03 for dataport-wide's 0.247 s. Those gaps are the whole of the old
// ordering — add each back to the floor that harness measures and every
// profile lands within half a decibel of the open-squelch floors below. The
// same harness also put every profile's 60-byte floor lower at QAM16-3/4 than
// at QPSK-1/2, because the denser mode's bursts are shorter, which no waveform
// can do. STERNA_SENSITIVITY_SWEEP=padded still runs it, so the difference can
// be reproduced rather than taken on trust.
//
// Measured 2026-11-05: 25 seeds per point, 0.5 dB steps, the lowest SNR from
// which every point delivered every frame.
//
// Open squelch, STERNA_SENSITIVITY_SWEEP=1:
//
//	                    anyradio  dataport  dataport-wide
//	QPSK-1/2,   60 B      12.0      12.0       12.0
//	QPSK-1/2,  128 B      12.5      12.5       12.0
//	QAM16-3/4,  60 B      12.0      12.0       12.0
//	QAM16-3/4, 448 B      13.0      13.0       12.5
//
// The same floor at QPSK-1/2 and at QAM16-3/4 says what sets it, and it is not
// how many carriers acquisition correlates across, which was the old
// explanation. At 11.0 dB the burst gate admitted no frame at all in eleven of
// those twelve cells and 3 of 25 in the twelfth (Rx.Bursts), and the gate's
// level test — a 256-sample block must stand BurstThresholdDB over the noise
// floor, measured over the whole received band — does not depend on how many
// carriers there are.
//
// Closed squelch, STERNA_SENSITIVITY_SWEEP=squelched: the same noise on the
// burst, seed for seed, and silence elsewhere. First with the noise on the
// burst alone, then with it from half a second before the burst, the default
// -txdelay, which is how long the far station's carrier is up before its
// burst begins:
//
//	                    anyradio  dataport  dataport-wide
//	noise on the burst alone
//	QPSK-1/2,   60 B      -2.5      -2.5       -1.0
//	QPSK-1/2,  128 B      -2.5      -2.5       -1.0
//	QAM16-3/4,  60 B       3.0       4.5        5.5
//	QAM16-3/4, 448 B       4.0       6.0        7.0
//	noise from half a second before the burst
//	QPSK-1/2,   60 B      -2.5      -2.5        0.0
//	QPSK-1/2,  128 B      -2.5      -2.5       -1.5
//	QAM16-3/4,  60 B       3.0       4.5        5.5
//	QAM16-3/4, 448 B       4.0       5.5        7.5
//
// The gate handed on all 25 seeds at every point of both. In every cell
// dataport needs no less than anyradio and dataport-wide the most: dataport
// ties anyradio at QPSK-1/2 and needs 1.5 to 2.0 dB more at QAM16-3/4, and
// dataport-wide needs 1.0 to 2.5 dB more than anyradio at QPSK-1/2 and 2.5 to
// 3.5 at QAM16-3/4. The two leads agree to within a decibel. The radio's
// squelch, which has to open before any of this is heard, is not modelled,
// and neither is the noise of its closing tail.
//
// These are the simulator's figures: white noise over the whole sample band,
// at channel.Config.SNRdB against the burst. They are not SN readings, and
// nothing here has been measured on a radio.

// sensPad is the quiet either side of a burst. A receiver learns its noise
// floor from what precedes a frame, so a burst handed over with nothing before
// it is not what a sound card delivers.
const sensPad = sampleRate / 2

// atBurstSNR pads the burst and adds continuous white noise at snr against the
// burst's own mean power, through the padding as well. That is what a
// receiver hears between frames through an open squelch, as on a data port,
// which has none to close.
//
// channel.Apply scales its noise to the whole of what it is handed, so the
// nominal SNR is lowered by exactly the padding's share of the stream. That is
// the correction the old harness lacked.
func atBurstSNR(burst []int16, snr float64, seed int64) []int16 {
	s := padded(burst)
	nominal := snr + 10*math.Log10(float64(len(burst))/float64(len(s)))
	if nominal == 0 {
		panic("sensitivity: a nominal SNR of exactly 0 dB adds no noise at all")
	}
	return channel.New(channel.Config{SNRdB: nominal, Seed: seed}, sampleRate).Apply(s)
}

// atSquelchedSNR is atBurstSNR through a squelch that is closed between
// frames: the same noise on the burst, seed for seed, so the two harnesses
// differ only in what the receiver hears around it, but digital silence
// everywhere except the burst and the lead samples before it, where the far
// station's carrier holds the squelch open. lead may not exceed sensPad.
//
// Digital silence stands in for the radio's own noise behind a closed
// squelch, which sits well under the far station's quieted carrier (see
// departureSilence in rx.go), so either way the gate's floor is far below
// anything the squelch lets through.
func atSquelchedSNR(lead int) func([]int16, float64, int64) []int16 {
	return func(burst []int16, snr float64, seed int64) []int16 {
		return padded(atBurstSNR(burst, snr, seed)[sensPad-lead : sensPad+len(burst)])
	}
}

// atStreamSNR is the old harness, kept only so the sweep can reproduce what it
// measured: the noise is scaled against the padded stream, so the burst meets
// less of it than snr says. Never quote a figure from it.
func atStreamSNR(burst []int16, snr float64, seed int64) []int16 {
	return channel.New(channel.Config{SNRdB: snr, Seed: seed}, sampleRate).Apply(padded(burst))
}

func padded(burst []int16) []int16 {
	s := make([]int16, 0, len(burst)+2*sensPad)
	s = append(s, make([]int16, sensPad)...)
	s = append(s, burst...)
	return append(s, make([]int16, sensPad)...)
}

// sensBurst is one profile, mode and payload, modulated once. It is built on
// the test goroutine, because building it can fail the test, and only read
// after that, so the sweep's workers may share it.
type sensBurst struct {
	w     *Waveform
	sent  []byte
	burst []int16
}

func newSensBurst(t *testing.T, prof *Profile, mode string, size int) sensBurst {
	t.Helper()
	w, err := NewWaveformProfile(mode, prof)
	if err != nil {
		t.Fatal(err)
	}
	sent := payload(size, 3)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}
	return sensBurst{w, sent, burst}
}

// sensTrial is one burst at one SNR, over seeds 0..n-1.
type sensTrial struct {
	delivered int // frames that came out byte-for-byte as sent
	gated     int // seeds in which the burst gate handed anything on at all
}

// trial touches no testing.T, so any goroutine may run it.
func (b sensBurst) trial(snr float64, seeds int, noisy func([]int16, float64, int64) []int16) sensTrial {
	var r sensTrial
	for seed := int64(0); seed < int64(seeds); seed++ {
		rx := b.w.NewRx()
		for _, f := range feed(rx, noisy(b.burst, snr, seed), 4800) {
			if bytes.Equal(f, b.sent) {
				r.delivered++
				break
			}
		}
		if rx.Bursts() > 0 {
			r.gated++
		}
	}
	return r
}

var sensProfiles = []string{"anyradio", "dataport", "dataport-wide"}

// A floor every profile must clear, not an ordering and not equality: a change
// that makes one profile more sensitive is welcome and must not fail this, and
// one that costs any profile more than a decibel must.
func TestEveryProfileClearsTheSharedFloor(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates three profiles across seeds")
	}
	// A decibel over the 12.0 dB all three were measured to deliver from at
	// QPSK-1/2 and 60 bytes, with the noise continuing between frames.
	const snr = 13.0
	const runs = 20
	for _, pn := range sensProfiles {
		prof, ok := ProfileByName(pn)
		if !ok {
			t.Fatalf("no profile %q", pn)
		}
		r := newSensBurst(t, prof, "QPSK-1/2", 60).trial(snr, runs, atBurstSNR)
		t.Logf("%-14s %3d carriers: %2d/%d at %.1f dB against the burst", pn, prof.nCar, r.delivered, runs, snr)
		if r.delivered < runs {
			t.Errorf("%s delivered %d of %d 60-byte QPSK-1/2 frames at %.1f dB; every profile "+
				"delivered all of them from 12.0 dB, so this profile has lost sensitivity "+
				"(the gate admitted %d of the %d)", pn, r.delivered, runs, snr, r.gated, runs)
		}
	}
}

// The harnesses check their own arithmetic, because getting it wrong is what
// the comment at the top of this file records. The noise that lands on the
// burst must sit at the SNR asked for against the burst's own power; with the
// squelch open the padding must carry the same noise rather than silence, and
// with it closed only the lead may.
func TestSensitivityHarnessPutsTheNoiseOnTheBurst(t *testing.T) {
	// dataport-wide's 60-byte burst is the shortest, so it is where the old
	// harness was furthest out: 7.03 dB.
	w, err := NewWaveformProfile("QPSK-1/2", DataPortWide)
	if err != nil {
		t.Fatal(err)
	}
	burst, err := w.Modulate(payload(60, 3))
	if err != nil {
		t.Fatal(err)
	}
	const snr = 12.0
	power := func(x []int16) float64 {
		var p float64
		for _, v := range x {
			p += float64(v) * float64(v)
		}
		return p / float64(len(x))
	}
	sig := power(burst)
	onBurst := func(out []int16, at int) float64 {
		var n float64
		for i, v := range burst {
			d := float64(out[at+i]) - float64(v)
			n += d * d
		}
		return n / float64(len(burst))
	}

	t.Run("open", func(t *testing.T) {
		out := atBurstSNR(burst, snr, 1)
		if got := 10 * math.Log10(sig/onBurst(out, sensPad)); math.Abs(got-snr) > 0.3 {
			t.Errorf("the burst met noise at %.2f dB against its own power, asked for %.1f", got, snr)
		}
		if got := 10 * math.Log10(sig/power(out[:sensPad])); math.Abs(got-snr) > 0.3 {
			t.Errorf("the padding carried noise at %.2f dB under the burst, asked for %.1f: "+
				"a receiver learns its floor there", got, snr)
		}
	})

	for _, lead := range []int{0, sensPad / 2} {
		t.Run(fmt.Sprintf("squelched, lead %d", lead), func(t *testing.T) {
			out := atSquelchedSNR(lead)(burst, snr, 1)
			if want := 2*sensPad + lead + len(burst); len(out) != want {
				t.Fatalf("the stream is %d samples, want %d", len(out), want)
			}
			at := sensPad + lead
			if got := 10 * math.Log10(sig/onBurst(out, at)); math.Abs(got-snr) > 0.3 {
				t.Errorf("the burst met noise at %.2f dB against its own power, asked for %.1f", got, snr)
			}
			if lead > 0 {
				if got := 10 * math.Log10(sig/power(out[sensPad:at])); math.Abs(got-snr) > 0.3 {
					t.Errorf("the lead carried noise at %.2f dB under the burst, asked for %.1f", got, snr)
				}
			}
			for i, v := range out {
				if (i < sensPad || i >= at+len(burst)) && v != 0 {
					t.Fatalf("sample %d is %d where the squelch is closed", i, v)
				}
			}
		})
	}
}

// The sweeps behind the tables at the top of this file.
//
//	STERNA_SENSITIVITY_SWEEP=1 go test ./phy/ofdm -run SensitivitySweep -v
//
// =squelched runs the closed-squelch harness at both leads, and =padded the old
// harness, to reproduce its figures.
func TestSensitivitySweep(t *testing.T) {
	which := os.Getenv("STERNA_SENSITIVITY_SWEEP")
	if which == "" {
		t.Skip("set STERNA_SENSITIVITY_SWEEP=1 to measure each profile's floor " +
			"(=squelched with the squelch closed between frames, =padded for the old harness)")
	}
	type harness struct {
		label  string
		noisy  func([]int16, float64, int64) []int16
		lo, hi float64
	}
	var hs []harness
	switch which {
	case "padded":
		// Its range does not touch 0 dB, which channel.Config reads as "add
		// no noise": this harness hands the figure straight over, so its 0 dB
		// row would be a noiseless wire. The others never hand over exactly 0.
		hs = []harness{{"old padded harness, never quote it", atStreamSNR, 0.5, 14.0}}
	case "squelched":
		hs = []harness{
			{"squelch closed, noise on the burst alone", atSquelchedSNR(0), -6.0, 10.0},
			{"squelch closed, noise from half a second before the burst", atSquelchedSNR(sensPad), -6.0, 10.0},
		}
	default:
		hs = []harness{{"squelch open, noise continuing between frames", atBurstSNR, 8.0, 16.0}}
	}
	const seeds = 25
	cells := []struct {
		mode string
		size int
	}{
		{"QPSK-1/2", 60},
		// The longest frame all three carry at QPSK-1/2 without -blocks:
		// anyradio's MaxPayload.
		{"QPSK-1/2", 128},
		{"QAM16-3/4", 60},
		// anyradio's MaxPayload at QAM16-3/4.
		{"QAM16-3/4", 448},
	}
	bursts := make([][]sensBurst, len(cells))
	for c, cell := range cells {
		for _, pn := range sensProfiles {
			prof, _ := ProfileByName(pn)
			bursts[c] = append(bursts[c], newSensBurst(t, prof, cell.mode, cell.size))
		}
	}

	for _, h := range hs {
		var snrs []float64
		for s := h.lo; s <= h.hi+1e-9; s += 0.5 {
			snrs = append(snrs, s)
		}

		type job struct{ cell, prof, snr int }
		res := make([][][]sensTrial, len(cells))
		var jobs []job
		for c := range cells {
			res[c] = make([][]sensTrial, len(sensProfiles))
			for p := range sensProfiles {
				res[c][p] = make([]sensTrial, len(snrs))
				for s := range snrs {
					jobs = append(jobs, job{c, p, s})
				}
			}
		}
		work := make(chan job)
		var wg sync.WaitGroup
		for range runtime.GOMAXPROCS(0) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range work {
					res[j.cell][j.prof][j.snr] = bursts[j.cell][j.prof].trial(snrs[j.snr], seeds, h.noisy)
				}
			}()
		}
		for _, j := range jobs {
			work <- j
		}
		close(work)
		wg.Wait()

		for c, cell := range cells {
			var b strings.Builder
			fmt.Fprintf(&b, "\n%s, %d B, %s, %d seeds: delivered/gated\n", cell.mode, cell.size, h.label, seeds)
			fmt.Fprintf(&b, "%6s", "SNR")
			for p, pn := range sensProfiles {
				// The burst's length is what the old harness's error depended on.
				d := float64(len(bursts[c][p].burst)) / sampleRate
				fmt.Fprintf(&b, "  %22s", fmt.Sprintf("%s %.3fs", pn, d))
			}
			b.WriteString("\n")
			for s, snr := range snrs {
				fmt.Fprintf(&b, "%6.1f", snr)
				for p := range sensProfiles {
					r := res[c][p][s]
					fmt.Fprintf(&b, "  %22s", fmt.Sprintf("%d/%d", r.delivered, r.gated))
				}
				b.WriteString("\n")
			}
			b.WriteString("floor:")
			for p, pn := range sensProfiles {
				// Walk down from the top while every point delivers: the floor
				// is the last point reached, and only a walk that never met a
				// failure may say the floor lies below the range.
				s := len(snrs) - 1
				for s >= 0 && res[c][p][s].delivered == seeds {
					s--
				}
				var floor string
				switch {
				case s == len(snrs)-1:
					floor = "none"
				case s < 0:
					floor = fmt.Sprintf("%.1f dB or lower", snrs[0])
				default:
					floor = fmt.Sprintf("%.1f dB", snrs[s+1])
				}
				fmt.Fprintf(&b, "  %s %s", pn, floor)
			}
			t.Log(b.String())
		}
	}
}
