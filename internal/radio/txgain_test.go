package radio

import (
	"context"
	"slices"
	"testing"

	"github.com/joltcan/sterna/phy/fsk"
)

// withinOne reports whether two runs of samples agree to one count each.
func withinOne(got, want []int16) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if d := int(got[i]) - int(want[i]); d < -1 || d > 1 {
			return false
		}
	}
	return true
}

// captureDevice keeps what was played.
type captureDevice struct {
	recordingDevice
	played []int16
}

func (d *captureDevice) Play(s []int16) error { d.played = slices.Clone(s); return nil }

// A sample that a positive -txgain pushes past full scale becomes full scale.
// Converted without the clamp it wraps to the other sign, which is a
// full-scale click in place of every peak. No test set a transmit gain at
// all, and the clamp could be removed with every one passing (audit
// 2026-12-27, radio-audio-12).
//
// A scaled sample may be one count off what exact arithmetic gives: the gain
// is a power computed in floating point and the conversion truncates, so a
// product that should be a whole number can land a hair under it. The
// saturated cases are exact, since full scale is not a product.
func TestTXGainSaturates(t *testing.T) {
	// 20*log10(2): a doubling.
	const double = 6.020599913279624
	for _, tc := range []struct {
		name  string
		db    float64
		in    []int16
		want  []int16
		exact bool
	}{
		{"a doubling within range", double, []int16{0, 10000, -10000, 16000, -16000},
			[]int16{0, 20000, -20000, 32000, -32000}, false},
		{"a doubling past full scale stops at it", double, []int16{16500, 20000, 32767, -16500, -20000, -32768},
			[]int16{32767, 32767, 32767, -32768, -32768, -32768}, true},
		{"far past full scale", 40, []int16{400, -400, 32767, -32768}, []int16{32767, -32768, 32767, -32768}, true},
		{"a halving", -double, []int16{20000, -20000, 32767, -32768, 0}, []int16{10000, -10000, 16383, -16384, 0}, false},
	} {
		in := slices.Clone(tc.in)
		got := applyTXGain(in, tc.db)
		// The saturated rows to the count: they were compared within one
		// like the rest, and a clamp at 32766 or at -32767 passed.
		if tc.exact && !slices.Equal(got, tc.want) || !withinOne(got, tc.want) {
			t.Errorf("%s (%+.2f dB): %v became %v, want %v", tc.name, tc.db, tc.in, got, tc.want)
		}
		if !slices.Equal(in, tc.in) {
			t.Errorf("%s: the caller's samples were changed in place: %v", tc.name, in)
		}
	}
	// No gain is no copy and no arithmetic: the modem's samples as they are.
	in := []int16{1, -2, 32767, -32768}
	if got := applyTXGain(in, 0); &got[0] != &in[0] || !slices.Equal(got, []int16{1, -2, 32767, -32768}) {
		t.Errorf("0 dB returned %v, want the same samples untouched", got)
	}
}

// And the configured gain is what reaches the sound card: the same frame at
// -txgain 0 and at a halving, sample for sample (to the one count above).
func TestTheConfiguredTXGainReachesTheSoundCard(t *testing.T) {
	played := func(db float64) []int16 {
		dev := &captureDevice{}
		cfg := DefaultConfig()
		cfg.TXDelay, cfg.TXTail = 0, 0
		cfg.BusyThreshold = 1.0 // never busy: nothing captures
		cfg.Persistence = 1.0
		cfg.TXGainDB = db
		r := New(cfg, dev, &recordingKeyer{}, fsk.New(), nil)
		if err := r.Send(context.Background(), []byte("a frame")); err != nil {
			t.Fatal(err)
		}
		return dev.played
	}
	plain, halved := played(0), played(-6.020599913279624)
	if len(plain) == 0 || len(halved) != len(plain) {
		t.Fatalf("%d samples at 0 dB and %d at -6 dB", len(plain), len(halved))
	}
	loud := false
	for i, s := range plain {
		if d := int(halved[i]) - int(s)/2; d < -1 || d > 1 {
			t.Fatalf("sample %d: %d at 0 dB is %d at -6 dB, want %d", i, s, halved[i], s/2)
		}
		loud = loud || s > 1000 || s < -1000
	}
	if !loud {
		t.Fatal("the frame is silence, so the comparison shows nothing")
	}
}
