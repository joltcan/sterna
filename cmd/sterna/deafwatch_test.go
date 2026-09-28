package main

import (
	"math"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The state no other diagnostic can describe: the gate firing and nothing
// decoding.
//
// Measured on air 2026-09-04. A station sat at 126 bursts, zero frames and
// zero Undecoded, with RF arriving at -13.8 dBFS, and reported "frames=0"
// and nothing else — because a path report needs soundings, soundings need
// decoded frames, and there were none. Every verdict the analyser can reach,
// including the headroom guard added the same day, was silent in the one
// case that mattered. Its own input was overloaded, which was visible in two
// numbers the station was already printing side by side.
func TestDeafWatchSpeaksWhenNothingElseCan(t *testing.T) {
	// Loud and deaf: the on-air case. -13.8 dBFS is 13.8 dB of headroom,
	// under the waveform's crest factor.
	var d deafWatch
	if msg := d.observe(10, 0, 0, -13.8, math.NaN()); msg != "" {
		t.Errorf("spoke after a single tick: %q — one burst that does not decode is "+
			"a door closing, not a deaf receiver", msg)
	}
	msg := d.observe(20, 0, 0, -13.8, math.NaN())
	if msg == "" {
		t.Fatal("silent after two consecutive ticks of gating and not decoding")
	}
	if !strings.Contains(msg, "Reduce receive gain") {
		t.Errorf("loud-and-deaf did not name the gain: %q", msg)
	}
	if strings.Contains(msg, "same profile") {
		t.Errorf("blamed the profile while the input was overloaded: %q", msg)
	}
	// Said once, not every five seconds until the operator gives up reading.
	if again := d.observe(30, 0, 0, -13.8, math.NaN()); again != "" {
		t.Errorf("repeated itself on the next tick: %q", again)
	}

	// Quiet and deaf: same silence, different cause, and the advice must not
	// send the operator at a gain control that is already correct.
	var q deafWatch
	q.observe(10, 0, 0, -40, math.NaN())
	msg = q.observe(20, 0, 0, -40, math.NaN())
	if msg == "" {
		t.Fatal("silent when deaf with ample headroom")
	}
	if strings.Contains(msg, "Reduce receive gain") {
		t.Errorf("told an operator with %0.f dB of headroom to reduce gain: %q",
			40.0, msg)
	}
	if !strings.Contains(msg, "profile") {
		t.Errorf("did not name the profile mismatch, which is the other way to gate "+
			"energy and acquire none of it: %q", msg)
	}

	// A decode clears it, and a later deafness is reported again rather than
	// suppressed forever by the first one.
	var r deafWatch
	r.observe(10, 0, 0, -13.8, math.NaN())
	if m := r.observe(20, 0, 0, -13.8, math.NaN()); m == "" {
		t.Fatal("expected the first warning")
	}
	if m := r.observe(20, 0, 3, -13.8, math.NaN()); m != "" {
		t.Errorf("warned on a tick that decoded frames: %q", m)
	}
	r.observe(30, 0, 0, -13.8, math.NaN())
	if m := r.observe(40, 0, 0, -13.8, math.NaN()); m == "" {
		t.Error("stayed silent when the receiver went deaf a second time; the warning " +
			"must re-arm once frames prove it was listening")
	}

	// The boundary is the crest factor, not a number picked to fit one night.
	var b deafWatch
	b.observe(10, 0, 0, -(path.CrestGuardDB + 0.5), math.NaN())
	if m := b.observe(20, 0, 0, -(path.CrestGuardDB + 0.5), math.NaN()); strings.Contains(m, "Reduce receive gain") {
		t.Errorf("blamed gain at %.1f dB of headroom, which is above the guard: %q",
			path.CrestGuardDB+0.5, m)
	}
}

// Bursts that do not advance are not evidence of anything: a station hearing
// a genuinely quiet channel must stay quiet itself.
func TestDeafWatchIsSilentOnAnIdleChannel(t *testing.T) {
	var d deafWatch
	for i := 0; i < 20; i++ {
		if msg := d.observe(7, 0, 0, -70, math.NaN()); msg != "" {
			t.Fatalf("tick %d: warned about an idle channel: %q", i, msg)
		}
	}
}

// The failure that took an evening to name: a signal that only just clears
// the burst gate.
//
// Measured 2026-09-04. Received level and SNR both looked healthy — -56 dBFS
// against a -80 dBFS noise floor, 24 dB of SNR, and the modem's own path
// verdict said NONE. But the gate's floor estimate had risen to -71 dBFS, so
// its threshold sat at -58 dBFS and the signal cleared it by two decibels.
// At the gate's own 5.3 ms resolution the mask flickered on ordinary envelope
// variation, and a 1.576 s frame was handed to the demodulator as fragments
// of 0.374 s. Acquisition failed on every one because the frame was never
// whole in any of them: 37 bursts, 2 frames, zero Undecoded.
//
// Every other number on the station looked fine. The margin was the one that
// mattered and nothing printed it.
func TestDeafWatchNamesAThinGateMargin(t *testing.T) {
	var d deafWatch
	// 2 dB of margin, and a level with plenty of headroom so the overload
	// branch cannot be what fires.
	d.observe(10, 0, 0, -56, 2.0)
	msg := d.observe(20, 0, 0, -56, 2.0)
	if msg == "" {
		t.Fatal("silent while gating and not decoding with 2 dB of gate margin")
	}
	if !strings.Contains(msg, "burst gate") {
		t.Errorf("did not name the gate: %q", msg)
	}
	if strings.Contains(msg, "Reduce receive gain") {
		t.Errorf("told the operator to reduce gain when the signal is already too close "+
			"to the gate threshold — the opposite of the fix: %q", msg)
	}

	// Ample margin: the gate is not the story, and the advice must not
	// mention it.
	var w deafWatch
	w.observe(10, 0, 0, -56, 25.0)
	if m := w.observe(20, 0, 0, -56, 25.0); strings.Contains(m, "burst gate") {
		t.Errorf("blamed the gate at 25 dB of margin: %q", m)
	}

	// A thin margin AND an overloaded input: the gate comes first, because it
	// is the more certain diagnosis and its remedy is the opposite one.
	var b deafWatch
	b.observe(10, 0, 0, -5, 3.0)
	if m := b.observe(20, 0, 0, -5, 3.0); !strings.Contains(m, "burst gate") {
		t.Errorf("with both a thin margin and thin headroom, the gate must be named "+
			"first — its fix is to raise the level, and the overload advice would "+
			"send the operator the other way: %q", m)
	}
}

// A region the departure gate alone admitted stood BELOW the floor: an open
// squelch's hiss quieted by a carrier (see departureRatio in phy/ofdm). The
// margin on the status line is read from the tick's peak, and for such a
// region the peak is the hiss it sat under — so the margin and the headroom
// describe the idle channel, and gain advice drawn from them is advice about
// the wrong thing.
//
// The figures come from a synthetic weak carrier that quiets -30 dBFS hiss by
// 8 dB, the last case of phy/ofdm's
// TestQuietedBurstsCountWhatOnlyTheDepartureGateAdmitted: the gate's floor
// falls onto the carrier at about -38.7 dBFS, the hiss comes back under the
// threshold, and the peak of a five-second tick of that hiss, measured on the
// same audio, is near -17 dBFS — 8.7 dB over
// the gate, under the 10 dB the thin-margin branch asks for. That branch
// told the operator to raise receive gain, which lifts the hiss with the
// carrier and changes nothing.
func TestDeafWatchGivesNoGainAdviceForAQuietedRegion(t *testing.T) {
	const hissPeak, carrierFloor = -17.0, -38.7
	thin := hissPeak - (carrierFloor + ofdm.BurstThresholdDB)
	if thin >= gateMarginFloorDB {
		t.Fatalf("the case is not a thin margin (%.1f dB); the test proves nothing", thin)
	}
	noGainAdvice := func(t *testing.T, what, msg string) {
		t.Helper()
		if msg == "" {
			t.Fatalf("%s: silent while gating and decoding nothing — a quieting that "+
				"never decodes is still worth saying", what)
		}
		for _, bad := range []string{"Raise receive gain", "Reduce receive gain"} {
			if strings.Contains(msg, bad) {
				t.Errorf("%s: said %q about a region that sat under the hiss the level "+
					"was read from: %q", what, bad, msg)
			}
		}
		if !strings.Contains(msg, "carrier") || !strings.Contains(msg, "same profile") {
			t.Errorf("%s: did not say the region was a carrier quieting the hiss, or "+
				"name the profile, which is what is left to check: %q", what, msg)
		}
	}

	// Every burst of both ticks quieted, with the thin margin.
	var d deafWatch
	d.observe(10, 10, 0, hissPeak, thin)
	noGainAdvice(t, "thin margin", d.observe(20, 20, 0, hissPeak, thin))

	// A margin below zero, which the thin-margin message printed as a signal
	// that "clears the burst gate by only -5.3 dB" — and still named the gain.
	var n deafWatch
	n.observe(3, 3, 0, -45, -5.3)
	noGainAdvice(t, "negative margin", n.observe(6, 6, 0, -45, -5.3))

	// Hiss hot enough to leave less headroom than the crest factor: the
	// overload branch would name the gain, but a quieted region sits under
	// the hiss that peaked, so the peak says nothing about whether it was
	// overloaded.
	hot := -(path.CrestGuardDB - 2)
	var h deafWatch
	h.observe(4, 4, 0, hot, 30)
	noGainAdvice(t, "hot hiss", h.observe(8, 8, 0, hot, 30))

	// The two counters are read one after the other while the receiver runs,
	// so the quieted count can run ahead of the burst count it belongs to. A
	// tick whose quieted count moved at least as far is still all quieting.
	var r deafWatch
	r.observe(10, 11, 0, hissPeak, thin)
	noGainAdvice(t, "counters read apart", r.observe(20, 22, 0, hissPeak, thin))

	// A tick with one region over the threshold beside the quieted ones: its
	// peak is that region's, the margin describes it, and the thin-margin
	// advice stands — suppressing it would lose the one diagnosis the
	// margin exists for.
	var m deafWatch
	m.observe(10, 8, 0, -56, 2.0)
	if msg := m.observe(20, 17, 0, -56, 2.0); !strings.Contains(msg, "burst gate") ||
		!strings.Contains(msg, "Raise receive gain") {
		t.Errorf("a tick with a region over the threshold lost the thin-margin advice "+
			"because other regions were quieted: %q", msg)
	}

	// Judged on the tick that speaks, because the peak and the margin handed
	// in are that tick's: quieting first, then a region over the threshold.
	var o deafWatch
	o.observe(5, 5, 0, hissPeak, thin)
	if msg := o.observe(9, 5, 0, -56, 2.0); !strings.Contains(msg, "Raise receive gain") {
		t.Errorf("the speaking tick's own region stood over the threshold with 2 dB of "+
			"margin, and the advice for that was not given: %q", msg)
	}
}

// A route reaches the dialect in the form it specifies, and a typo in the
// operator's comma list is a typo rather than a refused call.
func TestSplitPath(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"sm2digi", []string{"SM2DIGI"}},
		{"SM2DIGI,SM3RLY", []string{"SM2DIGI", "SM3RLY"}},
		{" sm2digi , sm3rly ", []string{"SM2DIGI", "SM3RLY"}},
		{"SM2DIGI,", []string{"SM2DIGI"}},
		{",,", nil},
	} {
		got := splitPath(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("%q -> %v, want %v", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%q -> %v, want %v", tc.in, got, tc.want)
				break
			}
		}
	}
}
