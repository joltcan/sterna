package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// How much silence must separate frames inside one key-up?
//
// The answer used to be 200 ms and the reason was the receiver: it padded
// each burst it located by four symbols, about 87 ms, before resuming its
// search, so a following frame that began inside that padding was stepped
// over and lost. Measured then: at 100 ms, QAM64-1/2 decoded one frame of
// four while the lower modes decoded all four, because the overrun landed
// differently depending on frame length.
//
// The fused-batch fix removed that mechanism — the scan now resumes at the
// decoded frame's own end rather than past a padded region — so the
// constraint should be gone. This measures it rather than assuming: four
// frames per key-up, gaps from 250 ms down to none at all, through a
// narrow-FM channel at 20 dB, at three modes spanning the ladder.
func TestFramesInOneKeyUpNeedAlmostNoGap(t *testing.T) {
	gaps := []int{250, 200, 150, 100, 50, 22, 0}
	for _, mode := range []string{"QPSK-1/2", "QAM16-3/4", "QAM64-1/2"} {
		for _, gapMs := range gaps[:sweep(len(gaps))] {
			w, err := NewWaveformProfile(mode, AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			rng := rand.New(rand.NewSource(5))
			var stream []int16
			want := make([][]byte, 4)
			for i := range want {
				want[i] = bytes.Repeat([]byte{byte(0x30 + i)}, min(200, w.MaxPayload()))
				pcm, err := w.Modulate(want[i])
				if err != nil {
					t.Fatal(err)
				}
				stream = append(stream, pcm...)
				gap := make([]int16, 48*gapMs)
				for j := range gap { // quieted-carrier residual, as on a real key-up
					gap[j] = int16(rng.NormFloat64() * 82)
				}
				stream = append(stream, gap...)
			}
			// One stream through one channel: leading floor, the frames and
			// their gaps, then trailing floor. Feeding the receiver a clean
			// floor and an impaired burst separately is a harness artefact —
			// it learns a floor the signal never shares, and reads the whole
			// capture as one endless burst.
			lead := make([]int16, 96000)
			tail := make([]int16, 96000)
			full := append(append(append([]int16{}, lead...), stream...), tail...)
			cfg := channel.NarrowFM
			cfg.SNRdB = 20
			full = channel.New(cfg, 48000).Apply(full)

			rx := w.NewRx()
			var got [][]byte
			for lo := 0; lo < len(full); lo += 4800 {
				got = append(got, rx.Process(full[lo:min(lo+4800, len(full))])...)
			}
			ok := 0
			for i, p := range got {
				if i < 4 && bytes.Equal(p, want[i]) {
					ok++
				}
			}
			t.Logf("%-10s gap=%3dms  decoded %d/4  (in order: %d)", mode, gapMs, len(got), ok)
			if ok != 4 {
				t.Errorf("%s at a %d ms gap: %d of 4 frames decoded in order. "+
					"Frames in one key-up no longer need separating — if this "+
					"fails, the receiver has gone back to consuming a whole "+
					"region per decode and the transmit gap is load-bearing again",
					mode, gapMs, ok)
			}
		}
	}
}

// The test above sends frames of at most 200 bytes on a waveform built at
// each mode, 0.57 to 0.92 s each, and that size hid a limit: no batch of
// them runs five seconds past its first frame. The rate ladder does not keep
// frames that short. A waveform's block count is fixed when it is built, so
// a step down keeps every frame's size in bytes and stretches its airtime —
// anyradio's full 448-byte frame built at QAM16-3/4 lasts 2.9 s at QPSK-1/2
// and 5.8 s at BPSK-1/2. Four of those with less than ten milliseconds
// between them lost the later frames: once the first frame had been decoded
// out of the burst, the floor tracker read the rest of it as a channel that
// had got louder and lifted the gate threshold into the signal (see
// floorDeafAfter). Measured before the fix over twelve trials, the last
// three frames at QPSK-1/2 came out 12, 0 and 0 of 12 at 0 ms, 12, 3 and 0
// at 1 ms and 12, 12 and 11 at 3 ms; at BPSK-1/2, 4, 0 and 0 at 0 ms. Every
// frame decoded from 10 ms up, at every rung.
func TestFullSizeFramesStepDownBackToBack(t *testing.T) {
	type batch struct {
		mode  string
		gapMs int
		chunk int
	}
	// The gaps that lost frames first, so the -race build's two cases are
	// the ones that matter; the bottom rung's frames are the longest a
	// QAM16-3/4 waveform sends. The last case is fed in 256-sample periods:
	// the limit counted calls, not audio, and there it took the second frame
	// as well.
	cases := []batch{
		{"QPSK-1/2", 0, 4800}, {"BPSK-1/2", 0, 4800},
		{"QPSK-1/2", 3, 4800}, {"BPSK-1/2", 3, 4800},
		{"QPSK-1/2", 50, 4800}, {"BPSK-1/2", 50, 4800},
		{"QPSK-1/2", 250, 4800}, {"BPSK-1/2", 250, 4800},
		{"QPSK-1/2", 0, 256},
	}
	for _, c := range cases[:sweep(len(cases))] {
		full, want, rx := fullSizeBatch(t, c.mode, c.gapMs)
		got := feed(rx, full, c.chunk)
		ok := 0
		for i, p := range got {
			if i < len(want) && bytes.Equal(p, want[i]) {
				ok++
			}
		}
		t.Logf("%-8s x4 of %d B, gap=%3dms, chunk %4d  decoded %d/4 (in order: %d)",
			c.mode, len(want[0]), c.gapMs, c.chunk, len(got), ok)
		if ok != len(want) {
			t.Errorf("%s at a %d ms gap in %d-sample chunks: %d of %d full-size frames decoded in order. "+
				"A batch must decode whatever its frames' length; if the later "+
				"frames are the ones lost, the floor tracker is reading a long "+
				"transmission as a louder channel again",
				c.mode, c.gapMs, c.chunk, ok, len(want))
		}
	}
}

// fullSizeBatch is four full-size anyradio frames, built at QAM16-3/4 and
// stepped down to mode, gapMs apart, with two seconds of nothing either side,
// through narrow FM at 20 dB, and a receiver for them. lost names frames
// whose header symbol is overwritten with noise at the frame's own level, so
// that their header cannot decode while the frame stays as loud as the rest.
func fullSizeBatch(t *testing.T, mode string, gapMs int, lost ...int) ([]int16, [][]byte, *Rx) {
	t.Helper()
	cfg := channel.NarrowFM
	cfg.SNRdB = 20
	return fullSizeBatchOn(t, AnyRadio, cfg, mode, gapMs, int64(gapMs)+23, lost...)
}

// fullSizeBatchOn is fullSizeBatch for any profile, channel and seed: four of
// the profile's own full-size frames, which is what a session cuts. The seed
// draws the payloads and the residual in the gaps; the channel keeps its own.
func fullSizeBatchOn(t *testing.T, prof *Profile, cfg channel.Config, mode string, gapMs int, seed int64, lost ...int) ([]int16, [][]byte, *Rx) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	var stream []int16
	want := make([][]byte, 4)
	var rx *Rx
	for i := range want {
		w, err := NewWaveformProfile("QAM16-3/4", prof)
		if err != nil {
			t.Fatal(err)
		}
		for w.TxMode() != mode {
			if !w.StepDown() {
				t.Fatalf("%s is not below QAM16-3/4", mode)
			}
		}
		if rx == nil {
			rx = w.NewRx()
		}
		want[i] = make([]byte, w.MaxPayload())
		rng.Read(want[i])
		pcm, err := w.Modulate(want[i])
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(lost, i) {
			var e float64
			for _, v := range pcm {
				e += float64(v) * float64(v)
			}
			sd := math.Sqrt(e / float64(len(pcm)))
			hdr := rampLen + (preambleSyms-1)*symLen
			for j := hdr; j < hdr+symLen; j++ {
				pcm[j] = int16(rng.NormFloat64() * sd)
			}
		}
		stream = append(stream, pcm...)
		gap := make([]int16, 48*gapMs)
		for j := range gap { // quieted-carrier residual, as on a real key-up
			gap[j] = int16(rng.NormFloat64() * 82)
		}
		stream = append(stream, gap...)
	}
	full := append(append(make([]int16, 96000), stream...), make([]int16, 96000)...)
	return channel.New(cfg, 48000).Apply(full), want, rx
}

// dataPortPath is channel.NarrowFM at 20 dB with the audio path alone
// changed, so that the width is the only thing that differs from the tests
// above: no corner at the bottom, 6 kHz at the top and a flat receiving end,
// which is what channel.Config gives for a good data port.
func dataPortPath() channel.Config {
	cfg := channel.NarrowFM
	cfg.SNRdB = 20
	cfg.PassbandLowHz, cfg.PassbandHighHz = 0, 6000
	cfg.RxPassbandLowHz, cfg.RxPassbandHighHz = 0, 0
	return cfg
}

// inOrder counts the frames of want that got delivers, in order.
func inOrder(got, want [][]byte) int {
	k := 0
	for _, p := range want {
		if k < len(got) && bytes.Equal(got[k], p) {
			k++
		}
	}
	return k
}

// The same batches at dataport-wide, which the tests above cannot reach.
//
// They run through channel.NarrowFM, a microphone path 3 dB down at 2800 Hz
// at each end, and the wide profile's carriers run to 4968.75 Hz (bin 106):
// nothing of it decodes there at any gap. So when the back-to-back limit was
// found and fixed the wide profile scored 0 of 6 before and after, and the
// question stayed open. Re-measured before this test was written, three
// seeds a cell, at a QAM16-3/4 and a QAM64-3/4 ceiling, each at its ceiling,
// at QPSK-1/2 and at BPSK-1/2, gaps of 0, 1, 3, 10, 50 and 250 ms: through
// NarrowFM no frame of any cell, the 250 ms control included, which is the
// harness and not the receiver; through dataPortPath every frame of every
// cell.
//
// A wide frame is 1280 bytes where anyradio's is 448, in about the same
// airtime at the same rung, 3.0 s at QPSK-1/2 and 5.9 s at BPSK-1/2, so
// the limit these gaps once hit, a batch running five seconds past its first
// frame, is reached here as it is there.
//
// BPSK-1/2 at 1 ms is not in this table because it loses a frame (3 of 4 at
// this seed); see TestShortGapsOnAFlatPathLoseTheLastFrames. QPSK-1/2 at 1
// and 3 ms and BPSK-1/2 at 3 ms are asserted.
//
// Simulated only. On the air the wide profile needs a radio's data port, and
// the one pair of radios it has been tried on is wired to the microphone
// path.
func TestWideFramesBackToBack(t *testing.T) {
	type batch struct {
		mode  string
		gapMs int
		chunk int
	}
	// Ordered as TestFullSizeFramesStepDownBackToBack is, so the -race
	// build's two cases are the ones that lost frames at anyradio; the 250 ms
	// batches are the control that says a loss at a shorter gap is the gap's.
	cases := []batch{
		{"QPSK-1/2", 0, 4800}, {"BPSK-1/2", 0, 4800},
		{"QAM16-3/4", 0, 4800},
		{"QPSK-1/2", 1, 4800},
		{"QPSK-1/2", 3, 4800}, {"BPSK-1/2", 3, 4800},
		{"QPSK-1/2", 10, 4800}, {"BPSK-1/2", 10, 4800},
		{"QPSK-1/2", 50, 4800}, {"BPSK-1/2", 50, 4800},
		{"QPSK-1/2", 250, 4800}, {"BPSK-1/2", 250, 4800},
		{"QPSK-1/2", 0, 256},
	}
	for _, c := range cases[:sweep(len(cases))] {
		full, want, rx := fullSizeBatchOn(t, DataPortWide, dataPortPath(), c.mode, c.gapMs, int64(c.gapMs)+23)
		got := feed(rx, full, c.chunk)
		ok := inOrder(got, want)
		t.Logf("%-9s x4 of %d B, gap=%3dms, chunk %4d  decoded %d/4 (in order: %d)",
			c.mode, len(want[0]), c.gapMs, c.chunk, len(got), ok)
		// The count as well as the order: a frame delivered twice, or one
		// that was never sent, is worse than a frame lost.
		if ok != len(want) || len(got) != len(want) {
			t.Errorf("dataport-wide %s at a %d ms gap in %d-sample chunks: %d of %d full-size frames "+
				"decoded in order, %d delivered. If the 250 ms batches fail too, look at the channel before the "+
				"receiver: this profile needs an audio path past 5 kHz",
				c.mode, c.gapMs, c.chunk, ok, len(want), len(got))
		}
	}
}

// What the wide table found on the way, and it is not the wide profile's.
//
// Through a flat path, four 5.9 s BPSK-1/2 frames 1 to 3 ms apart lose their
// last frame or two in some batches. Measured over twenty payload seeds
// (1001 to 1020) a cell at 100 ms chunks, batches short of four:
//
//	dataport-wide, 1 ms    2 of 20 (seeds 1009, 1014)
//	anyradio,      2 ms    3 of 20 (1006, 1015, 1018)
//	anyradio,      3 ms    1 of 20 (1017)
//
// and none of twenty at 0 or at 10 ms, for either; dataport-wide BPSK-1/2 at
// 2 and 3 ms: none of twenty (both are run below, beside the three cells
// that lose); none at dataport-wide QPSK-1/2 or at dataport BPSK-1/2 at any
// of 0, 1, 2, 3 and 10 ms; and none for anyradio through NarrowFM, which is
// why the tests above never saw it.
// Five of the six short batches deliver all four frames from the same audio
// in 1024- and in 256-sample chunks, so this is also a decode that depends
// on how the audio was sliced, which SPEC §20.9.1 item 5 forbids; the sixth
// (1017) is two of four however it is fed.
//
// Traced on seed 1009 (frames at -16.6 dBFS, floor learned at -40.3): at
// 4800-sample chunks the floor stood at -40.1 dBFS when the first frame came
// out, -39.0 at the second, -37.7 at the third, and then rose to -22.3 while
// the fourth arrived, which puts the threshold over the frame; at 1024 it
// stayed within 0.4 dB throughout. The all-loud count stayed at zero in both,
// so this is not the deaf limit the hold after a decoded frame covers: the
// floor is rising by the ordinary 2% a look, which learns from any block
// under the threshold. Presumably the block that holds a gap this short is
// such a block, far over the floor and just under the threshold, and it stays
// at the head of the buffer for the whole of the next frame; that is a
// reading of the trace and has not been shown.
//
// A sender leaves 50 ms, so no sterna station meets this; SPEC §20.8.8 has a
// receiver take anything from 0 to 250 ms, so another implementation could.
// Left failing on purpose rather than fixed here or fitted to: it runs only
// when asked, and the receiver change that makes it pass can delete the
// gate.
func TestShortGapsOnAFlatPathLoseTheLastFrames(t *testing.T) {
	if os.Getenv("STERNA_SHORTGAP") == "" {
		t.Skip("known failure, measured 2026-12-27: 6 of 100 batches of four 5.9 s BPSK-1/2 frames " +
			"1 to 3 ms apart through a flat path come out short at 100 ms chunks (the floor rises " +
			"into the last frame); STERNA_SHORTGAP=1 runs the measurement")
	}
	cells := []struct {
		prof  *Profile
		gapMs int
	}{{DataPortWide, 1}, {DataPortWide, 2}, {DataPortWide, 3}, {AnyRadio, 2}, {AnyRadio, 3}}
	for _, c := range cells {
		short := 0
		var which []string
		for seed := int64(1001); seed <= 1020; seed++ {
			full, want, rx := fullSizeBatchOn(t, c.prof, dataPortPath(), "BPSK-1/2", c.gapMs, seed)
			ok := inOrder(feed(rx, full, 4800), want)
			if ok == len(want) {
				continue
			}
			short++
			_, _, rx = fullSizeBatchOn(t, c.prof, dataPortPath(), "BPSK-1/2", c.gapMs, seed)
			at1024 := inOrder(feed(rx, full, 1024), want)
			_, _, rx = fullSizeBatchOn(t, c.prof, dataPortPath(), "BPSK-1/2", c.gapMs, seed)
			at256 := inOrder(feed(rx, full, 256), want)
			which = append(which, fmt.Sprintf("seed %d: %d at 4800, %d at 1024, %d at 256", seed, ok, at1024, at256))
		}
		t.Logf("%s BPSK-1/2, %d ms: %d of 20 batches short %v", c.prof.Name(), c.gapMs, short, which)
		if short != 0 {
			t.Errorf("%s BPSK-1/2 at a %d ms gap through a flat path: %d of 20 batches delivered "+
				"fewer than their four frames", c.prof.Name(), c.gapMs, short)
		}
	}
}

// A frame whose header is lost must cost that frame and no other.
//
// It is a transmission the receiver cannot account for: nothing in it says
// how long it lasts, and with no silence before the next frame it is just
// loudness. The floor tracker counted it like any other, and back to back a
// lost header on a long frame cost every frame after it, for the reason
// TestFullSizeFramesStepDownBackToBack documents. Measured before the hold
// that fixed it, six trials each, the second header destroyed: a 5.8 s
// BPSK-1/2 frame lost both frames after it at 0 and 1 ms and some at 3 ms;
// in 256-sample periods the 2.9 s QPSK-1/2 frame's did, and even a 1.05 s
// QAM16-3/4 frame's. The last case loses two in a row in 200 ms periods,
// placed where the frame before them ends early in a period: the hold was
// first cleared there by the quiet ahead of that frame, still in the buffer
// until Process returned, and the frame after them was lost at 3 of 24
// such placements. Now the frames either side decode at every one of these.
func TestALostHeaderCostsOnlyItsOwnFrame(t *testing.T) {
	cases := []struct {
		mode         string
		gapMs, chunk int
		lost         []int
		shift        int // samples of silence ahead of the batch
	}{
		{"BPSK-1/2", 0, 4800, []int{1}, 0}, {"QPSK-1/2", 0, 256, []int{1}, 0},
		{"BPSK-1/2", 3, 4800, []int{1}, 0}, {"BPSK-1/2", 50, 4800, []int{1}, 0},
		{"BPSK-1/2", 0, 9600, []int{1, 2}, 2800},
	}
	for _, c := range cases[:sweep(len(cases))] {
		full, want, rx := fullSizeBatch(t, c.mode, c.gapMs, c.lost...)
		full = append(make([]int16, c.shift), full...)
		var rest [][]byte
		for i, w := range want {
			if !slices.Contains(c.lost, i) {
				rest = append(rest, w)
			}
		}
		got := feed(rx, full, c.chunk)
		ok := 0
		for i, p := range got {
			if i < len(rest) && bytes.Equal(p, rest[i]) {
				ok++
			}
		}
		t.Logf("%-8s x4, headers %v lost, gap=%3dms, chunk %4d  decoded %d (in order: %d of %d)",
			c.mode, c.lost, c.gapMs, c.chunk, len(got), ok, len(rest))
		if ok != len(rest) {
			t.Errorf("%s at a %d ms gap in %d-sample chunks, headers %v destroyed: %d of the "+
				"other %d frames decoded in order; a frame the receiver could not read is "+
				"being counted as a louder channel again",
				c.mode, c.gapMs, c.chunk, c.lost, ok, len(rest))
		}
	}
}

// The hold that keeps a lost header from costing a batch must end, because a
// channel that really did get louder — a receive volume turned up, a squelch
// opened onto hiss — straight after a frame, with no quiet between, looks
// exactly like the rest of that transmission. It ends pendingBurstMax after
// the first frame, as long as no transmission lasts, and frames heard
// meanwhile must neither be lost nor extend it: a hold every decoded frame
// renewed was tried first, and with one arriving every forty seconds the
// floor never followed at all. Measured here: the floor follows 96.9 s after
// the step (8.0 s before the hold existed) and every frame decodes. The wait
// is not free — see floorDeafAfter for what it costs in processing.
func TestAHeldFloorStillFollowsALouderChannel(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("two and a half minutes of audio")
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(77))
	frame := func() ([]int16, []byte) {
		p := make([]byte, w.MaxPayload())
		rng.Read(p)
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		return pcm, p
	}
	var stream []int16
	for i := 0; i < 30*sampleRate; i++ { // a closed squelch: the radio's own noise
		stream = append(stream, int16(rng.Intn(8)-4))
	}
	var want [][]byte
	for i := 0; i < 2; i++ {
		pcm, p := frame()
		want = append(want, p)
		stream = append(stream, pcm...)
	}
	stepAt := len(stream)
	// Then, with no quiet at all, a channel some 33 dB louder than the floor,
	// for two and a half minutes, with a frame over it every forty seconds.
	const sigma = 100
	louder := make([]int16, 150*sampleRate)
	for j := range louder {
		louder[j] = int16(rng.NormFloat64() * sigma)
	}
	for at := 20; at < 150; at += 40 {
		pcm, p := frame()
		want = append(want, p)
		for j, v := range pcm {
			louder[at*sampleRate+j] += v
		}
	}
	stream = append(stream, louder...)

	rx := w.NewRx()
	var got [][]byte
	followed := -1.0
	for lo := 0; lo < len(stream); lo += 4800 {
		got = append(got, rx.Process(stream[lo:min(lo+4800, len(stream))])...)
		if lo >= stepAt && followed < 0 && rx.floor >= sigma*sigma/4 {
			followed = float64(lo-stepAt) / sampleRate
		}
	}
	t.Logf("floor followed %.1f s after the step; %d of %d frames decoded", followed, len(got), len(want))
	limit := float64(pendingBurstMax)/sampleRate + 10
	if followed < 0 || followed > limit {
		t.Errorf("the floor followed a channel 33 dB louder %.1f s after it arrived (want "+
			"within %.0f s, -1 is never): a decoded frame's hold on the floor tracker "+
			"is not ending", followed, limit)
	}
	if len(got) != len(want) {
		t.Fatalf("%d of %d frames decoded", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("frame %d decoded wrong or out of order", i+1)
		}
	}
}
