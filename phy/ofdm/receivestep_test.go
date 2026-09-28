package ofdm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/rand"
	"testing"
)

// A frame that starts a hundred-odd milliseconds after this station's receive
// audio comes back must be found wherever the chunk boundaries fall.
//
// debug/ofdm-receive-step-20260925.wav is 2.25 s of the receiving station's own
// recording, run m2g-500-3145b7b of 2026-09-25, from 80.70 to 82.95 s: the tail
// of its keyed floor (digital silence while its own transmitter was on), the
// full-scale step at 80.848 as its radio returned to receive, and the far
// station's resend of data frame 5 starting 112 ms later — QPSK-1/2, 288
// bytes, ending at 82.88. The live receiver lost it, and the first copy of the
// same frame 133 ms behind the same kind of step, and the sender spent a
// timeout on each; the recording held them at 11.1 and 12.4 dB.
//
// The step's symbol windows sit 23-26 dB above the frame's, and acquisition
// only considers lags within 6 dB of the region's loudest window, so while one
// scan window held both, every lag of the frame was refused. With the squelch
// open the region never settles, the streaming scan marks that audio as
// searched, and the frame was never looked at again. Whether a window held
// both was decided by where the chunk boundaries fell: the same audio decoded
// at six of these ten alignments and was lost at four.
func TestAFrameJustBehindTheReceiveStepIsFoundAtEveryAlignment(t *testing.T) {
	const path = "../../debug/ofdm-receive-step-20260925.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	// SHA-256 of the 288 bytes the far station sent, as the whole-recording
	// decode delivers them.
	const want = "567ef149e012403be03e224f541c8c8c3689457d679eb1882204dfafb9d7fb34"
	for off := 0; off < sweep(10)*480; off += 480 {
		got := feed(w.NewRx(), pcm[off:], 4800)
		if len(got) != 1 {
			t.Errorf("chunk boundaries shifted by %d samples: delivered %d frames, want the one data frame", off, len(got))
			continue
		}
		if h := sha256.Sum256(got[0]); hex.EncodeToString(h[:]) != want {
			t.Errorf("chunk boundaries shifted by %d samples: delivered a %d-byte frame that is not the one sent (sha256 %x)", off, len(got[0]), h)
		}
	}
}

// The same failure built from nothing but a step, so it runs where the
// recording above is not available.
//
// Digital silence while keyed, then a step to 10000 decaying over 30 ms — the
// shape of the recorded one — under the far carrier's residual noise, and a
// frame at -56.5 dBFS, about 13 dB in-band above that noise, starting 40 to
// 160 ms behind the step. The noise alone keeps the region from ever settling,
// as open-squelch hiss does. Measured before the fix: lost at 6, 5, 5 and 4
// of the ten alignments at 40, 112, 133 and 160 ms; at 200 ms the scan had
// moved past the step before the frame arrived and it decoded at all ten.
func TestAFrameJustBehindASyntheticReceiveStepIsFoundAtEveryAlignment(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{0x5a}, 96)
	frame, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, gapMs := range []int{40, 112, 133, 160} {
		rng := rand.New(rand.NewSource(1))
		var air []int16
		for i := 0; i < 14400; i++ {
			air = append(air, int16(rng.Intn(5)-2))
		}
		gap := gapMs * 48
		for i := 0; i < gap+len(frame)+24000; i++ {
			v := 10000*math.Exp(-float64(i)/(30*48)) + rng.NormFloat64()*40
			if j := i - gap; j >= 0 && j < len(frame) {
				v += float64(frame[j]) / 100
			}
			air = append(air, int16(math.Round(v)))
		}
		for off := 0; off < sweep(10)*480; off += 480 {
			got := feed(w.NewRx(), air[off:], 4800)
			if len(got) != 1 || !bytes.Equal(got[0], want) {
				t.Errorf("frame %d ms behind the step, chunk boundaries shifted by %d samples: delivered %d frames, want the one sent", gapMs, off, len(got))
			}
		}
	}
}
