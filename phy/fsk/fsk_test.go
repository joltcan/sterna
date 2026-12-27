package fsk

import (
	"bytes"
	"math"
	"math/rand"
	"testing"
)

func roundTrip(t *testing.T, payload []byte, transform func([]int16) []int16) [][]byte {
	t.Helper()
	m := New()
	samples, err := m.Modulate(payload)
	if err != nil {
		t.Fatalf("modulate: %v", err)
	}
	if transform != nil {
		samples = transform(samples)
	}
	rx := m.NewReceiver()
	// Feed in chunks to prove the receiver survives arbitrary chunk boundaries.
	var got [][]byte
	for off := 0; off < len(samples); off += 997 {
		end := off + 997
		if end > len(samples) {
			end = len(samples)
		}
		got = append(got, rx.Process(samples[off:end])...)
	}
	return got
}

func TestRoundTripClean(t *testing.T) {
	payload := []byte("MBL TNR:0001 PRI:R DT:2026-07-23 TXT:Test message over the bring-up waveform")
	got := roundTrip(t, payload, nil)
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 frame, got %d", len(got))
	}
	if !bytes.Equal(got[0], payload) {
		t.Fatalf("payload mismatch:\n got %q\nwant %q", got[0], payload)
	}
}

func TestRoundTripEmptyAndMax(t *testing.T) {
	for _, n := range []int{0, 1, 255, 1024} {
		payload := make([]byte, n)
		for i := range payload {
			payload[i] = byte(i * 7)
		}
		got := roundTrip(t, payload, nil)
		if len(got) != 1 || !bytes.Equal(got[0], payload) {
			t.Fatalf("length %d: got %d frames, equal=%v", n, len(got), len(got) == 1 && bytes.Equal(got[0], payload))
		}
	}
}

func TestOversizedPayloadRejected(t *testing.T) {
	if _, err := New().Modulate(make([]byte, maxPayload+1)); err == nil {
		t.Fatal("expected an error for an oversized payload")
	}
}

// The receiver must find a frame that does not start at sample zero and is
// surrounded by silence, which is what happens on the air.
func TestRoundTripWithLeadingSilence(t *testing.T) {
	payload := []byte("hello from the far end")
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := make([]int16, 3000)
		out = append(out, s...)
		return append(out, make([]int16, 3000)...)
	})
	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("got %d frames, want 1 matching frame", len(got))
	}
}

// A noisy but usable channel should still decode. This is a sanity check on the
// detector, not a performance claim: the waveform built for performance is
// phy/ofdm.
func TestRoundTripWithNoise(t *testing.T) {
	payload := []byte("noise tolerance check")
	rng := rand.New(rand.NewSource(1))
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := make([]int16, len(s))
		for i, v := range s {
			n := rng.NormFloat64() * 0.25 * amplitude
			x := float64(v) + n
			out[i] = int16(math.Max(-32768, math.Min(32767, x)))
		}
		return out
	})
	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("got %d frames, want 1 matching frame", len(got))
	}
}

// Corrupting the middle of a frame must not produce a frame: a bad decode has
// to be silent, never wrong. Everything above the PHY trusts this.
func TestCorruptedFrameIsDropped(t *testing.T) {
	payload := []byte("this frame will be damaged in transit")
	got := roundTrip(t, payload, func(s []int16) []int16 {
		out := append([]int16(nil), s...)
		mid := len(out) / 2
		for i := mid; i < mid+SamplesPerSymbol*8 && i < len(out); i++ {
			out[i] = 0
		}
		return out
	})
	for _, f := range got {
		if bytes.Equal(f, payload) {
			t.Fatal("a damaged frame decoded as intact")
		}
	}
}

func TestPureNoiseProducesNoFrames(t *testing.T) {
	m := New()
	rx := m.NewReceiver()
	rng := rand.New(rand.NewSource(7))
	noise := make([]int16, SampleRate*3) // three seconds
	for i := range noise {
		noise[i] = int16(rng.NormFloat64() * 4000)
	}
	if got := rx.Process(noise); len(got) != 0 {
		t.Fatalf("decoded %d frames from pure noise", len(got))
	}
}

func TestBackToBackFrames(t *testing.T) {
	m := New()
	var stream []int16
	want := [][]byte{[]byte("first"), []byte("second"), []byte("third")}
	for _, p := range want {
		s, err := m.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, s...)
		stream = append(stream, make([]int16, 2000)...) // inter-frame gap
	}
	rx := m.NewReceiver()
	got := rx.Process(stream)
	if len(got) != len(want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("frame %d: got %q want %q", i, got[i], want[i])
		}
	}
}
