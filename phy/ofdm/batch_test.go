package ofdm

import (
	"bytes"
	"testing"
)

// Several frames in one transmission, which is what a windowed sender puts on
// the air: key up once, send a group separated by short silences, unkey.
//
// This is the test that should have existed before internal/radio grew
// SendBatch. It did not, and the assumption behind that code — that a gap
// comfortably longer than the gate's own bridging window is enough to keep
// consecutive frames apart — went to the bench untested. On the air the
// receiving station heard a four-frame group at -13.4 dBFS and decoded none of
// it.
func TestBatchOfFramesInOneTransmission(t *testing.T) {
	for _, mode := range []string{"BPSK-1/2", "QPSK-1/2", "QAM64-1/2"} {
		w, err := NewWaveform(mode)
		if err != nil {
			t.Fatal(err)
		}
		// 100 ms is kept in the sweep deliberately, as the counter-example: it
		// clears the gate's 22 ms bridging window with room to spare and is
		// still not enough, because the gate also pads each burst it finds by
		// four symbols — about 87 ms — before looking for the next. Only the
		// spacings at or above internal/radio's default are required to pass.
		const radioDefaultMS = 250
		for _, gapMS := range []int{100, 200, 250, 400} {
			gap := make([]int16, sampleRate*gapMS/1000)
			quiet := make([]int16, sampleRate/2)

			var stream []int16
			var want [][]byte
			stream = append(stream, quiet...)
			for i := 0; i < 4; i++ {
				p := payload(w.MaxPayload()-13, int64(i))
				pcm, err := w.Modulate(p)
				if err != nil {
					t.Fatal(err)
				}
				if i > 0 {
					stream = append(stream, gap...)
				}
				stream = append(stream, pcm...)
				want = append(want, p)
			}
			stream = append(stream, quiet...)

			rx := w.NewReceiver()
			var got [][]byte
			const chunk = 4800
			for i := 0; i < len(stream); i += chunk {
				got = append(got, rx.Process(stream[i:min(i+chunk, len(stream))])...)
			}

			matched := 0
			for _, g := range got {
				for _, wnt := range want {
					if bytes.Equal(g, wnt) {
						matched++
						break
					}
				}
			}
			t.Logf("%-10s %3d ms gap: %d/4 decoded", mode, gapMS, matched)
			if gapMS >= radioDefaultMS && matched != 4 {
				t.Errorf("%s with a %d ms gap: %d of 4 frames decoded in one transmission — "+
					"internal/radio spaces a group by %d ms and relies on all of them arriving",
					mode, gapMS, matched, radioDefaultMS)
			}
		}
	}
}
