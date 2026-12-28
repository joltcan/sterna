package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"
)

// A header whose frame never arrives must not stop the receiver hearing the
// frames that do. Today it does, for as long as the header says its frame
// lasts, which is why this test runs only when asked.
//
// A pending scan that reads a header for a frame still arriving makes an
// appointment for the frame's stated end (pendingNeed), and nextBurst does
// not offer the region again until that sample has come. In a region that
// settles the appointment ends with the region. Under an open squelch the
// region never settles, and a header can state up to 4095 octets: 37 s in
// BPSK-1/2 on dataport. If the sender's carrier goes a second in, or the
// header was one that passed its CRC by chance in hiss (the appointment's
// length is then chance too), nothing behind it is looked at until the
// appointment is met, and the scan that comes then has lost what the buffer
// no longer holds.
//
// Measured by the audit of 2026-12-27 and again at 14845bc, on the scene
// below run for 60 s (a cut 128-block header at 4.05 s, thirteen QPSK-1/2
// frames of forty octets every 4 s from 6 s, 100 ms chunks): without the cut
// header each frame is delivered 0.4 s after it starts; with it the frames
// sent at 10 to 38 s all come out together at 41.1 s and the one sent at 6 s
// never does. An acknowledgement 30 s late is a transfer that has already
// timed out. A frame of the default size is about a second, so an honest
// cut costs about that; the long wait needs SetPayloadBlocks at the sender,
// a header sent on purpose, or the chance pass.
//
// TestAFrameCutOffByReturningHissIsCountedOnceAndNotWaitedFor is the case
// that is handled: there the hiss returns louder than the frame, the header
// is read in a stretch under it, and the appointment is dropped because the
// stretch ends. Here the cut frame stands over the hiss and nothing ends.
//
// Not fixed with the test, on purpose. The appointment is what keeps a
// growing region from being read again on every chunk
// (TestAnEndlessBurstStaysAffordable), so the remedy is a choice: go on
// scanning the audio behind an unmet appointment, bound an appointment by
// what has been heard since it was made, or drop it when the level the
// header was read at has gone. Whichever is chosen can delete the gate.
func TestAHeaderWhoseFrameNeverComesDoesNotDeafenTheScan(t *testing.T) {
	if os.Getenv("STERNA_STALLEDHEADER") == "" {
		t.Skip("known failure, measured 2026-12-28 at 14845bc: after a 128-block BPSK-1/2 header cut off a second in, " +
			"under an open squelch, none of the five frames of the next 10 s is delivered while it could matter " +
			"(the receiver waits 37 s for the frame the header describes); STERNA_STALLEDHEADER=1 runs the measurement")
	}
	long, err := NewWaveform("BPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	long.SetPayloadBlocks(maxFrameBlocks)
	cut, err := long.Modulate(payload(maxFrameBytes, 1))
	if err != nil {
		t.Fatal(err)
	}
	if d := long.FrameDuration(maxFrameBytes).Seconds(); d < 30 {
		t.Fatalf("the long frame lasts %.1f s; this test needs one far longer than the scene", d)
	}
	short, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	const chunk = 4800
	for _, withHeader := range []bool{false, true} {
		// The interface's silence, then hiss at -35 dBFS for good: one
		// region that never settles. Frames stand 10 dB over the hiss.
		rng := rand.New(rand.NewSource(3))
		air := append(make([]int16, 4*sampleRate), levelAt(rng, 13*sampleRate, -35)...)
		add := func(at int, frame []int16) int {
			for i, v := range frame {
				air[at+i] += v / 2
			}
			return at + len(frame)
		}
		if withHeader {
			add(4*sampleRate+2400, cut[:sampleRate])
		}
		var want [][]byte
		var ends []int
		for s := 6; s <= 14; s += 2 {
			p := append([]byte{byte(s)}, payload(39, 2)...)
			frame, err := short.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, p)
			ends = append(ends, add(s*sampleRate, frame))
		}
		rx := short.NewRx()
		var got [][]byte
		var at []int
		for i := 0; i < len(air); i += chunk {
			for _, f := range rx.Process(air[i : i+chunk]) {
				got = append(got, f)
				at = append(at, i+chunk)
			}
		}
		what := "open-squelch hiss and five frames 2 s apart"
		if withHeader {
			what += fmt.Sprintf(", behind a header for a %.0f s frame cut off after 1 s",
				long.FrameDuration(maxFrameBytes).Seconds())
		}
		late := 0.0
		for i := range got {
			for j := range want {
				if bytes.Equal(got[i], want[j]) {
					late = math.Max(late, float64(at[i]-ends[j])/sampleRate)
				}
			}
		}
		t.Logf("%s: %d of %d delivered, the latest %.1f s after its end; Undecoded %d", what, len(got), len(want), late, rx.Undecoded())
		if !withHeader && (inOrder(got, want) != len(want) || len(got) != len(want)) {
			t.Fatalf("%s: %d frames delivered; the scene shows nothing if it does not decode by itself", what, len(got))
		}
		if inOrder(got, want) != len(want) || len(got) != len(want) {
			t.Errorf("%s: %d frames delivered, %d of the %d sent in order", what, len(got), inOrder(got, want), len(want))
		}
		if late > 1 {
			t.Errorf("%s: a frame came out %.1f s after it ended, want every one within a second", what, late)
		}
	}
}
