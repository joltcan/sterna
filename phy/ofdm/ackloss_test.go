package ofdm

import (
	"encoding/binary"
	"os"
	"testing"
)

// Instrument the receiver against the two acknowledgement bursts captured on
// 2026-08-04, one of which decodes every time and one of which never does.
//
// They came from a single session recording, each cut with half a second of the
// real noise floor either side, and they are indistinguishable by every gross
// measure taken so far: 400 ms long, peak 5696 against 5789, RMS 1092 against
// 1094, crest factor 14.3 dB against 14.5, no clipped samples in either.
//
// Six mechanisms have been ruled out by measurement (burst gate, playback
// drain, resetting the receiver after transmitting, the modelled channel,
// clipping and level, and capture disturbance from playback opening on the same
// card). This feeds both through a fresh receiver, logs what it measured (CFO,
// SNR, clock offset, block CRCs) and requires each to decode. The per-stage
// trace that once showed where the two diverged is gone; the divergence was
// fixed and the requirement is what keeps it fixed.
//
//	go test ./phy/ofdm/ -run TestAckLossWalkTheChain -v
func TestAckLossWalkTheChain(t *testing.T) {
	for _, name := range []string{"ofdm-ack-decodes", "ofdm-ack-undecodable"} {
		path := "../../debug/" + name + ".wav"
		pcm, err := readWAVForTest(path)
		if err != nil {
			t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
		}
		w, err := NewWaveform("BPSK-1/2")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("=== %s: %d samples, %.2f s ===", name, len(pcm), float64(len(pcm))/sampleRate)

		rx := w.NewRx()
		var got [][]byte
		const chunk = 4800
		for i := 0; i < len(pcm); i += chunk {
			got = append(got, rx.Process(pcm[i:min(i+chunk, len(pcm))])...)
		}
		t.Logf("    frames=%d cfo=%.2f Hz snr=%.1f dB ppm=%.1f",
			len(got), rx.CFOHz(), rx.SNR(), rx.ClockPPM())
		// Both must decode. The second of these failed 5 runs out of 5 until
		// timing candidates were required to sit where there is signal: its
		// sync symbol scored 0.998 and noise in the quiet tail scored 1.000,
		// so acquisition followed the noise and everything downstream searched
		// 21000 samples from the frame.
		if len(got) != 1 {
			t.Errorf("%s: decoded %d frames, want 1", name, len(got))
		}
		if b := rx.Blocks(); b.Total > 0 {
			good := 0
			for _, ok := range b.OK {
				if ok {
					good++
				}
			}
			t.Logf("    blocks: %d of %d passed CRC", good, b.Total)
		}
	}
}

func readWAVForTest(path string) ([]int16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	off := 12
	for off+8 <= len(raw) {
		id := string(raw[off : off+4])
		sz := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		if id == "data" {
			off += 8
			break
		}
		off += 8 + sz
	}
	n := (len(raw) - off) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(raw[off+2*i : off+2*i+2]))
	}
	return out, nil
}
