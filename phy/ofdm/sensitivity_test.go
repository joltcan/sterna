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

// The three profiles share one noise floor in the simulator. With the noise at
// the stated SNR against each burst's own power — equal transmit power, which
// is the comparison an operator choosing a profile is making — every profile
// delivers every frame from the same SNR, to within the sweep's half-decibel
// steps.
//
// From 2026-09-05 this file asserted the opposite, and -profile told operators
// that dataport was about 2 dB more sensitive than anyradio and dataport-wide a
// further 1 dB. That was the harness, not the waveform. It put the burst between
// half a second of silence each side and handed the whole stream to
// channel.Apply, whose noise is scaled to the average power of what it is
// given, silence included. A burst of d seconds therefore met 10*log10((d+1)/d)
// dB less noise than the nominal figure, and the shorter the burst the larger
// the gift: at 60 bytes of QPSK-1/2, 4.72 dB for anyradio's 0.508 s, 5.44 for
// dataport's 0.400 s and 7.03 for dataport-wide's 0.247 s. Those gaps are the
// whole of the old ordering — add each back to the floor that harness measures
// and every profile lands within half a decibel of the floors below. The same
// harness also put every profile's 60-byte floor lower at QAM16-3/4 than at
// QPSK-1/2, because the denser mode's bursts are shorter, which no waveform
// can do. STERNA_SENSITIVITY_SWEEP=padded still runs it, so the difference can
// be reproduced rather than taken on trust.
//
// Measured 2026-11-05 with STERNA_SENSITIVITY_SWEEP=1: 25 seeds per point,
// 0.5 dB steps, the lowest SNR from which every point delivered every frame.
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
// those twelve cells and 3 of 25 in the twelfth (Rx.Bursts), and that gate is
// a level test on the whole received band — a 256-sample block must stand
// BurstThresholdDB over the noise floor — which does not know how many
// carriers there are. A frame the gate never hands on is not decoded, however
// robust its mode.
//
// These are the simulator's figures: white noise over the whole sample band,
// at channel.Config.SNRdB against the burst. They are not SN readings, and
// nothing here has been measured on a radio.

// sensPad is the quiet either side of a burst. A receiver learns its noise
// floor from what precedes a frame, so a burst handed over with nothing before
// it is not what a sound card delivers.
const sensPad = sampleRate / 2

// atBurstSNR pads the burst and adds continuous white noise at snr against the
// burst's own mean power, through the padding as well, because the noise on a
// radio does not stop between frames.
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

// sensTrial is one profile, mode and payload at one SNR, over seeds 0..n-1.
type sensTrial struct {
	delivered int // frames that came out byte-for-byte as sent
	gated     int // seeds in which the burst gate handed anything on at all
}

func runSensTrial(t *testing.T, prof *Profile, mode string, size int, snr float64, seeds int,
	noisy func([]int16, float64, int64) []int16) sensTrial {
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
	var r sensTrial
	for seed := int64(0); seed < int64(seeds); seed++ {
		rx := w.NewRx()
		for _, f := range feed(rx, noisy(burst, snr, seed), 4800) {
			if bytes.Equal(f, sent) {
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
	// QPSK-1/2 and 60 bytes.
	const snr = 13.0
	const runs = 20
	for _, pn := range sensProfiles {
		prof, ok := ProfileByName(pn)
		if !ok {
			t.Fatalf("no profile %q", pn)
		}
		r := runSensTrial(t, prof, "QPSK-1/2", 60, snr, runs, atBurstSNR)
		t.Logf("%-14s %3d carriers: %2d/%d at %.1f dB against the burst", pn, prof.nCar, r.delivered, runs, snr)
		if r.delivered < runs {
			t.Errorf("%s delivered %d of %d 60-byte QPSK-1/2 frames at %.1f dB; every profile "+
				"delivered all of them from 12.0 dB, so this profile has lost sensitivity "+
				"(the gate admitted %d of the %d)", pn, r.delivered, runs, snr, r.gated, runs)
		}
	}
}

// The harness checks its own arithmetic, because getting it wrong is what the
// comment at the top of this file records. The noise that lands on the burst
// must sit at the SNR asked for against the burst's own power, and the padding
// must carry the same noise rather than silence.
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
	out := atBurstSNR(burst, snr, 1)

	var sig, onBurst, inPad float64
	for i, v := range burst {
		d := float64(out[sensPad+i]) - float64(v)
		sig += float64(v) * float64(v)
		onBurst += d * d
	}
	for _, v := range out[:sensPad] {
		inPad += float64(v) * float64(v)
	}
	sig /= float64(len(burst))
	onBurst /= float64(len(burst))
	inPad /= sensPad

	if got := 10 * math.Log10(sig/onBurst); math.Abs(got-snr) > 0.3 {
		t.Errorf("the burst met noise at %.2f dB against its own power, asked for %.1f", got, snr)
	}
	if got := 10 * math.Log10(sig/inPad); math.Abs(got-snr) > 0.3 {
		t.Errorf("the padding carried noise at %.2f dB under the burst, asked for %.1f: "+
			"a receiver learns its floor there", got, snr)
	}
}

// The sweep behind the table at the top of this file.
//
//	STERNA_SENSITIVITY_SWEEP=1 go test ./phy/ofdm -run SensitivitySweep -v
//
// =padded runs the old harness instead, to reproduce its figures.
func TestSensitivitySweep(t *testing.T) {
	which := os.Getenv("STERNA_SENSITIVITY_SWEEP")
	if which == "" {
		t.Skip("set STERNA_SENSITIVITY_SWEEP=1 to measure each profile's floor (=padded for the old harness)")
	}
	// Neither range touches 0 dB, which channel.Config reads as "add no
	// noise": the padded harness's bottom row would be a noiseless wire.
	noisy, lo, hi, label := atBurstSNR, 8.0, 16.0, "noise against the burst"
	if which == "padded" {
		noisy, lo, hi, label = atStreamSNR, 0.5, 14.0, "old padded harness, never quote it"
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
	var snrs []float64
	for s := lo; s <= hi+1e-9; s += 0.5 {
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
				prof, _ := ProfileByName(sensProfiles[j.prof])
				c := cells[j.cell]
				res[j.cell][j.prof][j.snr] = runSensTrial(t, prof, c.mode, c.size, snrs[j.snr], seeds, noisy)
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
		fmt.Fprintf(&b, "\n%s, %d B, %s, %d seeds: delivered/gated\n", cell.mode, cell.size, label, seeds)
		fmt.Fprintf(&b, "%6s", "SNR")
		for _, pn := range sensProfiles {
			prof, _ := ProfileByName(pn)
			w, err := NewWaveformProfile(cell.mode, prof)
			if err != nil {
				t.Fatal(err)
			}
			burst, err := w.Modulate(payload(cell.size, 3))
			if err != nil {
				t.Fatal(err)
			}
			// The burst's length is what the old harness's error depended on.
			fmt.Fprintf(&b, "  %22s", fmt.Sprintf("%s %.3fs", pn, float64(len(burst))/sampleRate))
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
			floor := "none"
			for s := len(snrs) - 1; s >= 0 && res[c][p][s].delivered == seeds; s-- {
				floor = fmt.Sprintf("%.1f dB", snrs[s])
			}
			if res[c][p][0].delivered == seeds {
				floor = fmt.Sprintf("%.1f dB or lower", snrs[0])
			}
			fmt.Fprintf(&b, "  %s %s", pn, floor)
		}
		t.Log(b.String())
	}
}
