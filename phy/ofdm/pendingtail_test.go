package ofdm

import (
	"bytes"
	"math/rand"
	"testing"
)

// A frame whose header a pending scan reads while its last symbol is still
// arriving must be retried when it has arrived, not skipped.
//
// The streaming scan attempts a still-arriving burst every eight symbols of
// new audio and, when an attempt finds nothing, moves pendingFrom to eight
// symbols short of the audio's end so that audio is not scanned again. A frame
// whose header says it has not finished arriving is the exception: its extent
// is recorded and the retry scheduled for it. The completeness test used to
// allow one symbol of slack, so a frame ending up to a symbol past the audio
// counted as arrived, was attempted, died for want of its last symbol, and
// was then treated as nothing at all. A short frame — an acknowledgement is
// eleven symbols — then lay wholly behind pendingFrom, and in a region that
// never settles (open-squelch hiss) nothing ever scanned it again.
//
// Where a frame lands against the scan cadence is chance, so this sweeps it
// across one full retry interval: before the fix about one placement in nine
// lost the frame, exactly the fraction a one-symbol window takes of a
// two-chunk cadence.
func TestAFrameReadOneSymbolEarlyIsRetriedNotSkipped(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0x5a}, 13) // an acknowledgement's size
	frame, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	const chunk = 4800
	placements := sweep(2 * chunk / 96)
	lost := 0
	var lostAt []int
	for off := 0; off < placements*96; off += 96 {
		rng := rand.New(rand.NewSource(int64(off) + 1))
		noise := func(n, span int) []int16 {
			out := make([]int16, n)
			for i := range out {
				out[i] = int16(rng.Intn(span) - span/2)
			}
			return out
		}
		rx := w.NewRx()
		// The radio's digital-silence mute puts the floor tens of dB under
		// the hiss, so everything after it is one region that never settles.
		feed(rx, noise(48000, 8), chunk)
		rx.Reset() // our own transmission has just ended

		// The far carrier quietening the receiver, the acknowledgement, the
		// carrier's tail, then open-squelch hiss.
		var air []int16
		air = append(air, noise(24000+off, 64)...)
		frameEnd := len(air) + len(frame)
		air = append(air, frame...)
		air = append(air, noise(24000, 64)...)
		air = append(air, noise(48000, 12000)...)

		var got [][]byte
		deliveredAt := -1
		for i := 0; i < len(air); i += chunk {
			out := rx.Process(air[i:min(i+chunk, len(air))])
			if len(out) > 0 && deliveredAt < 0 {
				deliveredAt = i + chunk
			}
			got = append(got, out...)
		}
		// On time: out of the receiver by the chunk after the one it ended
		// in, not held until something closes the region.
		if len(got) != 1 || !bytes.Equal(got[0], want) || deliveredAt > frameEnd+2*chunk {
			lost++
			lostAt = append(lostAt, off)
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d placements lost or delayed the frame (offsets %v): a scan that read its header a symbol early moved past it", lost, placements, lostAt)
	}
}

// The same loss, in the recording where it was found. The station's own
// capture from alder->birch at 3145b7b, 45.3-47.0 s: the audio from the first
// chunk the live loop processed after unkey — the radio's keyed floor and
// T/R thump, birch's quietening carrier, the acknowledgement at 46.155 (clean,
// 14 dB reference SNR), the carrier tail and the return of open-squelch hiss
// at 46.9. Live, the sender logged nothing and timed out 15 s later; the
// whole-file decode delivered it only 24 s later when the endless region
// finally settled.
//
// It is fed exactly as the capture loop fed it: a floor learned low (the
// live receiver's gate floor read -86 to -90 dBFS), Reset at unkey, then
// 100 ms chunks starting on the same sample. The chunk grid matters — it sets
// where the scan that first reads the header falls — and this one reproduces
// the live scan to the sample: the header is read 204 samples before the
// frame's last symbol completes.
func TestAcknowledgementJustAfterOwnUnkeyOnAir(t *testing.T) {
	const path = "../../debug/ofdm-ack-after-own-unkey-20260925.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	rng := rand.New(rand.NewSource(3))
	silence := make([]int16, 2*48000)
	for i := range silence {
		silence[i] = int16(rng.Intn(5) - 2)
	}
	const chunk = 4800
	feed(rx, silence, chunk)
	rx.Reset()

	var got [][]byte
	deliveredBy := -1.0
	for i := 0; i+chunk <= len(pcm); i += chunk {
		out := rx.Process(pcm[i : i+chunk])
		if len(out) > 0 && deliveredBy < 0 {
			deliveredBy = 45.3 + float64(i+chunk)/48000
		}
		got = append(got, out...)
	}
	// An ACK acknowledging through 4: type 0x05, 13 bytes.
	if len(got) != 1 || len(got[0]) != 13 {
		t.Fatalf("delivered %d frames from the recording, want the one acknowledgement at 46.155 s", len(got))
	}
	if deliveredBy > 46.6 {
		t.Fatalf("the acknowledgement ended at 46.40 s and was delivered at %.1f s", deliveredBy)
	}
}
