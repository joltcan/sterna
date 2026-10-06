package ofdm

import (
	"bytes"
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// Synthetic guards for the streaming-scan losses of 2026-09-25. The tests
// built from those recordings skip wherever debug/ is absent, which includes
// CI, so each mechanism also needs a twin made from nothing but the modulator.

// A frame that fails must not take the next frame of the same key-up with it:
// the synthetic twin of TestAFrameAfterAFailedFrameIsNotConsumedWithIt.
//
// When the gap between two frames is quiet enough to split a key-up, the first
// frame becomes a settled region of its own, and a settled region carries four
// symbols of margin (87 ms) past the quiet that closed it. Frames of one key-up
// are only InterFrameGap, 50 ms, apart, so that margin reaches 37 ms into the
// next frame. After a frame that decodes it never mattered, because the scan
// resumes at the decoded frame's own end; after one that failed, the region
// was consumed whole and the next frame's sync symbol went with it. On the air
// the split came from the floor tracker lifting the floor mid-transmission, so
// that the quieted carrier between two frames fell under the threshold. Here
// the gap simply sits at the floor, and the first frame's payload is
// overwritten with noise at the frame's own level: its header reads, nothing
// after it does.
//
// The margin reached the next frame only when the chunk that closed the failed
// region also held the next frame's start, so it depended on where the chunk
// boundaries fell. Measured before the fix: the second frame was lost at four
// of these ten alignments (0, 480, 3840 and 4320), the same four at each of
// four noise seeds, and at eight of twenty in 240-sample steps.
func TestAFrameAfterASyntheticFailedFrameIsNotConsumedWithIt(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := w.Modulate(bytes.Repeat([]byte{0xa5}, 96))
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0x5a}, 96)
	next, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	var acc float64
	for _, s := range failed {
		acc += float64(s) * float64(s)
	}
	rms := math.Sqrt(acc / float64(len(failed)))
	// Sync, both references and the header intact; every data symbol noise.
	for i := rampLen + 4*symLen; i < len(failed)-rampLen; i++ {
		failed[i] = int16(math.Round(rng.NormFloat64() * rms))
	}
	floor := func(n int) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(math.Round(rng.NormFloat64() * 40))
		}
		return out
	}
	var air []int16
	air = append(air, floor(sampleRate)...)
	air = append(air, failed...)
	air = append(air, floor(50*sampleRate/1000)...)
	air = append(air, next...)
	nextEnd := len(air)
	air = append(air, floor(sampleRate/2)...)

	const chunk = 4800
	for off := 0; off < chunk; off += 480 {
		rx := w.NewRx()
		var got [][]byte
		deliveredAt := -1
		for i := off; i < len(air); i += chunk {
			out := rx.Process(air[i:min(i+chunk, len(air))])
			if len(out) > 0 && deliveredAt < 0 {
				deliveredAt = i + chunk
			}
			got = append(got, out...)
		}
		if rx.Undecoded() == 0 {
			t.Fatalf("chunk boundaries shifted by %d samples: the first frame never died in a settled region "+
				"(undecoded=0), so this test is not exercising the failed-frame path it exists for", off)
		}
		// On time: with the chunk that completes it, or the one after.
		if len(got) != 1 || !bytes.Equal(got[0], want) || deliveredAt > nextEnd+2*chunk {
			t.Errorf("chunk boundaries shifted by %d samples: delivered %d frames (at %d), want the frame "+
				"after the failed one by %d: the failed region consumed its sync symbol",
				off, len(got), deliveredAt, nextEnd+2*chunk)
		}
	}
}

// keyUpWithAFailedMiddleFrame builds one unsplit key-up of three QPSK-3/4
// frames whose middle one keeps its sync, references and header and carries
// noise for data: the header reads and the payload dies, in any chunking. It
// returns the waveform, the audio and the three payloads.
func keyUpWithAFailedMiddleFrame(t *testing.T) (*Waveform, []int16, [][]byte) {
	t.Helper()
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	var want [][]byte
	var frames [][]int16
	for i := 0; i < 3; i++ {
		p := bytes.Repeat([]byte{byte(0x50 + i)}, 96)
		pcm, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, p)
		frames = append(frames, pcm)
	}
	var acc float64
	for _, s := range frames[1] {
		acc += float64(s) * float64(s)
	}
	rms := math.Sqrt(acc / float64(len(frames[1])))
	for i := rampLen + 4*symLen; i < len(frames[1])-rampLen; i++ {
		frames[1][i] = int16(math.Round(rng.NormFloat64() * rms))
	}
	noise := func(n int, sigma float64) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(math.Round(rng.NormFloat64() * sigma))
		}
		return out
	}
	// A floor of sigma 40 puts the gate at 13 dB over it; the residual's
	// sigma of 500 is 22 dB over the floor.
	var air []int16
	air = append(air, noise(sampleRate, 40)...)
	for i, f := range frames {
		air = append(air, f...)
		if i < len(frames)-1 {
			air = append(air, noise(50*sampleRate/1000, 500)...)
		}
	}
	air = append(air, noise(sampleRate/2, 40)...)

	return w, air, want
}

// The same failure inside a key-up that never splits must still be counted.
//
// With the radio's squelch closed, the quieted carrier between a key-up's
// frames sits above a threshold learned from the mute, so the whole key-up is
// one region still arriving and every frame comes out of the streaming scan.
// That scan does not count a payload it cannot decode — a frame still
// arriving is not a failure — and left the verdict to the settled pass over
// the same audio. But when the next frame decodes, the scan moves past the
// failed one, and no settled pass ever sees it: the frame whose header was
// read and whose payload died was silence, the one death Undecoded exists to
// show. On the 2026-09-25 capture this is what the failed third frame became
// once the floor stopped jumping mid-key-up (see
// TestAFrameAfterAFailedFrameIsNotConsumedWithIt), and the evidence replay
// found two more on a capture of 2026-10-06 that reported none.
//
// Here the middle frame of three keeps its sync, references and header and
// carries noise for data, and the 50 ms gaps carry a residual 9 dB over the
// gate, so the key-up is one region in any chunking.
func TestAFailedFrameThatAStreamingScanPassesIsCounted(t *testing.T) {
	w, air, want := keyUpWithAFailedMiddleFrame(t)
	for _, chunk := range []int{256, 1024, 4800} {
		rx := w.NewRx()
		var got [][]byte
		for i := 0; i < len(air); i += chunk {
			got = append(got, rx.Process(air[i:min(i+chunk, len(air))])...)
		}
		if len(got) != 2 || !bytes.Equal(got[0], want[0]) || !bytes.Equal(got[1], want[2]) {
			t.Errorf("%d-sample chunks: delivered %d frames, want the first and the last", chunk, len(got))
		}
		if u := rx.Undecoded(); u != 1 {
			t.Errorf("%d-sample chunks: Undecoded() = %d, want 1: the failed frame's death went uncounted",
				chunk, u)
		}
	}
}

// A failed frame that a settled pass reaches after a streaming scan has
// remembered it is counted once: the settled pass's verdict replaces the
// remembered one. The verdict that was missed is the one for a region too
// short for the frame its header states — a fade under the gate inside the
// frame ends the region early — which counted the frame as truncated and
// left it remembered, so the scan moving past it counted it again. Found by
// a sweep of strong-header, weak-body frames in a key-up that went on after
// them: Undecoded 2 for one frame at every chunk size. Driven here through
// decodeBurst directly, because what decides it is which pass sees the frame
// in which order, not how the gate came to offer the regions.
func TestAFailedFrameIsCountedOnceWhenASettledPassFindsItCut(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := w.Modulate(bytes.Repeat([]byte{0x5a}, 96))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	var acc float64
	for _, s := range pcm {
		acc += float64(s) * float64(s)
	}
	rms := math.Sqrt(acc / float64(len(pcm)))
	for i := rampLen + 4*symLen; i < len(pcm)-rampLen; i++ {
		pcm[i] = int16(math.Round(rng.NormFloat64() * rms))
	}
	const lead = 4800
	buf := make([]float64, lead+len(pcm)+4800)
	for i := range buf {
		buf[i] = rng.NormFloat64() * 40
	}
	for i, s := range pcm {
		buf[lead+i] += float64(s)
	}
	for _, short := range []int{0, 3} {
		rx := w.NewRx()
		rx.buf = buf
		rx.pendingScan = true
		if p, _ := rx.decodeBurst(0, len(buf)); p != nil || len(rx.failedAt) != 1 {
			t.Fatalf("the streaming scan decoded the frame or did not remember its failure (failedAt %v)",
				rx.failedAt)
		}
		rx.pendingScan = false
		hi := len(buf) - short*symLen - 4800
		if short == 0 {
			hi = len(buf)
		}
		rx.decodeBurst(0, hi)
		rx.countPassed(math.MaxInt64)
		if u := rx.Undecoded(); u != 1 {
			t.Errorf("settled region %d symbols short of the frame: Undecoded() = %d for one failed frame, want 1",
				short, u)
		}
	}
}

// A pending scan must not attempt a frame until every window the frame needs
// has arrived, wherever the capture clock has moved those windows relative to
// the extent the header states.
//
// The header states a frame's extent in the transmitter's samples, and the scan
// schedules its retry for exactly that end. A capture clock offset moves the
// frame's real windows off it by nearly two samples a symbol at the 1800 ppm the
// bench hosts reach. Judged by the stated end alone, a scan attempted the frame
// at the wrong moment in either direction, the attempt ended with no frame
// Process could deliver and no retry scheduled, and Process moved pendingFrom
// eight symbols short of the audio's end, past the frame's sync. In a region
// that never settles (open squelch) nothing scans there again:
//
//   - stretched: the retry scheduled at the stated end fires on a chunk that
//     has only just reached it, the timing track puts the last data windows
//     past the audio, and the data pass runs out. awaitWindow schedules the
//     retry for the window instead.
//   - squeezed: the first scan to read a short frame's header lands a few
//     samples before its stated end, finds every window already there, and
//     decodes it. Process delivers a pending frame only once its stated end has
//     arrived, so the decode was discarded. A pending scan now waits for the
//     whole stated frame before attempting it.
//
// Both windows are narrow. Measured: the stretched one is the first 64 or so
// samples past the stated end of a 128-byte QPSK-1/2 frame, 38 data symbols,
// at -1800 ppm. That is 1.3% of a chunk, which is why the drift sweep that
// found it needed a hundred placements across a chunk to lose the frame once,
// and why that sweep is too slow to guard it. The squeezed one is the last 21
// samples before the stated end of an eleven-symbol acknowledgement at
// +1800 ppm. The one-symbol-early sweep in pendingtail_test.go passes with
// either half of the fix alone: with no clock offset the halves differ only in
// the last ten samples of the frame's final symbol, and its 96-sample steps
// never land there. So this test does not sweep a chunk. It asks the receiver
// where it will think the frame ends, then walks the chunk boundary that
// decides the frame's fate across each window. The receiver's own idea of that
// end moved by up to 12 samples with the placement (measured at both offsets),
// so the walk runs at least that far past each edge.
//
// Measured over these 17 stretched and 12 squeezed placements: without
// awaitWindow, 10 stretched placements lost their frame and no squeezed one
// did; without the whole-frame wait, 5 squeezed placements lost it and no
// stretched one did; before the fix, 10 and 10. The counts held to within one
// placement whichever of six placements the stated end was read from.
func TestAFrameTheClockMovesOffItsStatedEndIsWaitedFor(t *testing.T) {
	const chunk = 4800
	for _, c := range []struct {
		name         string
		mode         string
		size         int
		ppm          float64
		every        int // chunks between the boundaries a deciding scan can fall on
		lo, hi, step int // the boundaries walked, samples past the stated end
	}{
		// The retry fires on whichever chunk first reaches the stated end.
		// Six-sample steps, because the second data pass runs out on its own
		// over only the top six samples of the window: without its
		// awaitWindow call alone, one of these placements lost the frame.
		{"stretched", "QPSK-1/2", 128, -1800, 1, -12, 84, 6},
		// An acknowledgement's data symbols take less time than the
		// pending-scan cadence, so the first scan to read its header can fall
		// inside its last symbol. After Reset those scans fall on every chunk
		// that brings streamRetryGrowth more audio.
		{"squeezed", "QPSK-3/4", 13, 1800, (streamRetryGrowth + chunk - 1) / chunk, -33, 11, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, err := NewWaveformProfile(c.mode, AnyRadio)
			if err != nil {
				t.Fatal(err)
			}
			want := bytes.Repeat([]byte{0x33}, c.size)
			frame, err := w.Modulate(want)
			if err != nil {
				t.Fatal(err)
			}
			cfg := quietChannel()
			cfg.ClockPPM = c.ppm
			cfg.SNRdB = 30
			var seg []int16
			seg = append(seg, make([]int16, chunk)...)
			seg = append(seg, frame...)
			seg = append(seg, make([]int16, 2*chunk)...)
			seg = channel.New(cfg, sampleRate).Apply(seg)
			frameEnd := len(seg) - 2*chunk

			// run feeds a receiver whose floor was learned from a radio mute
			// and which has just been reset by our own transmission: lead
			// samples of the far carrier quietening it, the frame, then
			// open-squelch hiss, all one region that never settles. It also
			// reports where the receiver thought the frame ended, read off
			// the scan position its decode advanced to.
			run := func(lead int) (got [][]byte, deliveredAt, statedEnd int) {
				rng := rand.New(rand.NewSource(7))
				noise := func(n, span int) []int16 {
					out := make([]int16, n)
					for i := range out {
						out[i] = int16(rng.Intn(span) - span/2)
					}
					return out
				}
				rx := w.NewRx()
				feed(rx, noise(10*chunk, 8), chunk)
				rx.Reset()
				var air []int16
				air = append(air, noise(lead, 64)...)
				air = append(air, seg...)
				air = append(air, noise(2*chunk, 12000)...)
				deliveredAt, statedEnd = -1, -1
				for i := 0; i < len(air); i += chunk {
					out := rx.Process(air[i:min(i+chunk, len(air))])
					if len(out) > 0 && deliveredAt < 0 {
						deliveredAt = i + chunk
						statedEnd = int(rx.base+int64(rx.done)) - 10*chunk - lead
					}
					got = append(got, out...)
				}
				return got, deliveredAt, statedEnd
			}
			// Any placement will do for asking: with the fix, every one
			// delivers.
			const minLead = 4 * chunk
			got, _, stated := run(minLead)
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				t.Fatalf("%+.0f ppm: delivered %d frames after a %d-sample lead, want the one sent",
					c.ppm, len(got), minLead)
			}
			grid := c.every * chunk
			for k := 0; k < sweep((c.hi-c.lo)/c.step+1); k++ {
				e := c.lo + k*c.step
				lead := minLead + (grid-(minLead+stated+e)%grid)%grid
				got, deliveredAt, _ := run(lead)
				if len(got) != 1 || !bytes.Equal(got[0], want) || deliveredAt > lead+frameEnd+2*chunk {
					t.Errorf("%+.0f ppm, deciding chunk boundary %+d samples from the stated end: "+
						"delivered %d frames (at %d), want the one sent by %d: the scan moved past "+
						"a frame that had not finished arriving", c.ppm, e, len(got), deliveredAt,
						lead+frameEnd+2*chunk)
				}
			}
		})
	}
}
