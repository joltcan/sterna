package radio

import (
	"context"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// Through a running radio: a keyup that begins half a millisecond before a
// chunk ends raises the busy edge on that chunk.
//
// TestCarrierSenseHearsAKeyupThatStartsAtTheEndOfAChunk shows why the two
// levels differ, on a squelch and a meter of its own; it passes whichever of
// them the capture loop hands to carrier sense. This one is the guard on the
// capture loop: the device ends its stream with the chunk the keyup begins
// in, so there is no later chunk in which a carrier sense that read the
// click-free peak could catch up, and the last edge it reports is the answer.
func TestTheBusyEdgeRisesOnTheChunkAKeyupBeginsIn(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(7))
	var chunks [][]int16
	// Twice what the squelch needs before it trusts a floor.
	for c := 0; c < 2*squelchMinSamples; c++ {
		chunks = append(chunks, hissChunk(rng))
	}
	keyed := hissChunk(rng)
	from := len(keyed) - clickSamples/2
	for i := from; i < len(keyed); i++ {
		keyed[i] += int16(16000 * math.Sin(2*math.Pi*1500*float64(i-from)/audio.SampleRate))
	}
	chunks = append(chunks, keyed)

	r := New(DefaultConfig(), closingDevice{chunks: chunks}, &recordingKeyer{}, w, nil)
	// Called from the capture loop alone, and read once that loop has closed
	// Frames.
	var edges []bool
	r.SetBusyHandler(func(busy bool) { edges = append(edges, busy) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for range r.Frames() {
	}
	// Busy while the floor is being learned, clear once it is, and busy again
	// on the last chunk: three edges and no more.
	if len(edges) < 2 || !edges[0] || edges[1] {
		t.Fatalf("the idle channel was not learned and read clear before the keyup, so this shows "+
			"nothing: edges %v", edges)
	}
	if len(edges) == 2 {
		t.Fatalf("no busy edge on the chunk a keyup begins in, half a millisecond before its end: "+
			"edges %v. Carrier sense reads the sample peak so that it hears this chunk; the click-free "+
			"peak hears the transmission a reading later (see the comment where the capture loop reads "+
			"its level)", edges)
	}
	if len(edges) != 3 || !edges[2] {
		t.Fatalf("the hiss before the keyup did not stay clear, so the last edge is not the keyup's: "+
			"edges %v", edges)
	}
	if !r.Busy() {
		t.Errorf("Busy() is false after the chunk a keyup begins in")
	}
}
