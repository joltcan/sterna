package link

import (
	"math"
	"time"
)

// ClockSpec models one station's converter crystal:
//
//	ppm(t) = OffsetPPM + WanderPPM*sin(2*pi*t/WanderPeriod + WanderPhase)
//
// with t measured in reference samples since Start (the cable's timeline,
// never the wall clock, so catch-up ticks stay consistent).
//
// A resample ratio is a property of a *pair* of crystals, so each direction's
// step is derived from both stations' ClockSpecs: if B hears A fast, A hears
// B slow, automatically, exactly as two sound cards are reciprocal through
// the same two oscillators. There is deliberately no per-direction ppm knob —
// two independent per-direction values can silently disagree about which
// crystal is fast, which is a physically impossible bench.
type ClockSpec struct {
	OffsetPPM    float64
	WanderPPM    float64       // amplitude; 0 = static clock
	WanderPeriod time.Duration // bench shape: 45 s
	WanderPhase  float64       // radians
}

// Bench-datum presets, so a test author does not choose numbers.
var (
	// HostPacing is the MacBook figure: the host-paced converter that runs a
	// steady 1000 ppm fast against the bench cards.
	HostPacing = ClockSpec{OffsetPPM: 1000}

	// BenchWander is the slow sinusoidal wander measured on the bench pair:
	// +-700 ppm over a 45 s period, spanning a full sign reversal within one
	// long transfer.
	BenchWander = ClockSpec{WanderPPM: 700, WanderPeriod: 45 * time.Second}
)

// ppmAt evaluates the crystal's error at t seconds of cable time.
func (s ClockSpec) ppmAt(t float64) float64 {
	ppm := s.OffsetPPM
	if s.WanderPPM != 0 && s.WanderPeriod > 0 {
		ppm += s.WanderPPM * math.Sin(2*math.Pi*t/s.WanderPeriod.Seconds()+s.WanderPhase)
	}
	return ppm
}

// pairStep is the resample step for one direction at cable time t seconds:
// the transmitting crystal over the receiving crystal. Evaluated once per
// chunk — piecewise-constant per 100 ms is ample against 45 s wander periods.
func pairStep(tx, rx ClockSpec, t float64) float64 {
	return (1 + tx.ppmAt(t)/1e6) / (1 + rx.ppmAt(t)/1e6)
}
