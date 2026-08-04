package ofdm

import (
	"bytes"
	"testing"
)

// An ARQ exchange is not a series of spaced test frames. It alternates: a data
// frame one way, a short gap, an acknowledgement the other way, a short gap,
// the next data frame. Every hardware test so far used 2-second intervals,
// which is nothing like it.
//
// This matters because a real transfer stalled after moving part of a file,
// and the burst gate had just been given a rule — decode nothing until a quiet
// tail proves the transmission ended — that was designed against spaced frames
// and never tried against rapid turnaround.
//
// gap is measured from the end of one burst to the start of the next: TXTail
// plus the far end's TXDelay, so a few hundred milliseconds at most.
func TestRapidTurnaroundDecodesEveryFrame(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	const exchanges = 6
	quiet := func(ms int) []int16 { return make([]int16, sampleRate*ms/1000) }

	var stream []int16
	var want [][]byte
	stream = append(stream, quiet(250)...)
	for i := 0; i < exchanges; i++ {
		// A full-size data frame, then a short frame standing in for the ack.
		for _, n := range []int{w.MaxPayload(), 16} {
			p := payload(n, int64(i*2+n))
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			stream = append(stream, pcm...)
			want = append(want, p)
			stream = append(stream, quiet(200)...) // TXTail + the far end's TXDelay
		}
	}
	stream = append(stream, quiet(400)...)

	// Fed the way a sound card delivers it.
	rx := w.NewReceiver()
	var got [][]byte
	const chunk = 4800
	for i := 0; i < len(stream); i += chunk {
		got = append(got, rx.Process(stream[i:min(i+chunk, len(stream))])...)
	}

	if len(got) != len(want) {
		t.Errorf("decoded %d frames of %d in a rapid exchange", len(got), len(want))
	}
	for i := range got {
		if i < len(want) && !bytes.Equal(got[i], want[i]) {
			t.Errorf("frame %d decoded but does not match what was sent", i)
			break
		}
	}
}
