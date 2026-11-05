package main

import (
	"math"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/phy/ofdm"
)

// closedBusy is where carrier sense drew its line on a closed squelch: birch's
// on 2026-09-04, measured over the silence between transmissions. Anything
// the gate takes there stands far above it.
const closedBusy = -69.8

// closed is a tick on a closed squelch, the channel of the 2026-09-04
// measurements these tests began from.
func closed(bursts, frames int, peakDBFS, gateMarginDB float64) deafTick {
	return deafTick{bursts: bursts, frames: frames, peakDBFS: peakDBFS,
		gateMarginDB: gateMarginDB, busyDBFS: closedBusy}
}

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
	if msg := d.observe(closed(10, 0, -13.8, math.NaN())); msg != "" {
		t.Errorf("spoke after a single tick: %q — one burst that does not decode is "+
			"a door closing, not a deaf receiver", msg)
	}
	msg := d.observe(closed(20, 0, -13.8, math.NaN()))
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
	if again := d.observe(closed(30, 0, -13.8, math.NaN())); again != "" {
		t.Errorf("repeated itself on the next tick: %q", again)
	}

	// Quiet and deaf: same silence, different cause, and the advice must not
	// send the operator at a gain control that is already correct.
	var q deafWatch
	q.observe(closed(10, 0, -40, math.NaN()))
	msg = q.observe(closed(20, 0, -40, math.NaN()))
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
	// suppressed forever by the first one. The frame count is the station's
	// running total, so after the decode it stays where it got to.
	var r deafWatch
	r.observe(closed(10, 0, -13.8, math.NaN()))
	if m := r.observe(closed(20, 0, -13.8, math.NaN())); m == "" {
		t.Fatal("expected the first warning")
	}
	if m := r.observe(closed(20, 3, -13.8, math.NaN())); m != "" {
		t.Errorf("warned on a tick that decoded frames: %q", m)
	}
	r.observe(closed(30, 3, -13.8, math.NaN()))
	if m := r.observe(closed(40, 3, -13.8, math.NaN())); m == "" {
		t.Error("stayed silent when the receiver went deaf a second time; the warning " +
			"must re-arm once frames prove it was listening")
	}

	// The boundary is the crest factor, not a number picked to fit one night.
	var b deafWatch
	b.observe(closed(10, 0, -(path.CrestGuardDB + 0.5), math.NaN()))
	if m := b.observe(closed(20, 0, -(path.CrestGuardDB + 0.5), math.NaN())); strings.Contains(m, "Reduce receive gain") {
		t.Errorf("blamed gain at %.1f dB of headroom, which is above the guard: %q",
			path.CrestGuardDB+0.5, m)
	}
}

// The count handed to observe is the station's running total of frames, and
// observe read any non-zero total as "decoded this tick". So from the first
// frame a station ever decoded, every tick reset the watch, and the warning
// could never be given again for the life of the process — the case the
// warning exists for, a link that worked and then went deaf, was exactly the
// one it could not report. It was so from 542f1ad (2026-09-04) until found on
// 2026-09-28.
func TestDeafWatchReArmsAfterAStationHasDecoded(t *testing.T) {
	// A station that has decoded twelve frames, then goes deaf while the far
	// end keeps sending loud: the 2026-09-04 overload arriving mid-session.
	var d deafWatch
	d.observe(closed(20, 12, -40, 30))
	if m := d.observe(closed(30, 12, -13.8, 30)); m != "" {
		t.Errorf("spoke after a single tick: %q", m)
	}
	if m := d.observe(closed(40, 12, -13.8, 30)); !strings.Contains(m, "Reduce receive gain") {
		t.Errorf("silent, or not about the gain, after two ticks of loud gating with "+
			"the frame count stuck at 12: %q", m)
	}

	// The same on an open squelch, in the numbers birch logged on 2026-09-28
	// as alder's answers arrived inside its turnaround and died at the header:
	// five frames decoded, then bursts 9 -> 12 -> 15 and header failures
	// 0 -> 1 -> 2, the loudest held level the squelch tail at -15.5 dBFS
	// under carrier sense's -15.3.
	var o deafWatch
	g := func(bursts, hf int) deafTick {
		return deafTick{bursts: bursts, headerFails: hf, frames: 5, peakDBFS: -15.5,
			gateMarginDB: 76.7, busyDBFS: -15.3}
	}
	o.observe(g(9, 0))
	o.observe(g(12, 1))
	m := o.observe(g(15, 2))
	if !strings.Contains(m, "headers are being found and failing") {
		t.Errorf("did not report answers arriving and dying at the header: %q", m)
	}
	for _, bad := range []string{"Raise receive gain", "Reduce receive gain"} {
		if strings.Contains(m, bad) {
			t.Errorf("said %q with the loudest level no louder than the idle channel: %q", bad, m)
		}
	}
}

// A station on an open squelch gates its own hiss. At every turnover from
// transmit to receive the hiss comes back to a gate whose floor sat low
// through the keyup, and after a session the floor climbs back for some
// seconds; both are counted as bursts, and nothing arrived. Replayed over the
// kept runs of 2026-09-25 to 28, 11 of the 23 warnings the frame-count fix
// alone would have given came from runs like these, in which the far station
// never transmitted in either tick.
func TestDeafWatchIsSilentAboutItsOwnHiss(t *testing.T) {
	// alder calling birch, 2026-09-28 11:08:13-23 BST: alder's retransmissions
	// ended in both ticks, birch answered neither, and alder's bursts went
	// 19 -> 23 -> 26 on its hiss at -25.3 dBFS, under carrier sense's -21.1.
	var turn deafWatch
	for _, b := range []int{19, 23, 26, 30, 34} {
		if m := turn.observe(deafTick{bursts: b, frames: 4, peakDBFS: -25.3,
			gateMarginDB: 50.6, busyDBFS: -21.1}); m != "" {
			t.Fatalf("bursts=%d: warned about a station's own turnovers: %q", b, m)
		}
	}

	// alder after the session's last exchange, 11:00:24-39 BST: its gate floor
	// climbing -88.6 -> -61.4 -> -56.6 -> -55.7 dBFS, and bursts 58 -> 60 ->
	// 62 -> 63 while the capture was steady -33.5 dBFS hiss.
	var rec deafWatch
	for _, tk := range []struct {
		bursts       int
		peak, margin float64
	}{{58, -25.3, 50.3}, {60, -25.1, 23.3}, {62, -25.4, 18.3}, {63, -25.3, 17.4}} {
		if m := rec.observe(deafTick{bursts: tk.bursts, frames: 33, peakDBFS: tk.peak,
			gateMarginDB: tk.margin, busyDBFS: -21.0}); m != "" {
			t.Fatalf("bursts=%d: warned about the gate relearning its floor: %q", tk.bursts, m)
		}
	}
}

// A level that never rose above the idle channel describes the channel. On an
// open squelch that is every tick — FM quiets the hiss, so the signal
// arrives under it — and hiss hot enough to sit inside the crest factor, or a
// gate floor that tracks it closely, would otherwise draw gain advice about
// the hiss.
func TestDeafWatchGivesNoGainAdviceFromTheIdleChannel(t *testing.T) {
	for _, tc := range []struct {
		what         string
		peak, margin float64
	}{
		{"hot hiss inside the crest factor", -12, 40},
		{"a gate floor that tracks the hiss", -20, 3},
	} {
		var d deafWatch
		busy := tc.peak + 2 // the idle channel's own line, above its peaks
		d.observe(deafTick{bursts: 3, headerFails: 1, peakDBFS: tc.peak, gateMarginDB: tc.margin, busyDBFS: busy})
		m := d.observe(deafTick{bursts: 6, headerFails: 2, peakDBFS: tc.peak, gateMarginDB: tc.margin, busyDBFS: busy})
		if m == "" {
			t.Errorf("%s: silent while headers kept failing", tc.what)
			continue
		}
		for _, bad := range []string{"Raise receive gain", "Reduce receive gain"} {
			if strings.Contains(m, bad) {
				t.Errorf("%s: said %q about a level no louder than the idle channel: %q", tc.what, bad, m)
			}
		}
	}

	// Before carrier sense has measured the channel there is no line to
	// stand above, and no level advice either.
	var u deafWatch
	u.observe(deafTick{bursts: 3, headerFails: 1, peakDBFS: -5, gateMarginDB: 40, busyDBFS: math.NaN()})
	m := u.observe(deafTick{bursts: 6, headerFails: 2, peakDBFS: -5, gateMarginDB: 40, busyDBFS: math.NaN()})
	for _, bad := range []string{"Raise receive gain", "Reduce receive gain"} {
		if strings.Contains(m, bad) {
			t.Errorf("said %q with the idle channel unmeasured: %q", bad, m)
		}
	}
}

// Bursts that do not advance are not evidence of anything: a station hearing
// a genuinely quiet channel must stay quiet itself.
func TestDeafWatchIsSilentOnAnIdleChannel(t *testing.T) {
	var d deafWatch
	for i := 0; i < 20; i++ {
		if msg := d.observe(closed(7, 0, -70, math.NaN())); msg != "" {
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
	d.observe(closed(10, 0, -56, 2.0))
	msg := d.observe(closed(20, 0, -56, 2.0))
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
	w.observe(closed(10, 0, -56, 25.0))
	if m := w.observe(closed(20, 0, -56, 25.0)); strings.Contains(m, "burst gate") {
		t.Errorf("blamed the gate at 25 dB of margin: %q", m)
	}

	// A thin margin AND an overloaded input: the gate comes first, because it
	// is the more certain diagnosis and its remedy is the opposite one.
	var b deafWatch
	b.observe(closed(10, 0, -5, 3.0))
	if m := b.observe(closed(20, 0, -5, 3.0)); !strings.Contains(m, "burst gate") {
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
	// Carrier sense's line over that hiss, as birch drew it over its own.
	const hissBusy = -15.3
	thin := hissPeak - (carrierFloor + ofdm.BurstThresholdDB)
	if thin >= gateMarginFloorDB {
		t.Fatalf("the case is not a thin margin (%.1f dB); the test proves nothing", thin)
	}
	q := func(bursts, quieted int, peak, margin float64) deafTick {
		return deafTick{bursts: bursts, quieted: quieted, peakDBFS: peak,
			gateMarginDB: margin, busyDBFS: hissBusy}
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
	d.observe(q(10, 10, hissPeak, thin))
	noGainAdvice(t, "thin margin", d.observe(q(20, 20, hissPeak, thin)))

	// A margin below zero, which the thin-margin message printed as a signal
	// that "clears the burst gate by only -5.3 dB" — and still named the gain.
	var n deafWatch
	n.observe(q(3, 3, -45, -5.3))
	noGainAdvice(t, "negative margin", n.observe(q(6, 6, -45, -5.3)))

	// Hiss hot enough to leave less headroom than the crest factor: the
	// overload branch would name the gain, but a quieted region sits under
	// the hiss that peaked, so the peak says nothing about whether it was
	// overloaded.
	hot := -(path.CrestGuardDB - 2)
	var h deafWatch
	h.observe(q(4, 4, hot, 30))
	noGainAdvice(t, "hot hiss", h.observe(q(8, 8, hot, 30)))

	// The two counters are read one after the other while the receiver runs,
	// so the quieted count can run ahead of the burst count it belongs to. A
	// tick whose quieted count moved at least as far is still all quieting.
	var r deafWatch
	r.observe(q(10, 11, hissPeak, thin))
	noGainAdvice(t, "counters read apart", r.observe(q(20, 22, hissPeak, thin)))

	// A tick with one region over the threshold beside the quieted ones: its
	// peak is that region's, the margin describes it, and the thin-margin
	// advice stands — suppressing it would lose the one diagnosis the
	// margin exists for. A tick can only peak at -56 dBFS on a quiet
	// channel, so the idle line here is a closed squelch's.
	quiet := func(bursts, quieted int, peak, margin float64) deafTick {
		tk := q(bursts, quieted, peak, margin)
		tk.busyDBFS = closedBusy
		return tk
	}
	var m deafWatch
	m.observe(quiet(10, 8, -56, 2.0))
	if msg := m.observe(quiet(20, 17, -56, 2.0)); !strings.Contains(msg, "burst gate") ||
		!strings.Contains(msg, "Raise receive gain") {
		t.Errorf("a tick with a region over the threshold lost the thin-margin advice "+
			"because other regions were quieted: %q", msg)
	}

	// Judged on the tick that speaks, because the peak and the margin handed
	// in are that tick's: quieting first, then a region over the threshold.
	var o deafWatch
	o.observe(q(5, 5, hissPeak, thin))
	if msg := o.observe(quiet(9, 5, -56, 2.0)); !strings.Contains(msg, "Raise receive gain") {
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
		// Case folds in ASCII alone (SPEC §10.12): å stays å.
		{"sm2digå", []string{"SM2DIGå"}},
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

// Keyups no receiver can read: on air 2026-10-07 birch (anyradio, squelch
// open) heard six of alder's dataport keyups through two mic paths, where
// nobody decodes dataport, and said nothing. Only the first was quieted;
// after it the gate's floor sat on the receive mute, the rest were ordinary
// bursts under the hiss, and a foreign profile has no header to fail. These
// are birch's status ticks from that run (onair-P2, 13:10 CEST), its capture
// replayed through the receiver as live.
func TestDeafWatchHearsKeyupsNobodyCanRead(t *testing.T) {
	ticks := []deafTick{
		{bursts: 0, peakDBFS: -19.2, gateMarginDB: 0.5, busyDBFS: -15.3},
		{bursts: 0, peakDBFS: -19.2, gateMarginDB: 0.3, busyDBFS: -15.3},
		{bursts: 2, quieted: 2, peakDBFS: -19.7, gateMarginDB: 48.1, busyDBFS: -15.3, silentSpells: 1},
		{bursts: 4, quieted: 2, peakDBFS: -19.6, gateMarginDB: 59.9, busyDBFS: -15.3, silentSpells: 2},
		{bursts: 6, quieted: 2, peakDBFS: -18.0, gateMarginDB: 61.5, busyDBFS: -15.3, silentSpells: 3},
	}
	run := func(spells bool) string {
		var d deafWatch
		said := ""
		for _, tk := range ticks {
			if !spells {
				tk.silentSpells = 0
			}
			if m := d.observe(tk); m != "" {
				said = m
			}
		}
		return said
	}
	if m := run(false); m != "" {
		t.Fatalf("without the keyups carrier sense heard, this run is not the silent one it was live: %q", m)
	}
	msg := run(true)
	if msg == "" {
		t.Fatal("silent through five keyups carrier sense heard and nothing decoded")
	}
	if !strings.Contains(msg, "carrier") || !strings.Contains(msg, "same profile") {
		t.Errorf("did not say a carrier was arriving and name the profile to check: %q", msg)
	}
	for _, bad := range []string{"Raise receive gain", "Reduce receive gain"} {
		if strings.Contains(msg, bad) {
			t.Errorf("gave gain advice from a peak that is the hiss: %q", msg)
		}
	}
}

// Once the foreign-profile probe has named the far station's profile, the
// deafness is explained and the warning holds back until something decodes.
// On air 2026-10-07 birch on dataport heard alder's anyradio keyups, the probe
// named anyradio, and the next tick told the operator to reduce receive gain
// before looking anywhere else: switching transients, which ring longer
// through dataport's receive filter, read -8 dBFS. These are that run's ticks
// (onair-P1).
func TestDeafWatchDefersToANamedProfile(t *testing.T) {
	ticks := []deafTick{
		{bursts: 1, peakDBFS: -8.6, gateMarginDB: 47.8, busyDBFS: -13.7},
		{bursts: 8, peakDBFS: -8.2, gateMarginDB: 54.0, busyDBFS: -13.7, silentSpells: 1, foreignNamed: true},
		{bursts: 10, peakDBFS: -8.0, gateMarginDB: 63.3, busyDBFS: -13.7, silentSpells: 2, foreignNamed: true},
		{bursts: 12, peakDBFS: -8.0, gateMarginDB: 62.1, busyDBFS: -13.7, silentSpells: 3, foreignNamed: true},
	}
	var d deafWatch
	for i, tk := range ticks {
		if m := d.observe(tk); m != "" {
			t.Errorf("tick %d: spoke after the probe named the far station's profile: %q", i, m)
		}
	}
	// A frame decoded later means a compatible station is heard after all;
	// a deafness after that is a new one, and is reported.
	d.observe(deafTick{bursts: 12, frames: 1, peakDBFS: -19, busyDBFS: -13.7, silentSpells: 3, foreignNamed: true})
	d.observe(deafTick{bursts: 14, frames: 1, peakDBFS: -19, busyDBFS: -13.7, silentSpells: 4, foreignNamed: true})
	if m := d.observe(deafTick{bursts: 16, frames: 1, peakDBFS: -19, busyDBFS: -13.7, silentSpells: 5, foreignNamed: true}); m == "" {
		t.Error("held back a later deafness, after frames had decoded, because of the earlier verdict")
	}
}
