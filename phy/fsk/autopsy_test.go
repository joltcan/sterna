package fsk

// Temporary forensic harness for the 2026-07-28 Windows frame-loss hunt.
// Reads a -record capture and reports, for a given burst and every symbol
// phase, how far decoding got and where received bits diverge from the frame
// the burst should contain. Delete when the hunt is over.

import (
	"encoding/binary"
	"os"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy"
)

func expectedBits(payload []byte) []bool {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(payload)))
	body = append(body, payload...)
	body = binary.BigEndian.AppendUint16(body, phy.CRC16(body))
	var bits []bool
	for _, b := range body {
		for i := 7; i >= 0; i-- {
			bits = append(bits, b&(1<<uint(i)) != 0)
		}
	}
	return bits
}

func TestAutopsy(t *testing.T) {
	if os.Getenv("AUTOPSY") == "" {
		t.Skip("forensic harness; set AUTOPSY=1 to run")
	}
	samples, err := audio.ReadWAV("../../debug/10.wav")
	if err != nil {
		t.Fatal(err)
	}
	if w := os.Getenv("AUTOPSY_WAV"); w != "" {
		// Alternate evidence file: report sync positions for the named slots.
		samples, err := audio.ReadWAV(w)
		if err != nil {
			t.Fatal(err)
		}
		slots := []struct {
			name    string
			t0, t1  float64
			payload string
		}{
			{"slot1-alive", 2.10, 3.00, "Hejhejhej #1"},
			{"slot3-dead", 7.55, 8.40, "Hejhejhej #3"},
			{"slot5-alive", 13.00, 13.80, "Hejhejhej #5"},
		}
		for _, c := range slots {
			seg := samples[int(c.t0*48000):int(c.t1*48000)]
			want := expectedBits([]byte(c.payload))
			t.Run(c.name, func(t *testing.T) { autopsy(t, seg, want) })
		}
		return
	}

	m := New()
	synth, err := m.Modulate([]byte("Hejhejhej #4"))
	if err != nil {
		t.Fatal(err)
	}
	synthSeg := append(append(make([]int16, 4000), synth...), make([]int16, 4000)...)

	cases := []struct {
		name    string
		t0, t1  float64
		payload string
	}{
		{"synthetic", -1, -1, "Hejhejhej #4"},
		{"alive#4", 6.90, 7.40, "Hejhejhej #4"},
		{"dead#3", 5.70, 6.30, "Hejhejhej #3"},
		{"dead#7", 10.70, 11.30, "Hejhejhej #7"},
	}
	for _, c := range cases {
		seg := synthSeg
		if c.t0 >= 0 {
			seg = samples[int(c.t0*48000):int(c.t1*48000)]
		}
		want := expectedBits([]byte(c.payload))
		t.Run(c.name, func(t *testing.T) { autopsy(t, seg, want) })
	}
}

// autopsy replays the receiver's exact correlator over seg and, per phase,
// finds the sync, then compares every following bit with want.
func autopsy(t *testing.T, seg []int16, want []bool) {
	r := newReceiver()
	// soft decision per sample, exactly as Process computes it
	var bits [SamplesPerSymbol][]bool // per phase, in arrival order
	for _, s := range seg {
		v := float64(s)
		r.window[r.wpos] = v
		r.wpos = (r.wpos + 1) % SamplesPerSymbol
		if r.filled < SamplesPerSymbol {
			r.filled++
		}
		r.count++
		if r.filled < SamplesPerSymbol {
			continue
		}
		p := r.count % SamplesPerSymbol
		bits[p] = append(bits[p], r.correlate() > 0)
	}

	bestErr, bestPhase, syncSeen := -1, -1, 0
	for p := 0; p < SamplesPerSymbol; p++ {
		// hunt for sync exactly like phaseDecoder: 16-bit match with a
		// preamble byte before it
		var shift uint32
		for i, b := range bits[p] {
			shift <<= 1
			if b {
				shift |= 1
			}
			if uint16(shift) != syncWord {
				continue
			}
			if prev := byte(shift >> 16); prev != 0x55 && prev != 0xAA {
				continue
			}
			syncSeen++
			got := bits[p][i+1:]
			nerr, first := 0, -1
			for k := range want {
				if k >= len(got) {
					break
				}
				if got[k] != want[k] {
					nerr++
					if first < 0 {
						first = k
					}
				}
			}
			if bestErr < 0 || nerr < bestErr {
				bestErr, bestPhase = nerr, p
			}
			if nerr > 0 && nerr < 40 {
				t.Logf("phase %2d: sync at bit %d, %d/%d bit errors, first at %d", p, i, nerr, len(want), first)
			}
			break // first sync per phase
		}
	}
	t.Logf("phases with sync: %d/40; best phase %d with %d bit errors", syncSeen, bestPhase, bestErr)
	if bestErr > 0 && bestErr < len(want)/4 {
		// print error positions for the best phase in symbol terms
		t.Logf("(errors clustered => localized corruption; spread => timing/level)")
	}
}

// TestSyncTrace replays a whole capture through an exact copy of the decoder
// pipeline and logs every sync acceptance: position, phase, the length field
// read, and how long that phase stays deaf collecting the frame. Set
// TRACE_WAV=<absolute path>. It makes decoder deafness visible: a false sync
// in squelch hiss that reads a plausible garbage length parks that phase
// inFrame — blind to real preambles — for (32+8*len)/1200-baud seconds.
func TestSyncTrace(t *testing.T) {
	path := os.Getenv("TRACE_WAV")
	if path == "" {
		t.Skip("forensic harness; set TRACE_WAV=<file> to run")
	}
	samples, err := audio.ReadWAV(path)
	if err != nil {
		t.Fatal(err)
	}
	r := newReceiver()
	type tdec struct {
		shift   uint32
		inFrame bool
		bits    []bool
		want    int
		start   int
	}
	var ds [SamplesPerSymbol]tdec
	events := 0
	log := func(format string, args ...any) {
		if events < 20000 {
			t.Logf(format, args...)
		}
		events++
	}
	for si, s := range samples {
		v := float64(s)
		r.window[r.wpos] = v
		r.wpos = (r.wpos + 1) % SamplesPerSymbol
		if r.filled < SamplesPerSymbol {
			r.filled++
		}
		r.count++
		if r.filled < SamplesPerSymbol {
			continue
		}
		bit := r.correlate() > 0
		d := &ds[r.count%SamplesPerSymbol]
		if !d.inFrame {
			d.shift <<= 1
			if bit {
				d.shift |= 1
			}
			if uint16(d.shift) == syncWord {
				if prev := byte(d.shift >> 16); prev == 0x55 || prev == 0xAA {
					d.inFrame = true
					d.bits = d.bits[:0]
					d.want = 0
					d.start = si
				}
			}
			continue
		}
		d.bits = append(d.bits, bit)
		if d.want == 0 {
			if len(d.bits) < 16 {
				continue
			}
			length := int(bitsToBytes(d.bits[:16])[0])<<8 | int(bitsToBytes(d.bits[:16])[1])
			if length > maxPayload {
				d.inFrame = false
				continue // implausible length: freed immediately, harmless
			}
			d.want = 16 + length*8 + 16
			log("%8.3fs phase %2d sync, len=%4d -> deaf %5.2fs (until %7.3fs)",
				float64(d.start)/48000, r.count%SamplesPerSymbol, length,
				float64(d.want)/30.0, float64(d.start)/48000+float64(d.want)/30.0)
			continue
		}
		if len(d.bits) < d.want {
			continue
		}
		body := bitsToBytes(d.bits[:d.want])
		d.inFrame = false
		ok := false
		if len(body) >= 4 {
			got := binary.BigEndian.Uint16(body[len(body)-2:])
			ok = phy.CRC16(body[:len(body)-2]) == got
		}
		if ok {
			log("%8.3fs         GOOD FRAME decoded (%d bytes)", float64(si)/48000, len(body)-4)
		}
	}
	t.Logf("total plausible-length sync events: %d", events)
}
