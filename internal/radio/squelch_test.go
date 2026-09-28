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
	// The band comes alive; the floor rises. (0.004 is a departure under the
	// new floor now, and reads busy: see TestAQuietedCarrierReadsBusyAndTheMuteClear.)
	feed(s, 0.01, squelchWindow)
	if s.busy(0.015) {
		t.Fatal("after the floor rose to 0.01, 0.015 is within its margin and must read clear")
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

// ...and keeps winning once the capture loop starts feeding readings, which it
// does whether or not the threshold was configured. The override used to hold
// for squelchMinSamples readings — two seconds — after which the first
// recompute replaced it with a measured floor, so traffic arriving then was
// learned as silence: 0.5 heard against a configured 0.01 put the threshold
// near 1.0, and carrier sense read clear underneath a signal.
func TestOverrideSurvivesObservation(t *testing.T) {
	s := newSquelch()
	s.override(0.01)

	// Loud for a whole window, then quiet for another: enough to trigger a
	// recompute and a re-baseline in both directions if either still ran.
	feed(s, 0.5, squelchWindow)
	if !s.busy(0.5) {
		_, threshold, _ := s.state()
		t.Fatalf("after %d readings the overridden threshold of 0.01 had become "+
			"%.4f, and 0.5 reads clear", squelchWindow, threshold)
	}
	feed(s, 0.0001, squelchWindow)
	floor, threshold, ready := s.state()
	if !ready || threshold != 0.01 {
		t.Fatalf("after quiet readings the threshold is %.5f (ready=%v), want the "+
			"overridden 0.01", threshold, ready)
	}
	if want := 0.01 / math.Pow(10, squelchMarginDB/20); math.Abs(floor-want) > 1e-12 {
		t.Errorf("floor = %.6f, want %.6f derived from the override", floor, want)
	}
	if s.busy(0.009) || !s.busy(0.011) {
		t.Error("busy no longer answers from the overridden threshold")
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

// The floor must not follow a signal downward and stay there.
//
// On an FM receiver with the squelch open a signal makes the channel QUIETER —
// capture replaces the hiss — so the level departs downward and a floor taken
// as the quiet end of the distribution learns the signal and calls it silence.
// Measured on the air: a station heard several transmissions, its floor
// followed them to -47 dBFS, and it then read its own unchanged -22.8 dBFS
// hiss as busy and refused to key. The call failed with "channel busy for 30s"
// having never transmitted.
func TestFloorRecoversAfterCaptureQuietensTheChannel(t *testing.T) {
	s := newSquelch()
	const hiss = 0.072 // about -22.8 dBFS

	for i := 0; i < squelchWindow; i++ {
		s.observe(hiss)
	}
	if s.busy(hiss) {
		t.Fatal("an idle channel reads busy against its own hiss")
	}

	// A run of captured signal: much quieter than the hiss it replaced.
	const captured = 0.005 // about -46 dBFS
	for i := 0; i < 80; i++ {
		s.observe(captured)
	}
	// ...and then the hiss returns, and stays. It used to take the re-baseline
	// run — about three seconds — to recover rather than the full minute the
	// reservoir would need to age out on its own; now the captured signal is
	// a departure, kept out of the reservoir, and there is nothing to recover
	// from. Either way a connect attempt, which gives up in thirty, keys.
	for i := 0; i < squelchRebaseline+squelchMinSamples+5; i++ {
		s.observe(hiss)
	}

	if s.busy(hiss) {
		floor, threshold, _ := s.state()
		t.Errorf("after capture the floor is %.5f and the threshold %.5f, so the "+
			"station's own idle hiss of %.5f still reads busy: it will refuse to "+
			"transmit until the reservoir ages out", floor, threshold, hiss)
	}
}

// ...and the same in the other direction, because a level that rises and stays
// is also the channel changing rather than traffic crossing it.
func TestFloorRecoversAfterTheLevelIsTurnedUp(t *testing.T) {
	s := newSquelch()
	const quiet = 0.005
	for i := 0; i < squelchWindow; i++ {
		s.observe(quiet)
	}
	const louder = 0.072
	for i := 0; i < squelchRebaseline+squelchMinSamples+5; i++ {
		s.observe(louder)
	}
	if s.busy(louder) {
		t.Errorf("a channel whose level was turned up still reads permanently busy " +
			"against its own new floor")
	}
}

// The guard that matters: traffic crossing the channel must still register as
// busy. A re-baseline that fired on every passing signal would leave carrier
// sense deaf, which is how a new mode becomes unwelcome on a shared channel.
func TestBriefTrafficStillReadsBusy(t *testing.T) {
	s := newSquelch()
	const quiet = 0.005
	for i := 0; i < squelchWindow; i++ {
		s.observe(quiet)
	}
	loud := quiet * 20
	for i := 0; i < squelchRebaseline/3; i++ {
		if !s.busy(loud) {
			t.Fatalf("a signal %0.f dB over the floor did not read busy on reading %d",
				20*math.Log10(20.0), i)
		}
		s.observe(loud)
	}
}
