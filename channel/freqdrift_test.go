package channel

import (
	"math"
	"testing"
)

// zeroCrossingHz is the frequency of a tone over a window, from its rising
// zero crossings.
func zeroCrossingHz(x []int16) float64 {
	n := 0
	for i := 1; i < len(x); i++ {
		if x[i-1] < 0 && x[i] >= 0 {
			n++
		}
	}
	return float64(n) * rate / float64(len(x))
}

// FreqDriftHzPerSec is a ramp on the frequency offset: an oscillator warming
// up. No test set it, here or anywhere, so the ramp could have been dropped
// and a preset that asks for one (MarginalFM) would have gone on simulating a
// fixed offset under the same name.
func TestFrequencyDriftRampsTheOffset(t *testing.T) {
	const secs = 5
	in := tone(secs*rate, 1500, 0.5)
	for _, c := range []struct{ offset, drift float64 }{
		{0, 2},
		{5, 2},
		{5, -2},
		{5, 0},
	} {
		out := New(Config{NoNoise: true, FreqOffsetHz: c.offset, FreqDriftHzPerSec: c.drift}, rate).Apply(in)
		// The mean over a second that starts at t is offset + drift*(t+0.5).
		// The first second is skipped: the transformer ramps in from silence.
		for _, sec := range []int{1, 4} {
			got := zeroCrossingHz(out[sec*rate : (sec+1)*rate])
			want := 1500 + c.offset + c.drift*(float64(sec)+0.5)
			if math.Abs(got-want) > 1.01 {
				t.Errorf("offset %+g Hz drifting %+g Hz/s: second %d is at %.0f Hz; want about %.1f",
					c.offset, c.drift, sec, got, want)
			}
		}
	}
}

// The drift carries across chunks, as the clock offset does: fed a tenth of a
// second at a time the ramp is the same ramp.
func TestFrequencyDriftAccumulatesAcrossChunks(t *testing.T) {
	const secs = 5
	in := tone(secs*rate, 1500, 0.5)
	c := New(Config{NoNoise: true, FreqDriftHzPerSec: 2}, rate)
	var out []int16
	for off := 0; off < len(in); off += rate / 10 {
		out = append(out, c.Apply(in[off:off+rate/10])...)
	}
	if got := zeroCrossingHz(out[4*rate : 5*rate]); math.Abs(got-1509) > 1.01 {
		t.Fatalf("fed in chunks, the fifth second is at %.0f Hz; want about 1509: the ramp restarts with each chunk", got)
	}
}

// A Config that cannot be a channel is refused loudly when the channel is
// built. Low above High is silence, and an odd pole count is a filter 4.8 dB
// down at the corner it claims; each, run quietly, gives a screen of results
// that read like the waveform's.
func TestAConfigThatIsNotAChannelIsRefused(t *testing.T) {
	panics := func(f func()) (did bool) {
		defer func() { did = recover() != nil }()
		f()
		return false
	}
	for _, c := range []struct {
		name string
		cfg  Config
		want bool
	}{
		{"low above high", Config{PassbandLowHz: 3000, PassbandHighHz: 300}, true},
		{"low equal to high", Config{PassbandLowHz: 1000, PassbandHighHz: 1000}, true},
		{"the receiver's band inverted", Config{RxPassbandLowHz: 3000, RxPassbandHighHz: 300}, true},
		{"low below high", Config{PassbandLowHz: 300, PassbandHighHz: 3000}, false},
		{"a lower edge alone", Config{PassbandLowHz: 3000}, false},
		{"an upper edge alone", Config{PassbandHighHz: 300}, false},
		{"no band limit", Config{}, false},
	} {
		if got := panics(func() { New(c.cfg, rate) }); got != c.want {
			t.Errorf("%s: New panicked: %v; want %v", c.name, got, c.want)
		}
	}
	for order := -1; order <= 9; order++ {
		want := order < 2 || order%2 != 0
		if got := panics(func() { butterworthQs(order) }); got != want {
			t.Errorf("a %d-pole band limit: refused %v; want %v", order, got, want)
		}
	}
}

// A burst is as long and as loud as it was configured, and then it ends.
// TestBurstsAppearAndAreBounded shows that bursts raise the energy and
// nothing about their bounds. On silence, what comes out is the bursts alone.
func TestABurstIsAsLongAndAsLoudAsConfigured(t *testing.T) {
	const (
		prob   = 1e-3
		length = 200
		amp    = 0.1
	)
	out := New(Config{NoNoise: true, BurstProb: prob, BurstLen: length, BurstAmp: amp, Seed: 7}, rate).
		Apply(make([]int16, 4*rate))
	var loud int
	var power, peak float64
	for _, v := range out {
		if v != 0 {
			loud++
			power += float64(v) * float64(v)
			peak = math.Max(peak, math.Abs(float64(v)))
		}
	}
	// How often they start. Between bursts a start has odds of prob a
	// sample, so the share of samples inside one settles at
	// prob*length / (1 + prob*length). This is loose, as a rate drawn from a
	// few hundred starts has to be, and says nothing exact about how long
	// one burst is: a burst a quarter too long sits inside it. The runs
	// below are what hold the length.
	want := prob * length / (1 + prob*length)
	if share := float64(loud) / float64(len(out)); math.Abs(share-want) > 0.3*want {
		t.Errorf("%.1f%% of the samples are inside a burst; %d-sample bursts starting once in %.0f samples make it %.1f%%",
			100*share, length, 1/prob, 100*want)
	}
	if got := math.Sqrt(power/float64(loud)) / 32767; math.Abs(got-amp) > 0.1*amp {
		t.Errorf("inside a burst the level is %.3f of full scale; BurstAmp is %.3f", got, amp)
	}
	if peak > 6*amp*32767 {
		t.Errorf("a burst sample of %.0f, more than six times the configured level", peak)
	}
	// How long each is, counted: BurstLen samples and not one more or less.
	// A noise sample can come out as zero in the middle of a burst (ten of
	// the 153 bursts of this seed have one), so a single zero between loud
	// samples is counted as part of the run it sits in. The sample a burst
	// starts on is silent, so two bursts back to back then read as one run
	// of twice the length and that sample, which is allowed for by name. The
	// input can end inside the last burst; that run is left out.
	runs := map[int]int{}
	total, run := 0, 0
	for i, v := range out {
		loud := v != 0 || (run > 0 && i+1 < len(out) && out[i+1] != 0)
		if loud {
			run++
			continue
		}
		if run > 0 {
			runs[run]++
			total++
		}
		run = 0
	}
	if total < 100 {
		t.Fatalf("only %d bursts in %d samples; too few to say what a burst's length is", total, len(out))
	}
	for n, count := range runs {
		if n > length && n != 2*length+1 {
			t.Errorf("%d burst(s) ran %d samples; BurstLen is %d", count, n, length)
		}
	}
	// Not every one: a zero that falls on a burst's first or last sample
	// shortens the run by it, and no rule here can tell that from silence.
	if exact := runs[length]; 20*exact < 19*total {
		t.Errorf("%d of %d bursts are %d samples long, as BurstLen asks; the lengths seen, by count: %v",
			exact, total, length, runs)
	}
}
