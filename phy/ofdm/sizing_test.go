package ofdm

import (
	"testing"
	"time"
)

// Frame size against the mode ladder: what it costs to be wrong about it in
// either direction, and that the preference moves while the hard limit does
// not.

// What does it cost to size frames for a rung other than the one being used?
//
// Block count is chosen when the waveform is built and does not follow the
// ladder, so a step down keeps the frame's size in bytes and multiplies its
// airtime by the ratio of bits per cell. Measured end to end, that is what
// makes rate control lose to a well-chosen fixed mode.
//
// The tempting cheap fix is to size every frame for the bottom rung, so a step
// down cannot inflate anything. This says what that would cost at the top,
// which is the number the cheap fix has to be judged on. Pure arithmetic over
// FrameDuration — no channel, no radio.
func TestWhatFrameSizingCostsAcrossTheLadder(t *testing.T) {
	p := DataPort
	bottom := Modes[0] // BPSK-1/2

	t.Logf("%-11s %8s %8s   %10s %10s   %s", "mode", "blocks", "own", "sized own", "sized low", "cost")
	for _, m := range Modes {
		own, err := NewWaveformProfile(m.Name, p)
		if err != nil {
			t.Fatal(err)
		}
		low, err := NewWaveformProfile(m.Name, p)
		if err != nil {
			t.Fatal(err)
		}
		low.SetPayloadBlocks(bottom.BlocksFor(p))

		rate := func(w *Waveform) float64 {
			return float64(w.MaxPayload()) * 8 / w.FrameDuration(w.MaxPayload()).Seconds()
		}
		ownRate, lowRate := rate(own), rate(low)
		t.Logf("%-11s %8d %8d   %7.0f b/s %7.0f b/s   %+.0f%%",
			m.Name, m.BlocksFor(p), bottom.BlocksFor(p), ownRate, lowRate,
			100*(lowRate-ownRate)/ownRate)
	}

	// And the other direction: what a step down actually does today, keeping
	// the ceiling's block count.
	t.Log("")
	top := Modes[len(Modes)-2] // QAM64-3/4, the realistic ceiling
	for _, m := range Modes {
		w, err := NewWaveformProfile(m.Name, p)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(top.BlocksFor(p))
		t.Logf("%-11s at the ceiling's %d blocks: one frame is %v",
			m.Name, top.BlocksFor(p), w.FrameDuration(w.MaxPayload()).Round(time.Millisecond))
	}
}

// The preference follows the rung; the maximum does not move at all.
//
// Both halves matter. If the preference did not fall, a station at the bottom
// of the ladder would go on cutting frames sized for the top and each would
// take nine times its intended airtime. If the maximum fell with it, every
// chunk a sender had already numbered for an earlier, faster rung would become
// illegal the moment the channel got worse — and the sequence space is
// reserved up front precisely so a retransmission is never renumbered.
func TestPayloadHintFollowsTheModeButTheMaximumDoesNot(t *testing.T) {
	w, err := NewWaveformProfile("QAM64-3/4", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	top, topMax := w.PayloadHint()
	if top != topMax {
		t.Errorf("at its own mode the waveform prefers %d of a possible %d; "+
			"the block count was chosen for exactly this rung", top, topMax)
	}

	for w.StepDown() {
	}
	bottom, bottomMax := w.PayloadHint()
	if bottomMax != topMax {
		t.Errorf("the maximum moved from %d to %d down the ladder; chunks already "+
			"numbered at a faster rung would become illegal", topMax, bottomMax)
	}
	if bottom >= top {
		t.Errorf("at %s the waveform still prefers %d bytes, as much as at the "+
			"ceiling; frames would keep the ceiling's size and nine times its airtime",
			w.TxMode(), bottom)
	}

	// And the preference is a frame of roughly the intended length again.
	if d := w.FrameDuration(bottom); d > 2*time.Second {
		t.Errorf("the preferred frame at %s still lasts %v; blocks are meant to "+
			"keep it near a second", w.TxMode(), d.Round(time.Millisecond))
	}
}

// An operator who chose -blocks gets the number they chose.
func TestExplicitBlocksAreNotOverruledByTheLadder(t *testing.T) {
	w, err := NewWaveformProfile("QAM64-3/4", DataPort)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(32)
	for w.StepDown() {
	}
	preferred, maximum := w.PayloadHint()
	if preferred != maximum || maximum != 32*blockBytes {
		t.Errorf("after -blocks 32 the hint is %d/%d, want %d twice: the ladder "+
			"must not quietly resize a frame the operator sized",
			preferred, maximum, 32*blockBytes)
	}
}
