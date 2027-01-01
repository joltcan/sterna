package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// A header whose frame never arrives must not stop the receiver hearing the
// frames that do.
//
// Until 2026-12-28 it did, for as long as the header said its frame lasted.
// A pending scan that reads a header for a frame still arriving makes an
// appointment for the frame's stated end, and the next look was offered
// nothing until that sample had come. In a region that settles the wait
// ended with the region. Under an open squelch the region never settles,
// and a header can state up to 4095 octets: 37 s in BPSK-1/2 on dataport. If
// the sender's carrier went a second in, or the header was one that passed
// its CRC by chance in hiss (the appointment's length is then chance too),
// nothing behind it was looked at until the appointment was met, and the
// scan that came then had lost what the buffer no longer held.
//
// Measured by the audit of 2026-12-27 and again at 05108a3, on the scene
// below run for 60 s (a cut 128-block header at 4.05 s, thirteen QPSK-1/2
// frames of forty octets every 4 s from 6 s, 100 ms chunks): without the cut
// header each frame is delivered 0.4 s after it starts; with it the frames
// sent at 10 to 38 s all came out together at 41.1 s and the one sent at 6 s
// never did. An acknowledgement 30 s late is a transfer that has already
// timed out. A frame of the default size is about a second, so an honest
// cut cost about that; the long wait needed SetPayloadBlocks at the sender,
// a header sent on purpose, or the chance pass. On this scene at cfa4e67: 5
// of 5 without the cut header and 0 of 5 behind it.
//
// TestAFrameCutOffByReturningHissIsCountedOnceAndNotWaitedFor is the case
// that was handled already: there the hiss returns louder than the frame,
// the header is read in a stretch under it, and the appointment is dropped
// because the stretch ends. Here the cut frame stands over the hiss and
// nothing ends.
//
// The remedy chosen of the three this comment used to list: go on scanning
// the audio behind an appointment, but only while the frame it is for is
// not heard arriving, so that the appointment still keeps a growing region
// from being read again on every chunk while a real frame fills it
// (TestAnEndlessBurstStaysAffordable). See appointment. The cut frame is a
// frame whose header was read and whose payload never came, and is counted
// as one, once.
func TestAHeaderWhoseFrameNeverComesDoesNotDeafenTheScan(t *testing.T) {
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
		if wantUndecoded := map[bool]int{false: 0, true: 1}[withHeader]; rx.Undecoded() != wantUndecoded {
			t.Errorf("%s: Undecoded %d, want %d", what, rx.Undecoded(), wantUndecoded)
		}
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
