package ofdm

import (
	"bytes"
	"math/rand"
	"testing"
	"time"

	"github.com/joltcan/sterna/channel"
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

// Streaming decode must not make the pathological case expensive.
//
// The gate's worst input is a burst that never ends: loud hiss above a
// mislearned floor, which produced a ninety-second "transmission" on the
// bench and is why pendingBurstMax exists. The old gate paid nothing for it,
// because it never decoded a region that was still arriving. The streaming
// path does decode them, and the first version of it rescanned from the
// burst's energy start every time the burst grew — thirty seconds of hiss
// went from 118x real time to 1.0x. A receiver that only just keeps up on a
// laptop drops audio on a Pi, and what it drops is the next real
// transmission.
//
// This is a cost test, so it asserts a floor well under what was measured
// (about 30x) rather than a number that will flake on a loaded machine. It
// also pins the diagnostic: one endless burst is ONE burst, however many
// times it is re-offered, or the counter built to tell the three kinds of
// deafness apart becomes a decode-attempt counter instead.
func TestAnEndlessBurstStaysAffordable(t *testing.T) {
	if testing.Short() {
		t.Skip("cost test")
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	rng := rand.New(rand.NewSource(3))

	// A floor learned from near-silence, then steady loud hiss: the gate
	// then reads the hiss as one burst that never completes.
	quiet := make([]int16, 4800)
	for i := 0; i < 20; i++ {
		for j := range quiet {
			quiet[j] = int16(rng.Intn(6) - 3)
		}
		rx.Process(quiet)
	}
	const secs = 30
	loud := make([]int16, 4800)
	start := time.Now()
	for i := 0; i < secs*10; i++ {
		for j := range loud {
			loud[j] = int16(rng.NormFloat64() * 3000)
		}
		rx.Process(loud)
	}
	rate := float64(secs) / time.Since(start).Seconds()

	// Only the cost half is meaningless under the race detector; the burst
	// counter below is exact and is checked either way.
	if rate < 8 && !raceEnabled {
		t.Errorf("%d s of an endless burst decoded at only %.1fx real time; "+
			"the scan is growing with the burst instead of covering only "+
			"audio it has not seen", secs, rate)
	}
	if n := rx.Bursts(); n > 2 {
		t.Errorf("one endless burst counted as %d bursts; re-offers of a "+
			"growing region are the same burst, and the counter has to stay "+
			"a deafness diagnostic rather than an attempt tally", n)
	}
}

// The diagnostic must not fire on speculation.
//
// A pending scan runs on the settled prefix of a burst that is still
// arriving. A payload failure there means "not yet" — the region will be
// scanned again, with different bounds, and the frame normally decodes. But
// the header was counted the moment it decoded, so a frame that succeeded on
// the second look had its header counted twice against one frame, and
// Undecoded (hdr - frames) reported the one signature it exists to name:
// headers decoding while payloads do not, which is the mic-path failure.
// A healthy receiver accusing its own audio chain.
//
// Found by replaying the six recorded on-air captures against 5ecb747. Frame
// yield was identical on every one and the payloads byte-identical, and
// Undecoded still rose — 0->2, 2->5, 5->7 — with every unit of the increase
// a speculative attempt and the settled-region count unchanged.
//
// The reproduction needs two things the clean bench does not have, which is
// why the first version of this test passed against the unfixed decoder:
// the bench hosts' ~1000 ppm capture pacing, so a frame's decode depends on
// which bounds it is tried with, and a short chunk landing just past the end
// of the transmission, which is what makes the second look differ from the
// first. Both are ordinary on air. Holds from 25 dB SNR down to 7.
func TestASpeculativeAttemptIsNotAnUndecodedFrame(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	full, want, ends := streamPaced(t, w, 2, 50, 300, -1000)
	// A short chunk ending just past the last frame: the capture path
	// delivering a partial read at the moment the transmitter stops.
	cut := ends[len(ends)-1] + symLen/4

	rx := w.NewRx()
	var got [][]byte
	for lo := 0; lo < cut; lo += 4800 {
		got = append(got, rx.Process(full[lo:min(lo+4800, cut)])...)
	}
	for lo := cut; lo < len(full); lo += 4800 {
		got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
	}
	if len(got) != 2 {
		t.Fatalf("decoded %d of 2 frames; the construction no longer "+
			"exercises the retry it was built for", len(got))
	}
	for i, p := range got {
		if !bytes.Equal(p, want[i]) {
			t.Fatalf("frame %d decoded wrong or out of order", i)
		}
	}
	// Both frames decoded, so nothing failed. Anything here is speculation
	// being counted as evidence.
	if n := rx.Undecoded(); n != 0 {
		t.Errorf("two frames decoded cleanly and Undecoded reports %d; a "+
			"retry on a growing burst is being counted as a payload failure, "+
			"which is the mic-path signature on a healthy receiver", n)
	}
}

// streamPaced is streamOf with the capture-clock offset the bench hosts
// actually impose (~1000 ppm; see the wander tests). The pacing is what
// makes a frame's decode depend on the bounds it is tried with, and so is
// what makes a retry differ from the attempt before it.
func streamPaced(t *testing.T, w *Waveform, n, gapMs, trailMs int, ppm float64) ([]int16, [][]byte, []int) {
	t.Helper()
	rng := rand.New(rand.NewSource(9))
	stream := make([]int16, 96000)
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
	cfg := quietChannel()
	cfg.ClockPPM = ppm
	return channel.New(cfg, 48000).Apply(stream), want, ends
}
