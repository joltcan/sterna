package main

import (
	"math"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/path"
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
	if msg := d.observe(10, 0, -13.8, math.NaN()); msg != "" {
		t.Errorf("spoke after a single tick: %q — one burst that does not decode is "+
			"a door closing, not a deaf receiver", msg)
	}
	msg := d.observe(20, 0, -13.8, math.NaN())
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
	if again := d.observe(30, 0, -13.8, math.NaN()); again != "" {
		t.Errorf("repeated itself on the next tick: %q", again)
	}

	// Quiet and deaf: same silence, different cause, and the advice must not
	// send the operator at a gain control that is already correct.
	var q deafWatch
	q.observe(10, 0, -40, math.NaN())
	msg = q.observe(20, 0, -40, math.NaN())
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
	r.observe(10, 0, -13.8, math.NaN())
	if m := r.observe(20, 0, -13.8, math.NaN()); m == "" {
		t.Fatal("expected the first warning")
	}
	if m := r.observe(20, 3, -13.8, math.NaN()); m != "" {
		t.Errorf("warned on a tick that decoded frames: %q", m)
	}
	r.observe(30, 0, -13.8, math.NaN())
	if m := r.observe(40, 0, -13.8, math.NaN()); m == "" {
		t.Error("stayed silent when the receiver went deaf a second time; the warning " +
			"must re-arm once frames prove it was listening")
	}

	// The boundary is the crest factor, not a number picked to fit one night.
	var b deafWatch
	b.observe(10, 0, -(path.CrestGuardDB + 0.5), math.NaN())
	if m := b.observe(20, 0, -(path.CrestGuardDB + 0.5), math.NaN()); strings.Contains(m, "Reduce receive gain") {
		t.Errorf("blamed gain at %.1f dB of headroom, which is above the guard: %q",
			path.CrestGuardDB+0.5, m)
	}
}

// Bursts that do not advance are not evidence of anything: a station hearing
// a genuinely quiet channel must stay quiet itself.
func TestDeafWatchIsSilentOnAnIdleChannel(t *testing.T) {
	var d deafWatch
	for i := 0; i < 20; i++ {
		if msg := d.observe(7, 0, -70, math.NaN()); msg != "" {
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
	d.observe(10, 0, -56, 2.0)
	msg := d.observe(20, 0, -56, 2.0)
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
	w.observe(10, 0, -56, 25.0)
	if m := w.observe(20, 0, -56, 25.0); strings.Contains(m, "burst gate") {
		t.Errorf("blamed the gate at 25 dB of margin: %q", m)
	}

	// A thin margin AND an overloaded input: the gate comes first, because it
	// is the more certain diagnosis and its remedy is the opposite one.
	var b deafWatch
	b.observe(10, 0, -5, 3.0)
	if m := b.observe(20, 0, -5, 3.0); !strings.Contains(m, "burst gate") {
		t.Errorf("with both a thin margin and thin headroom, the gate must be named "+
			"first — its fix is to raise the level, and the overload advice would "+
			"send the operator the other way: %q", m)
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
