package ofdm

import "testing"

// TxModeIndex and ModeIndex must agree with the ladder the stepper walks, since
// a caller uses them to decide whether its transmit rung is above another. A
// drift between the two orders would cap acknowledgements to the wrong rung.
func TestModeIndexTracksTheLadder(t *testing.T) {
	w, err := NewWaveform("QAM64-3/4")
	if err != nil {
		t.Fatal(err)
	}
	// The constructed rung reports its own index, and that index names it back.
	if i, ok := w.ModeIndex(w.TxMode()); !ok || i != w.TxModeIndex() {
		t.Fatalf("ModeIndex(%q)=%d,%v but TxModeIndex()=%d", w.TxMode(), i, ok, w.TxModeIndex())
	}
	// Stepping down lowers the index by one each rung, and index 0 is the floor.
	for w.TxModeIndex() > 0 {
		before := w.TxModeIndex()
		if !w.StepDown() {
			t.Fatalf("StepDown refused above the floor at index %d", before)
		}
		if w.TxModeIndex() != before-1 {
			t.Fatalf("StepDown moved the index %d->%d, want one rung", before, w.TxModeIndex())
		}
		if i, ok := w.ModeIndex(w.TxMode()); !ok || i != w.TxModeIndex() {
			t.Fatalf("after step, ModeIndex(%q)=%d but TxModeIndex()=%d", w.TxMode(), i, w.TxModeIndex())
		}
	}
	// A name no rung carries caps nothing rather than capping wrongly.
	if _, ok := w.ModeIndex("NOT-A-MODE"); ok {
		t.Error("ModeIndex accepted a name no rung carries")
	}
	// Index 0 is the most robust rung.
	if Modes[0].Name != "BPSK-1/2" {
		t.Errorf("index 0 is %q, expected the most robust rung BPSK-1/2", Modes[0].Name)
	}
}
