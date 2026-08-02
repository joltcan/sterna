package radio

import (
	"math"
	"testing"
)

// feed supplies n readings of the given level.
func feed(s *squelch, level float64, n int) {
	for i := 0; i < n; i++ {
		s.observe(level)
	}
}

// The bug this replaces: a fixed 0.02 threshold. On the bench the same signal
// read 0.32 on a Pi's USB card and 0.0074 on a laptop's — a factor of 44. A
// measured threshold has to work on both without being told which is which.
func TestThresholdAdaptsAcrossWildlyDifferentCards(t *testing.T) {
	for _, card := range []struct {
		name       string
		floor      float64
		realSignal float64
	}{
		{"loud USB card", 0.010, 0.32},
		{"quiet laptop card", 0.0004, 0.0074},
	} {
		s := newSquelch()
		feed(s, card.floor, squelchMinSamples*2)

		if s.busy(card.floor) {
			t.Errorf("%s: its own noise floor reads busy — the station could never transmit", card.name)
		}
		if !s.busy(card.realSignal) {
			t.Errorf("%s: a real signal reads clear — carrier sense is blind and would transmit over a peer", card.name)
		}
	}
}

// Until the floor is known, assume the channel is occupied. Being wrong in that
// direction costs a second of delay; being wrong the other way transmits over
// somebody.
func TestUnknownFloorMeansBusy(t *testing.T) {
	s := newSquelch()
	if !s.busy(0) {
		t.Fatal("an unmeasured squelch must report busy")
	}
	feed(s, 0.001, squelchMinSamples-1)
	if !s.busy(0) {
		t.Fatal("still busy until enough has been heard")
	}
	feed(s, 0.001, 2)
	if s.busy(0.001) {
		t.Fatal("once measured, the floor itself must not read busy")
	}
}

// A percentile, not a mean: traffic arriving mid-measurement must not drag the
// floor up, because that is exactly when calibration happens on a live channel.
func TestTrafficDuringCalibrationDoesNotRaiseTheFloor(t *testing.T) {
	quiet := newSquelch()
	feed(quiet, 0.001, 100)
	quietFloor, _, _ := quiet.state()

	busyish := newSquelch()
	feed(busyish, 0.001, 70)
	feed(busyish, 0.5, 30) // a third of the window is someone transmitting
	noisyFloor, _, _ := busyish.state()

	if noisyFloor > quietFloor*2 {
		t.Fatalf("floor moved from %.5f to %.5f — traffic contaminated the estimate",
			quietFloor, noisyFloor)
	}
	if busyish.busy(0.001) {
		t.Fatal("the quiet level should still read clear after traffic passed through")
	}
}

// A digitally silent input must not produce a zero threshold, which would read
// as permanently busy.
func TestSilentInputDoesNotWedgeBusy(t *testing.T) {
	s := newSquelch()
	feed(s, 0, squelchMinSamples*2)
	floor, threshold, ready := s.state()
	if !ready || floor <= 0 || threshold <= 0 {
		t.Fatalf("silent input gave floor=%g threshold=%g ready=%v; all must be positive", floor, threshold, ready)
	}
	if s.busy(0) {
		t.Fatal("silence must not read as a busy channel")
	}
}

// The margin should be the documented 6 dB above the floor.
func TestMarginIsSixDecibels(t *testing.T) {
	s := newSquelch()
	feed(s, 0.01, squelchMinSamples*2)
	floor, threshold, _ := s.state()
	got := 20 * math.Log10(threshold/floor)
	if math.Abs(got-squelchMarginDB) > 0.01 {
		t.Fatalf("margin = %.2f dB, want %.2f", got, squelchMarginDB)
	}
}

// The floor must follow the band getting noisier rather than staying anchored
// to whatever it heard at startup.
func TestFloorTracksChangingConditions(t *testing.T) {
	s := newSquelch()
	feed(s, 0.001, squelchWindow)
	if !s.busy(0.004) {
		t.Fatal("0.004 is 12 dB over a 0.001 floor and must read busy")
	}
	// The band comes alive; the floor rises.
	feed(s, 0.01, squelchWindow)
	if s.busy(0.004) {
		t.Fatal("after the floor rose to 0.01, 0.004 is beneath it and must read clear")
	}
}

// An explicit override disables measurement for operators who know their station.
func TestOverrideWins(t *testing.T) {
	s := newSquelch()
	s.override(0.05)
	if s.busy(0.04) {
		t.Error("below an overridden threshold must read clear")
	}
	if !s.busy(0.06) {
		t.Error("above an overridden threshold must read busy")
	}
}

func TestDBFS(t *testing.T) {
	if got := dBFS(1.0); math.Abs(got) > 0.001 {
		t.Errorf("full scale = %.3f dBFS, want 0", got)
	}
	if got := dBFS(0.1); math.Abs(got+20) > 0.001 {
		t.Errorf("0.1 = %.3f dBFS, want -20", got)
	}
	if !math.IsInf(dBFS(0), -1) {
		t.Error("silence should be negative infinity")
	}
}
