package ofdm

import "testing"

// The ladder's contract: the constructed mode is a ceiling, BPSK-1/2 is the
// floor, and the payload capacity never moves when the mode does — a cap
// that shrank mid-session would strand frames already accepted at the old
// size, and one that grew would build frames the operator's -blocks choice
// never authorised.
func TestModeLadderStepsWithinBounds(t *testing.T) {
	w, err := NewWaveform("QAM16-1/2")
	if err != nil {
		t.Fatal(err)
	}
	cap0 := w.MaxPayload()

	downs := 0
	for w.StepDown() {
		downs++
	}
	if downs != 3 || w.TxMode() != "BPSK-1/2" {
		t.Fatalf("descended %d rungs to %s; want 3 rungs to BPSK-1/2", downs, w.TxMode())
	}
	if w.StepDown() {
		t.Fatal("stepped below the floor")
	}
	if w.MaxPayload() != cap0 {
		t.Fatalf("MaxPayload moved from %d to %d with the mode", cap0, w.MaxPayload())
	}

	// Airtime for the same payload must shrink with every step back up —
	// that monotonicity is what makes StepUp always safe under a transmit
	// budget while StepDown needs a guard.
	prev := w.FrameDuration(cap0)
	ups := 0
	for w.StepUp() {
		ups++
		d := w.FrameDuration(cap0)
		if d >= prev {
			t.Fatalf("FrameDuration did not shrink stepping up to %s: %v -> %v",
				w.TxMode(), prev, d)
		}
		prev = d
	}
	if ups != 3 || w.TxMode() != "QAM16-1/2" {
		t.Fatalf("climbed %d rungs to %s; want back to the QAM16-1/2 ceiling and no further",
			ups, w.TxMode())
	}
	if w.StepUp() {
		t.Fatal("stepped above the mode the operator configured")
	}
}
