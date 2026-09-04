package main

import (
	"strings"
	"testing"

	"sterna/internal/path"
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
	if msg := d.observe(10, 0, -13.8); msg != "" {
		t.Errorf("spoke after a single tick: %q — one burst that does not decode is "+
			"a door closing, not a deaf receiver", msg)
	}
	msg := d.observe(20, 0, -13.8)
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
	if again := d.observe(30, 0, -13.8); again != "" {
		t.Errorf("repeated itself on the next tick: %q", again)
	}

	// Quiet and deaf: same silence, different cause, and the advice must not
	// send the operator at a gain control that is already correct.
	var q deafWatch
	q.observe(10, 0, -40)
	msg = q.observe(20, 0, -40)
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
	r.observe(10, 0, -13.8)
	if m := r.observe(20, 0, -13.8); m == "" {
		t.Fatal("expected the first warning")
	}
	if m := r.observe(20, 3, -13.8); m != "" {
		t.Errorf("warned on a tick that decoded frames: %q", m)
	}
	r.observe(30, 0, -13.8)
	if m := r.observe(40, 0, -13.8); m == "" {
		t.Error("stayed silent when the receiver went deaf a second time; the warning " +
			"must re-arm once frames prove it was listening")
	}

	// The boundary is the crest factor, not a number picked to fit one night.
	var b deafWatch
	b.observe(10, 0, -(path.CrestGuardDB + 0.5))
	if m := b.observe(20, 0, -(path.CrestGuardDB + 0.5)); strings.Contains(m, "Reduce receive gain") {
		t.Errorf("blamed gain at %.1f dB of headroom, which is above the guard: %q",
			path.CrestGuardDB+0.5, m)
	}
}

// Bursts that do not advance are not evidence of anything: a station hearing
// a genuinely quiet channel must stay quiet itself.
func TestDeafWatchIsSilentOnAnIdleChannel(t *testing.T) {
	var d deafWatch
	for i := 0; i < 20; i++ {
		if msg := d.observe(7, 0, -70); msg != "" {
			t.Fatalf("tick %d: warned about an idle channel: %q", i, msg)
		}
	}
}
