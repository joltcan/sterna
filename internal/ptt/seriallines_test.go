//go:build linux || darwin

package ptt

import (
	"slices"
	"syscall"
	"testing"
)

// Which line each serial mode raises is the whole of what the mode means,
// and it is wired differently on each interface: a Digirig keys on RTS and
// has nothing connected to DTR, and an AIOC keys on DTR only while RTS is
// low (CLAUDE.md, "Hardware facts"). The serial tests asked only that keying
// asserted something, so "rts" raising DTR, or "dtr-rts" leaving RTS alone,
// passed all of them (audit 2026-12-27, radio-audio-08). Both fail silent on
// the air: the station never keys.
//
// Each mode is keyed from idle and from a port whose other line is already
// up, which is what makes "dtr-rts" visible: from idle RTS is low anyway and
// clearing it changes nothing.
func TestEachSerialModeRaisesExactlyItsLines(t *testing.T) {
	const rts, dtr = int32(syscall.TIOCM_RTS), int32(syscall.TIOCM_DTR)
	for _, tc := range []struct {
		mode string
		// other is the line the mode does not key on, raised before the key
		// in the second pass; keyed is what must be up after it in each.
		other                 int32
		keyed, keyedWithOther int32
	}{
		// rts and dtr say nothing about the other line and leave it be.
		{mode: "rts", other: dtr, keyed: rts, keyedWithOther: rts | dtr},
		{mode: "dtr", other: rts, keyed: dtr, keyedWithOther: dtr | rts},
		// dtr-rts is DTR with RTS held low, so RTS comes down.
		{mode: "dtr-rts", other: rts, keyed: dtr, keyedWithOther: dtr},
	} {
		for _, raised := range []bool{false, true} {
			y := &fakeTTY{t: t}
			k, err := newSerialKeyer("/dev/ttyFAKE0", tc.mode, y.open, y.place)
			if err != nil {
				t.Fatal(err)
			}
			p := y.last()
			if p.high != 0 {
				t.Fatalf("%s: opening the port left lines %#x asserted", tc.mode, p.high)
			}
			want := tc.keyed
			if raised {
				p.high, want = tc.other, tc.keyedWithOther
			}
			p.did = nil
			if err := k.Key(); err != nil {
				t.Fatal(err)
			}
			if p.high != want {
				t.Errorf("%s, other line up before the key %v: keying left lines %#x asserted, want %#x (RTS is %#x, DTR %#x)",
					tc.mode, raised, p.high, want, rts, dtr)
			}
			if tc.mode == "dtr-rts" {
				// Low before high: raised first, the radio sees both lines
				// up for a moment, which is not a state the mode has.
				order := []lineChange{{syscall.TIOCMBIC, rts}, {syscall.TIOCMBIS, dtr}}
				if !slices.Equal(p.did, order) {
					t.Errorf("dtr-rts keyed with %v; want RTS cleared, then DTR set", p.did)
				}
			}
			// The release drops both lines, whichever the mode keys on: it
			// is also what clears the pair an open raises.
			p.high = rts | dtr
			if err := k.Unkey(); err != nil {
				t.Fatal(err)
			}
			if p.high != 0 {
				t.Errorf("%s: the release left lines %#x asserted", tc.mode, p.high)
			}
			if err := k.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A mode that is not one of the three is refused before the port is opened:
// opening raises both lines, and there is then no mode to say which of them
// to drop first or what "released" means.
func TestAnUnknownSerialModeOpensNothing(t *testing.T) {
	y := &fakeTTY{t: t}
	if _, err := newSerialKeyer("/dev/ttyFAKE0", "cts", y.open, y.place); err == nil {
		t.Fatal("serial mode \"cts\" was accepted")
	}
	if y.opens != 0 {
		t.Errorf("the port was opened %d times for a mode that was refused", y.opens)
	}
}
