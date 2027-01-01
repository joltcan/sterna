package ofdm

import (
	"fmt"
	"math"
	"testing"
)

// testPayload is n octets that are not all alike, so no symbol of the burst
// is a degenerate one.
func testPayload(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i*37 + 11)
	}
	return p
}

// FrameDuration is the airtime of what Modulate produces: phy.Modem says so,
// and the link layer plans with the figure. It decides how many frames fit a
// transmission, whether a step down the ladder still fits the transmit-time
// budget, and when an acknowledgement is overdue. (The limit itself is
// enforced on the modulated samples, so a wrong figure cannot hold the
// transmitter keyed; it plans batches that are then refused, and mistimes
// retransmissions.)
//
// Nothing compared the two. The assertions on FrameDuration were "positive",
// "shrinks stepping up" and "under two seconds", and a figure that left out
// three of the four preamble symbols, 65 ms a frame, passed the tree.
//
// Every profile at every rung, at the payload sizes either side of a block
// boundary and at the largest; then down the ladder from each profile's top
// rung, where the block count stays and the mode moves. Compared in samples,
// to within one: the duration goes through a float and is cut to a
// nanosecond.
func TestFrameDurationIsTheModulatedLength(t *testing.T) {
	check := func(w *Waveform, n int) {
		t.Helper()
		pcm, err := w.Modulate(testPayload(n))
		if err != nil {
			t.Errorf("%s, %d octets: %v", w.Name(), n, err)
			return
		}
		claimed := w.FrameDuration(n).Seconds() * 48000
		if math.Abs(claimed-float64(len(pcm))) > 1 {
			t.Errorf("%s, %d octets: FrameDuration says %v, which is %.1f samples; Modulate produced %d",
				w.Name(), n, w.FrameDuration(n), claimed, len(pcm))
		}
	}
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{1, 32, 33, w.MaxPayload()} {
				check(w, n)
			}
		}
		w, err := NewWaveformProfile(Modes[len(Modes)-1].Name, p)
		if err != nil {
			t.Fatal(err)
		}
		for w.StepDown() {
			check(w, 33)
			check(w, w.MaxPayload())
		}
	}
}

// Two things about the level of a burst, of different standing.
//
// The requirement is SPEC 20.8.7's: a transmitter MUST NOT saturate its PCM
// output. No sample of any burst may sit at digital full scale.
//
// The figure is not a requirement. This implementation scales every burst to
// a peak of 13000, about -8 dBFS, and the same paragraph of the SPEC calls
// that the reference value and NOT normative (Appendix B, Q12: simulator
// headroom, not a safety limit); the comment on txPeak calls it a legitimate
// future per-radio tunable. It is pinned here all the same, as a regression
// guard and no more: the stations in service have had their drive and their
// -txgain set against bursts at this level, from the far end, since a
// station cannot hear its own overdeviation, and at 20000, 3.7 dB hotter
// into every one of them at its existing gain, the tree passed. Changing
// the level is allowed. It should be a decision, with those settings in
// mind, and not a side effect; hence the number written out and not taken
// from the constant. An independent implementation owes this test nothing.
func TestABurstPeaksAtTheLevelStationsAreSetAgainst(t *testing.T) {
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{1, w.MaxPayload()} {
				pcm, err := w.Modulate(testPayload(n))
				if err != nil {
					t.Fatal(err)
				}
				peak := 0
				for _, v := range pcm {
					if a := int(v); a > peak {
						peak = a
					} else if -a > peak {
						peak = -a
					}
				}
				if peak >= math.MaxInt16 {
					t.Errorf("%s, %d octets: the burst reaches digital full scale (%d); SPEC 20.8.7 forbids saturating the output", w.Name(), n, peak)
				}
				if peak != 13000 {
					t.Errorf("%s, %d octets: the burst peaks at %d; the reference level is 13000", w.Name(), n, peak)
				}
			}
		}
	}
}

// Name is a key, not a label. Capability records already in the field are
// keyed on "sterna-ofdm/<mode>" for the dataport profile, internal/radio
// tells the profiles apart by the prefix, and bench.Summarise keys its map on
// the whole string, so two profiles of one mode sharing a name would let one
// measurement stand in for both. The strings were asserted nowhere.
func TestWaveformNamesAreTheKeysInTheField(t *testing.T) {
	for _, c := range []struct {
		p    *Profile
		want string
	}{
		{DataPort, "sterna-ofdm/QPSK-1/2"},
		{AnyRadio, "sterna-ofdm-anyradio/QPSK-1/2"},
		{DataPortWide, "sterna-ofdm-dataport-wide/QPSK-1/2"},
	} {
		w, err := NewWaveformProfile("QPSK-1/2", c.p)
		if err != nil {
			t.Fatal(err)
		}
		if w.Name() != c.want {
			t.Errorf("the %s waveform is named %q, want %q", c.p.Name(), w.Name(), c.want)
		}
	}
	// NewWaveform is the dataport profile, and a waveform is named for the
	// rung it is on, not the one it was built at.
	w, err := NewWaveform("QAM16-3/4")
	if err != nil {
		t.Fatal(err)
	}
	if w.Name() != "sterna-ofdm/QAM16-3/4" {
		t.Errorf("NewWaveform(QAM16-3/4) is named %q", w.Name())
	}
	if w.StepDown(); w.Name() != "sterna-ofdm/QAM16-1/2" {
		t.Errorf("one rung down from QAM16-3/4 the waveform is named %q", w.Name())
	}

	seen := map[string]string{}
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			at := fmt.Sprintf("%s at %s", p.Name(), m.Name)
			if other, dup := seen[w.Name()]; dup {
				t.Errorf("%s and %s are both named %q", other, at, w.Name())
			}
			seen[w.Name()] = at
		}
	}
}

// The refusals on the transmit side that only other packages' tests reached,
// or none did. An unknown mode is an error and not a quiet fallback to some
// rung. SetPayloadBlocks ignores a count the frame header cannot describe
// (128 blocks is 4095 octets, the 12-bit length field's limit, with the last
// block part-used) and a count of nothing, wholly: neither the size nor the
// preference moves. And Modulate refuses a payload
// over MaxPayload at every rung, before a transmitter is keyed for it.
func TestTheTransmitSideRefusesWhatItCannotSend(t *testing.T) {
	if w, err := NewWaveform("NOT-A-MODE"); err == nil {
		t.Errorf("an unknown mode name built a %s waveform", w.Name())
	}

	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	max0 := w.MaxPayload()
	pref0, _ := w.PayloadHint()
	for _, n := range []int{0, -1, 129, 1 << 20} {
		w.SetPayloadBlocks(n)
		if pref, most := w.PayloadHint(); w.MaxPayload() != max0 || most != max0 || pref != pref0 {
			t.Errorf("SetPayloadBlocks(%d) moved the payload from %d (preferred %d) to %d (preferred %d); "+
				"a count the header cannot describe must change nothing", n, max0, pref0, w.MaxPayload(), pref)
		}
	}
	// On that waveform the preferred size is the largest, so a refused call
	// that nevertheless marked the size as the link layer's own choice (after
	// which PayloadHint prefers the maximum at every rung) would not show.
	// At the bottom of the ladder from a QAM64-3/4 ceiling the two differ:
	// the frame keeps its size in octets while the preference shrinks to
	// about a second of airtime.
	low, err := NewWaveform("QAM64-3/4")
	if err != nil {
		t.Fatal(err)
	}
	for low.StepDown() {
	}
	lowPref, lowMost := low.PayloadHint()
	if lowPref >= lowMost {
		t.Fatalf("%s from a QAM64-3/4 ceiling prefers %d of %d octets; the two must differ for this to show anything",
			low.Name(), lowPref, lowMost)
	}
	for _, n := range []int{0, -1, 129, 1 << 20} {
		low.SetPayloadBlocks(n)
		if pref, most := low.PayloadHint(); pref != lowPref || most != lowMost {
			t.Errorf("SetPayloadBlocks(%d), which is refused, moved the hint from %d of %d octets to %d of %d",
				n, lowPref, lowMost, pref, most)
		}
	}
	// And an accepted count does move it, which is what the refusals are
	// being told apart from.
	low.SetPayloadBlocks(2)
	if pref, most := low.PayloadHint(); pref != 64 || most != 64 {
		t.Errorf("after SetPayloadBlocks(2) the hint is %d of %d octets, want 64 of 64", pref, most)
	}

	if w.SetPayloadBlocks(128); w.MaxPayload() != 4095 {
		t.Errorf("after SetPayloadBlocks(128) MaxPayload is %d; 128 blocks is the header's 4095 octets", w.MaxPayload())
	}
	if w.SetPayloadBlocks(2); w.MaxPayload() != 64 {
		t.Errorf("after SetPayloadBlocks(2) MaxPayload is %d, want 64", w.MaxPayload())
	}

	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			if pcm, err := w.Modulate(testPayload(w.MaxPayload() + 1)); err == nil {
				t.Errorf("%s modulated %d octets, one over its MaxPayload, into %d samples", w.Name(), w.MaxPayload()+1, len(pcm))
			}
			if _, err := w.Modulate(testPayload(w.MaxPayload())); err != nil {
				t.Errorf("%s refused its own MaxPayload of %d octets: %v", w.Name(), w.MaxPayload(), err)
			}
		}
	}
}
