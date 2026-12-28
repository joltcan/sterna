package ofdm

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/joltcan/sterna/phy"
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
	// The square wave on every profile: anyradio's receive highpass
	// overshoots its edges to twice full scale and the data-port profiles
	// have no highpass, so filed under dataport alone it never showed
	// Level() reading 2.1.
	for pi := range profs {
		f.Add(pcmBytes(square), uint16(0), uint8(pi))
	}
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
		// Level and the burst count are read after every chunk, as the
		// station reads them. Read once behind the half second of silence
		// that ends the run, the level was always nothing and its range
		// could not fail (review of 2026-12-28).
		var got [][]byte
		bursts := 0
		process := func(chunk []int16) {
			got = append(got, rx.Process(chunk)...)
			if lvl := rx.Level(); math.IsNaN(lvl) || lvl < 0 || lvl > 1 {
				t.Errorf("Level() = %v after a chunk of this audio, outside the 0..1 phy.Receiver promises", lvl)
			}
			if n := rx.Bursts(); n < bursts {
				t.Errorf("Bursts() went from %d to %d", bursts, n)
			} else {
				bursts = n
			}
		}
		for n := 480 + int(chunk)%9121; len(pcm) > 0; {
			process(pcm[:min(n, len(pcm))])
			pcm = pcm[min(n, len(pcm)):]
		}
		process(nil)
		for range 5 {
			process(make([]int16, 4800))
		}
		for _, p := range got {
			if !bytes.Equal(p, sent) {
				t.Errorf("delivered a frame of %d octets that is not the one frame any seed carries", len(p))
			}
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
// number. It must not panic, and what it accepts is a whole block whose
// check the soft bits themselves carry: an acceptance with no block behind
// it is the one thing a decoder may never return.
//
// The check is worked out again here, from the same soft bits through the
// same depuncturing and trellis, and compared in full. Asking instead that
// an accepted block survive being encoded and decoded clean asks nothing:
// any thirty-two octets do, and a decodeBlock that compared no CRC at all
// passed these seeds and the fuzzer (review of 2026-12-28).
// TestDecodeBlockChecksEveryCRCBit holds the compare bit by bit on one
// block; this holds it on whatever the fuzzer finds.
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
		info := viterbi(depuncture(llrsOf(data), motherBits(rate34), rate34))
		if len(info) < 8*(blockBytes+2) {
			t.Fatalf("accepted a block from %d decoded bits, fewer than a block and its check", len(info))
		}
		octets := make([]byte, blockBytes+2)
		for i := range 8 * len(octets) {
			octets[i/8] |= info[i] << (7 - i%8)
		}
		if !bytes.Equal(got, octets[:blockBytes]) {
			t.Fatalf("accepted a block that is not the one its soft bits decode to")
		}
		if sum, carried := phy.CRC16(got), uint16(octets[blockBytes])<<8|uint16(octets[blockBytes+1]); sum != carried {
			t.Fatalf("accepted a block whose CRC is %04x under soft bits that carry %04x", sum, carried)
		}
	})
}

// FuzzDecodeHeader hands the header decoder cells and a channel estimate of
// any value, on each profile. It must not panic, and what it accepts is the
// mode and length its cells decode to, under the check those cells carry.
//
// As in FuzzDecodeBlock the word and its check are worked out again here:
// the cells to soft bits, the scrambler of SPEC 20.8.4 taken off, the
// repeats folded, the trellis. A range check on the two fields and a clean
// read-back hold for any sixteen bits, and with the header's CRC compare
// removed this target accepted every input for 170,926 executions without
// a failure (review of 2026-12-28).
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
		soft := make([]float64, 0, 2*p.nCar)
		for i := range y {
			soft = append(soft, cellLLR(constFor(2), y[i]/h[i], nv)...)
		}
		descrambleLLR(soft, 0x1B3D)
		coded := make([]float64, 2*(16+16+tail))
		for i, v := range soft {
			coded[i%len(coded)] += v
		}
		bits := viterbi(coded)
		if len(bits) < 32 {
			t.Fatalf("accepted a header from %d decoded bits", len(bits))
		}
		var word, carried uint16
		for i := range 16 {
			word = word<<1 | uint16(bits[i])
			carried = carried<<1 | uint16(bits[16+i])
		}
		if mode != int(word>>12) || length != int(word&0xFFF) {
			t.Fatalf("accepted mode %d and length %d from cells that decode to the word %04x", mode, length, word)
		}
		if sum := phy.CRC16([]byte{byte(word >> 8), byte(word)}); sum != carried {
			t.Fatalf("accepted mode %d and length %d: the word's CRC is %04x and the cells carry %04x", mode, length, sum, carried)
		}
	})
}
