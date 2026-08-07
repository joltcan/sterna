package link

import (
	"math"
	"testing"
	"time"
)

// The presets are bench data, not tunables: a drifted preset silently
// changes what every clock test claims to reproduce.
func TestClockSpecEvaluatesTheBenchFigures(t *testing.T) {
	for _, tt := range []float64{0, 0.05, 11.25, 1234.5} {
		if got := (ClockSpec{}).ppmAt(tt); got != 0 {
			t.Errorf("zero spec at t=%v: %v ppm, want 0", tt, got)
		}
		if got := HostPacing.ppmAt(tt); got != 1000 {
			t.Errorf("HostPacing at t=%v: %v ppm, want the 1000 ppm MacBook figure", tt, got)
		}
	}

	// BenchWander: +-700 ppm over 45 s, no static offset.
	period := BenchWander.WanderPeriod.Seconds()
	if period != 45 || BenchWander.WanderPPM != 700 || BenchWander.OffsetPPM != 0 {
		t.Fatalf("BenchWander = %+v, want the bench figures 700 ppm over 45s", BenchWander)
	}
	for _, tc := range []struct {
		t, want float64
	}{
		{0, 0},
		{period / 4, 700},
		{period / 2, 0},
		{3 * period / 4, -700},
		{period, 0},
	} {
		if got := BenchWander.ppmAt(tc.t); math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("BenchWander at t=%vs: %v ppm, want %v", tc.t, got, tc.want)
		}
	}

	// Phase shifts the sine, offset adds to it.
	shifted := ClockSpec{OffsetPPM: 100, WanderPPM: 700,
		WanderPeriod: 45 * time.Second, WanderPhase: math.Pi / 2}
	if got := shifted.ppmAt(0); math.Abs(got-800) > 1e-6 {
		t.Errorf("offset+quarter-phase wander at t=0: %v ppm, want 800", got)
	}
}

// The two directions must be reciprocal through the same two crystals: if B
// hears A fast, A must hear B slow by exactly the inverse. Per-direction
// knobs that could disagree are the physically impossible bench this
// construction exists to rule out.
func TestPairStepIsReciprocal(t *testing.T) {
	wander := ClockSpec{OffsetPPM: 200, WanderPPM: 700,
		WanderPeriod: 45 * time.Second, WanderPhase: 1.1}
	other := ClockSpec{OffsetPPM: -120, WanderPPM: 300, WanderPeriod: 30 * time.Second}
	pairs := []struct {
		name string
		a, b ClockSpec
	}{
		{"host vs ideal", HostPacing, ClockSpec{}},
		{"host vs wander", HostPacing, BenchWander},
		{"wander vs negative offset", BenchWander, ClockSpec{OffsetPPM: -1000}},
		{"both wandering", wander, other},
	}
	for _, p := range pairs {
		for _, tt := range []float64{0, 0.05, 11.25, 22.5, 61.3} {
			ab, ba := pairStep(p.a, p.b, tt), pairStep(p.b, p.a, tt)
			if math.Abs(ab*ba-1) > 1e-12 {
				t.Errorf("%s at t=%v: stepAB*stepBA = %v, want 1", p.name, tt, ab*ba)
			}
		}
	}

	// Direction of the error: a fast transmitter must read as step above
	// one, and identical crystals as exactly one.
	if s := pairStep(HostPacing, ClockSpec{}, 0); s <= 1 {
		t.Errorf("fast transmitter gives step %v, want > 1", s)
	}
	if s := pairStep(ClockSpec{}, HostPacing, 0); s >= 1 {
		t.Errorf("fast receiver gives step %v, want < 1", s)
	}
	if s := pairStep(BenchWander, BenchWander, 13.7); s != 1 {
		t.Errorf("identical crystals give step %v, want exactly 1", s)
	}
}
