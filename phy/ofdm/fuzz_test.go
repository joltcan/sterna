package ofdm

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

// Whatever the sound card hands over, the receiver neither falls over nor
// delivers a frame that was not sent.
//
// The audio is anybody's: another service's waveform, a radio's clicks and
// mutes, a frame cut anywhere, a header saying anything. The tests around
// this one each build a scene that once went wrong; these targets are for
// the scenes nobody has thought of. Their seeds run in every go test, so
// they are few and short, and they include the shapes that were probed by
// hand for the audit of 2026-12-27 and found harmless without that being
// written down anywhere: silence, full-scale DC, a full-scale square wave, a
// frame clipped hard, a frame cut short, and the forged headers of
// TestAForbiddenHeaderIsDiscardedSilently.
//
// Run one longer with:
//
//	go test ./phy/ofdm/ -run='^$' -fuzz=FuzzProcess -fuzztime=5m
//
// A delivered frame that is not the seed payload is either a block CRC that
// passed by chance (2^-16 a look, SPEC 20.9.3) or a fault; look before
// calling it either.

// FuzzProcess feeds arbitrary 16-bit audio to a receiver in chunks of an
// arbitrary size.
func FuzzProcess(f *testing.F) {
	sent := payload(40, 61)
	profs := Profiles()
	pcmBytes := func(pcm []int16) []byte {
		b := make([]byte, 2*len(pcm))
		for i, s := range pcm {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(s))
		}
		return b
	}
	for pi, p := range profs {
		w, err := NewWaveformProfile("QPSK-1/2", p)
		if err != nil {
			f.Fatal(err)
		}
		burst, err := w.Modulate(sent)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(pcmBytes(pad(burst)), uint16(4800), uint8(pi))
		f.Add(pcmBytes(pad(burst[:len(burst)/2])), uint16(1024), uint8(pi))
		f.Add(pcmBytes(pad(withHeader(f, w, burst, len(sent), len(Modes), 40))), uint16(4800), uint8(pi))
		f.Add(pcmBytes(pad(withHeader(f, w, burst, len(sent), 1, 0))), uint16(256), uint8(pi))
		f.Add(pcmBytes(pad(withHeader(f, w, burst, len(sent), 0, maxFrameBytes))), uint16(4800), uint8(pi))
		loud := make([]int16, len(burst))
		for i, s := range burst {
			loud[i] = int16(max(-32768, min(32767, 8*int(s)))) // clipped hard
		}
		f.Add(pcmBytes(pad(loud)), uint16(4800), uint8(pi))
	}
	dc := make([]int16, sampleRate/2)
	square := make([]int16, sampleRate/2)
	for i := range dc {
		dc[i] = -32768
		square[i] = 32767
		if i/24%2 == 1 {
			square[i] = -32768
		}
	}
	f.Add(pcmBytes(dc), uint16(4800), uint8(0))
	f.Add(pcmBytes(square), uint16(0), uint8(1))
	f.Add(pcmBytes(make([]int16, sampleRate/2)), uint16(4800), uint8(2))
	f.Add([]byte{}, uint16(0), uint8(0))
	f.Add([]byte{0x7f}, uint16(1), uint8(0)) // half a sample

	f.Fuzz(func(t *testing.T, audio []byte, chunk uint16, prof uint8) {
		// Three seconds and periods of 10 ms or more: a longer input or a
		// shorter period reaches no code these do not and costs the run.
		pcm := make([]int16, min(len(audio)/2, 3*sampleRate))
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(audio[2*i:]))
		}
		rx := newReceiver(profs[int(prof)%len(profs)])
		got := feed(rx, pcm, 480+int(chunk)%9121)
		got = append(got, rx.Process(nil)...)
		got = append(got, feed(rx, make([]int16, sampleRate/2), 4800)...)
		for _, p := range got {
			if !bytes.Equal(p, sent) {
				t.Errorf("delivered a frame of %d octets that is not the one frame any seed carries", len(p))
			}
		}
		if lvl := rx.Level(); math.IsNaN(lvl) || lvl < 0 || lvl > 1 {
			t.Errorf("Level() = %v after this audio", lvl)
		}
		if rx.Undecoded() < 0 || rx.HeaderFails() < 0 || rx.Bursts() < 0 {
			t.Errorf("a counter went negative: Undecoded %d, HeaderFails %d, Bursts %d", rx.Undecoded(), rx.HeaderFails(), rx.Bursts())
		}
	})
}

// llrsOf reads float64s out of fuzz input, so that the fuzzer can reach NaN,
// the infinities and the denormals as readily as ordinary values.
func llrsOf(data []byte) []float64 {
	out := make([]float64, len(data)/8)
	for i := range out {
		out[i] = math.Float64frombits(binary.LittleEndian.Uint64(data[8*i:]))
	}
	return out
}

func llrBytes(llr []float64) []byte {
	b := make([]byte, 8*len(llr))
	for i, v := range llr {
		binary.LittleEndian.PutUint64(b[8*i:], math.Float64bits(v))
	}
	return b
}

// FuzzDecodeBlock hands the block decoder soft bits of any value and any
// number. It must not panic, and what it accepts is a whole block, one that
// is itself again after being encoded and decoded clean: an acceptance with
// no block behind it is the one thing a decoder may never return.
func FuzzDecodeBlock(f *testing.F) {
	want := payload(blockBytes, 62)
	for _, rate34 := range []bool{false, true} {
		clean := strongLLR(encodeBlock(want, rate34))
		f.Add(llrBytes(clean), rate34)
		f.Add(llrBytes(clean[:len(clean)-1]), rate34)
		f.Add(llrBytes(append(clean, clean...)), rate34)
		f.Add(llrBytes(make([]float64, len(clean))), rate34)
		odd := append([]float64(nil), clean...)
		for i := range odd {
			switch i % 7 {
			case 0:
				odd[i] = math.NaN()
			case 1:
				odd[i] = math.Inf(1)
			case 2:
				odd[i] = math.Inf(-1)
			}
		}
		f.Add(llrBytes(odd), rate34)
	}
	f.Add([]byte{}, false)
	f.Add([]byte{1, 2, 3}, true)
	// Fewer trellis steps than the code's tail: the first thing this target
	// found, a slice bound of -5 in viterbi (see there).
	f.Add(llrBytes(make([]float64, 2)), false)
	f.Add(llrBytes(make([]float64, 2*tail)), false)
	f.Add(llrBytes(make([]float64, 2*tail+2)), false)

	f.Fuzz(func(t *testing.T, data []byte, rate34 bool) {
		if len(data) > 8*4*codedBitsPerBlock(false) {
			return
		}
		got, ok := decodeBlock(llrsOf(data), rate34)
		if !ok {
			return // refusing is always allowed
		}
		if len(got) != blockBytes {
			t.Fatalf("accepted a block of %d octets, want %d", len(got), blockBytes)
		}
		if again, ok := decodeBlock(strongLLR(encodeBlock(got, rate34)), rate34); !ok || !bytes.Equal(again, got) {
			t.Fatalf("accepted a block that does not survive being encoded and decoded again")
		}
	})
}

// FuzzDecodeHeader hands the header decoder cells and a channel estimate of
// any value, on each profile. It must not panic, and what it accepts is a
// 4-bit mode and a 12-bit length that say the same when sent clean.
func FuzzDecodeHeader(f *testing.F) {
	profs := Profiles()
	for pi, p := range profs {
		cells := headerCells(p, headerCodeword(4, 0x5A3))
		v := make([]float64, 0, 2*len(cells))
		for _, c := range cells {
			v = append(v, real(c), imag(c))
		}
		f.Add(llrBytes(v), uint8(pi), 1.0, 0.1)
		f.Add(llrBytes(v), uint8(pi), 0.0, 0.1)        // no channel at all
		f.Add(llrBytes(v), uint8(pi), 1.0, 0.0)        // no noise at all
		f.Add(llrBytes(v), uint8(pi), math.NaN(), 0.1) // an estimate that is not a number
		f.Add(llrBytes(v[:len(v)/2]), uint8(pi), 1.0, math.Inf(1))
		f.Add(llrBytes(make([]float64, len(v))), uint8(pi), 1.0, 0.1)
	}
	f.Add([]byte{}, uint8(0), 1.0, 1.0)

	f.Fuzz(func(t *testing.T, data []byte, prof uint8, gain, nv float64) {
		p := profs[int(prof)%len(profs)]
		// The receiver always hands over one cell a carrier, so the input
		// is laid over that many: short input leaves cells of zero.
		v := llrsOf(data)
		y := make([]complex128, p.nCar)
		h := make([]complex128, p.nCar)
		for i := range y {
			if 2*i+1 < len(v) {
				y[i] = complex(v[2*i], v[2*i+1])
			}
			h[i] = complex(gain, 0)
		}
		rx := newReceiver(p)
		mode, length, ok := rx.decodeHeader(y, h, nv)
		if !ok {
			return
		}
		if mode < 0 || mode > 15 || length < 0 || length > maxFrameBytes {
			t.Fatalf("accepted mode %d and length %d, outside the header's 4 and 12 bits", mode, length)
		}
		flat := make([]complex128, p.nCar)
		for i := range flat {
			flat[i] = 1
		}
		if m, l, ok := rx.decodeHeader(headerCells(p, headerCodeword(mode, length)), flat, 0.1); !ok || m != mode || l != length {
			t.Fatalf("accepted mode %d and length %d, which read back clean as %d, %d, ok %v", mode, length, m, l, ok)
		}
	})
}
