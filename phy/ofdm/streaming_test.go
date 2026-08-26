package ofdm

import (
	"bytes"
	"math/rand"
	"testing"

	"sterna/channel"
)

// A receiver used to learn that a transmission had ended only by watching the
// silence after it — a median 1.3 s of doing nothing per exchange, measured
// on the bench (sterna-turnaround-latency-2026-08-19), on top of the 0.2 s
// the decode itself needs. These tests pin the streaming contract that
// removed it: frames decode while the burst is still arriving, an incomplete
// frame is never consumed, and nothing changes when silence does follow.

// streamOf builds lead-in floor, n frames separated by gapMs of
// quieted-carrier residual, and trailMs of quiet after the last frame,
// through a quiet channel. It returns the stream and the sample index at
// which each frame's own audio ends.
//
// trailMs exists because "no trailing audio at all" is not a physical
// situation: a capture device delivers samples forever, silence included,
// and the last symbol's demod windows plus the channel's own group delay
// need the samples that follow the symbol to exist. What the streaming path
// removes is the SILENCE-OBSERVATION wait (~1.3 s measured); one chunk of
// following audio is the floor set by physics, not by the gate.
func streamOf(t *testing.T, w *Waveform, n, gapMs, trailMs int) ([]int16, [][]byte, []int) {
	t.Helper()
	rng := rand.New(rand.NewSource(9))
	lead := make([]int16, 96000)
	stream := append([]int16{}, lead...)
	want := make([][]byte, n)
	ends := make([]int, n)
	for i := range want {
		want[i] = bytes.Repeat([]byte{byte(0x41 + i)}, min(200, w.MaxPayload()))
		pcm, err := w.Modulate(want[i])
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, pcm...)
		ends[i] = len(stream)
		if i < n-1 {
			// The inter-frame residual must sit well ABOVE the gate's
			// threshold, as a real radio's quieted carrier does above a
			// squelch-closed floor, so the whole key-up fuses into ONE
			// region — the bench condition this machinery exists for. A
			// residual under the test channel's own noise floor lets the
			// gaps split the burst into per-frame regions, and then even
			// the old silence-observing gate looks prompt and the tests
			// prove nothing; that is exactly how the first version of this
			// file failed to catch a no-streaming mutation.
			var pk float64
			for _, v := range pcm {
				if a := float64(v); a > pk {
					pk = a
				}
			}
			gap := make([]int16, 48*gapMs)
			for j := range gap {
				gap[j] = int16(rng.NormFloat64() * pk / 8)
			}
			stream = append(stream, gap...)
		}
	}
	stream = append(stream, make([]int16, 48*trailMs)...)
	return channel.New(quietChannel(), 48000).Apply(stream), want, ends
}

// The headline contract: each frame comes out shortly after its own audio
// has arrived — not after the burst's, and not after an observed quiet. The
// old gate could not produce this at all: a run of energy reaching the end
// of arrived audio was by definition not yet a burst, so every frame of a
// group waited for the group, and the group waited for the silence.
func TestFramesDecodeWhileTheBurstIsStillArriving(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	// 200 ms of following audio: two capture chunks, which is the latency
	// floor physics sets. The old gate needed ~1.3 s of OBSERVED QUIET on
	// top of this; if this test fails with the trail present, that wait is
	// back.
	full, want, ends := streamOf(t, w, 3, 50, 200)

	rx := w.NewRx()
	emerged := make([]int, 0, 3) // samples fed when each frame appeared
	var got [][]byte
	for lo := 0; lo < len(full); lo += 4800 {
		out := rx.Process(full[lo:min(lo+4800, len(full))])
		for range out {
			emerged = append(emerged, min(lo+4800, len(full)))
		}
		got = append(got, out...)
	}
	if len(got) != 3 {
		t.Fatalf("decoded %d of 3 frames given only 200 ms of following "+
			"audio; the receiver still needs to observe quiet to believe a "+
			"transmission ended", len(got))
	}
	for i, p := range got {
		if !bytes.Equal(p, want[i]) {
			t.Fatalf("frame %d decoded wrong or out of order", i)
		}
	}
	// "Shortly after its own audio": the frame's stated end, the demod's two
	// symbols of slack, the retry appointment's chunk granularity, and one
	// chunk of margin. Generous, and still a fraction of the ~1.3 s the
	// silence wait cost — the property is that latency scales with the
	// frame, not with the burst.
	slack := 2*symLen + 3*4800 // demod windows + channel delay + chunking
	for i, at := range emerged {
		if at > ends[i]+slack {
			t.Errorf("frame %d emerged after %d samples, %d past its own end "+
				"(%d) — that is waiting for the burst, not for the frame",
				i, at, at-ends[i], ends[i])
		}
	}
}

// The scar this feature must not reopen: a frame that has merely not
// finished arriving is not failed, not consumed, and not counted against the
// receiver's diagnostics — and it decodes, whole, when the rest of it turns
// up. The old gate's refusal to touch pending regions existed exactly to
// protect this; the streaming path has to provide the same guarantee by
// consuming only what actually decoded.
func TestAnIncompleteFrameIsNeverConsumed(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	full, want, _ := streamOf(t, w, 1, 0, 200)
	cut := 96000 + (len(full)-96000-9600)*3/5 // mid-frame, well past the header

	rx := w.NewRx()
	var got [][]byte
	for lo := 0; lo < cut; lo += 4800 {
		got = append(got, rx.Process(full[lo:min(lo+4800, cut)])...)
	}
	if len(got) != 0 {
		t.Fatalf("three fifths of a frame decoded as %d frames", len(got))
	}
	if n := rx.Undecoded(); n != 0 {
		t.Fatalf("a frame that has not finished arriving was counted as %d "+
			"undecoded; 'not yet' is not a decode failure and the diagnostic "+
			"must not say it is", n)
	}
	for lo := cut; lo < len(full); lo += 4800 {
		got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
	}
	if len(got) != 1 || !bytes.Equal(got[0], want[0]) {
		t.Fatalf("the frame did not decode once complete (got %d frames); "+
			"the pending scan consumed audio it had no right to", len(got))
	}
}

// And when silence does follow, the result is exactly what the settled path
// always produced — same frames, same order. Streaming adds an earlier
// opportunity to decode, never a different outcome.
func TestStreamingChangesNothingWhenSilenceFollows(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	full, want, _ := streamOf(t, w, 3, 50, 2000)

	rx := w.NewRx()
	var got [][]byte
	for lo := 0; lo < len(full); lo += 4800 {
		got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
	}
	if len(got) != 3 {
		t.Fatalf("decoded %d of 3 with trailing silence present", len(got))
	}
	for i, p := range got {
		if !bytes.Equal(p, want[i]) {
			t.Fatalf("frame %d wrong with trailing silence present", i)
		}
	}
}
