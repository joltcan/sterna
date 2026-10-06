package ofdm

import (
	"bytes"
	"testing"
)

// The floor tracker's whole-buffer percentile reintroduced the fault it was
// built to fix, one step removed: once a burst exceeded about nineteen times
// the leading quiet — the 1-in-20 signature of the fifth percentile — the
// observation landed inside the burst, the floor climbed into the signal, the
// gate's mask fragmented, and the fragment was consumed with the sync symbol
// in it. Measured before the fix: with half a second of leading quiet the
// cliff sat between 475404 and 481668 burst samples in both BPSK-1/2 and
// QPSK-1/2 — pinned to duration, not to mode or to any field width.
//
// These tests pin the invariant that removes the cliff: the floor learns only
// from blocks the gate itself considers quiet.

// A buffer that is nearly all burst must not raise the floor, however many
// times it is observed, as long as any genuinely quiet blocks remain in it.
func TestFloorIgnoresTheBurstHoweverLongItGrows(t *testing.T) {
	r := newReceiver(DataPort)

	quiet := make([]float64, 100)
	for i := range quiet {
		quiet[i] = 1.0
	}
	r.trackFloor(quiet, 1)
	initial := r.floor

	// 95% of the buffer far above threshold, 5% still quiet — the shape of a
	// long transmission after a short listen. Sorted ascending, as nextBurst
	// hands it over.
	mixed := make([]float64, 2000)
	for i := range mixed {
		if i < 100 {
			mixed[i] = 1.0
		} else {
			mixed[i] = 1e6
		}
	}
	for call := 0; call < 200; call++ {
		r.trackFloor(mixed, 1)
	}
	if r.floor > initial*2 {
		t.Fatalf("200 buffers of 95%% burst dragged the floor from %g to %g; "+
			"the gate threshold would now sit inside the signal", initial, r.floor)
	}
}

// The exclusion must not make the tracker deaf: a channel whose floor
// genuinely steps up beyond the threshold ratio — a squelch opening onto raw
// hiss, a gain change — leaves nothing below threshold ever again, and the
// tracker has to notice and follow, or the receiver is deaf until restart.
func TestFloorFollowsAGenuineStepUp(t *testing.T) {
	r := newReceiver(DataPort)

	quiet := make([]float64, 100)
	for i := range quiet {
		quiet[i] = 1.0
	}
	r.trackFloor(quiet, 1)
	initial := r.floor

	// Everything 100x the old floor, well beyond burstThreshold, forever.
	loud := make([]float64, 100)
	for i := range loud {
		loud[i] = 100.0
	}

	// Before the deaf limit the floor must hold: this is indistinguishable
	// from a transmission that filled the buffer.
	for call := 0; call < floorDeafAfter-1; call++ {
		r.trackFloor(loud, 1)
	}
	if r.floor > initial*1.01 {
		t.Fatalf("the floor rose to %g during what could still be a burst", r.floor)
	}

	// Past it, the tracker must start believing the channel again.
	for call := 0; call < 300; call++ {
		r.trackFloor(loud, 1)
	}
	if r.floor < initial*20 {
		t.Fatalf("floor is %g after 300 all-loud buffers beyond the deaf limit; "+
			"want it following the channel toward 100x, or the receiver is deaf "+
			"on any channel whose noise floor stepped up", r.floor)
	}
}

// The end-to-end case the cliff broke: a long frame arriving after a short
// quiet. 96 blocks of QPSK-1/2 is ~14 s of airtime against half a second of
// leading quiet — a ratio of 28, far beyond the old 19-20x cliff — and it has
// to decode byte-exact.
func TestLongFrameAfterShortQuietDecodes(t *testing.T) {
	if testing.Short() {
		t.Skip("14 s of audio through the demodulator")
	}
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(96)
	sent := payload(w.MaxPayload(), 7)
	burst, err := w.Modulate(sent)
	if err != nil {
		t.Fatal(err)
	}
	noise := newFloorNoise(w, t)

	lead := sampleRate / 2
	var stream []int16
	stream = append(stream, noise(lead)...)
	bed := noise(len(burst))
	for i, s := range burst {
		stream = append(stream, s+bed[i])
	}
	stream = append(stream, noise(sampleRate/2)...)

	rx := w.NewRx()
	frames := feed(rx, stream, 4800)
	for _, f := range frames {
		if bytes.Equal(f, sent) {
			return
		}
	}
	t.Fatalf("a %d-sample frame after %d samples of quiet delivered %d frames, "+
		"none byte-exact; the floor tracker has learned from the burst again",
		len(burst), lead, len(frames))
}

// A genuinely quieter channel is still believed fast — but per call the fall
// is capped, so a couple of glitch blocks that survive the plausibility
// screen dent the floor 6 dB instead of collapsing it. The dent heals in
// seconds; the collapse took the deaf-recovery path a minute and a half.
func TestFloorFallsQuicklyButNotInOneStep(t *testing.T) {
	r := newReceiver(DataPort)
	r.learned = true
	r.floor = 300.0

	// Twenty plausible near-silent blocks among ordinary noise: enough to
	// put the quiet percentile inside them.
	mixed := make([]float64, 45)
	for i := range mixed {
		if i < 20 {
			mixed[i] = 1.0
		} else {
			mixed[i] = 341.0
		}
	}
	r.trackFloor(mixed, 1)
	if want := 300.0 / floorFallMax; r.floor != want {
		t.Fatalf("one call dropped the floor from 300 to %g, want the fall capped at %g", r.floor, want)
	}
	for i := 0; i < 6; i++ {
		r.trackFloor(mixed, 1)
	}
	if r.floor > 1.01 {
		t.Fatalf("after seven calls of genuine quiet the floor is %g; capping the fall must not stop it from arriving", r.floor)
	}
}

// Glitch blocks that persist in the window — a frozen scan point retains
// them for as long as a pending burst grows — must not walk the floor down
// call after call. The fall cap alone only slows that walk; refusing to
// learn from implausibly quiet blocks stops it. One 100 ms dropout is
// eighteen such blocks, and the floor collapse it caused on the bench turned
// the channel's own noise into an eternal pending burst.
func TestPersistentGlitchBlocksCannotWalkTheFloorDown(t *testing.T) {
	r := newReceiver(DataPort)
	r.learned = true
	r.floor = 300.0

	// Eighteen retained ringing blocks far below any physical capture floor,
	// among ordinary channel noise — sorted, as trackFloor receives it.
	mixed := make([]float64, 45)
	for i := range mixed {
		if i < 18 {
			mixed[i] = 0.001
		} else {
			mixed[i] = 341.0
		}
	}
	for call := 0; call < 40; call++ {
		r.trackFloor(mixed, 1)
	}
	if r.floor < 100 {
		t.Fatalf("forty windows of retained glitch blocks walked the floor from 300 to %g; "+
			"the tracker is learning from blocks nothing physical can produce", r.floor)
	}
}
