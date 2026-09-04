package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The registry's whole contract in one place: first and last heard survive
// re-hearing, frames are counted, and the order is most recently heard first.
// Times are passed in rather than read from a clock, so nothing here sleeps.
func TestHeardRecordsFirstLastAndCount(t *testing.T) {
	t0 := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var h heardLog

	h.record("SM0ABC", t0)
	h.record("W1AW", t0.Add(10*time.Second))
	h.record("SM0ABC", t0.Add(30*time.Second))

	got := h.snapshot()
	if len(got) != 2 {
		t.Fatalf("heard %d stations, want 2: %v", len(got), got)
	}
	// SM0ABC was heard last, so it comes first.
	if got[0].Call != "SM0ABC" || got[1].Call != "W1AW" {
		t.Fatalf("order = %s, %s; want most recently heard first", got[0].Call, got[1].Call)
	}
	if !got[0].First.Equal(t0) || !got[0].Last.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("SM0ABC first=%v last=%v; want first hearing preserved and last updated",
			got[0].First, got[0].Last)
	}
	if got[0].Frames != 2 || got[1].Frames != 1 {
		t.Fatalf("frame counts = %d, %d; want 2 and 1", got[0].Frames, got[1].Frames)
	}
}

// A callsign is the same station whatever case it arrives in — comparison is
// case-insensitive everywhere else in the tree, and a registry that lists
// sm0abc and SM0ABC separately would double-count every station whose
// operator retyped their configuration.
func TestHeardMatchesCallsignsCaseInsensitively(t *testing.T) {
	t0 := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var h heardLog

	h.record("sm0abc", t0)
	h.record("SM0ABC", t0.Add(time.Second))

	got := h.snapshot()
	if len(got) != 1 || got[0].Frames != 2 {
		t.Fatalf("case variants recorded as %d entries with counts %v; want one entry with 2 frames",
			len(got), got)
	}
	// record's comment promises the latest spelling survives — the station's
	// most recent transmission carries the operator's current choice — so the
	// promise gets an assertion, not just a comment.
	if got[0].Call != "SM0ABC" {
		t.Fatalf("registry kept spelling %q, want the most recently heard %q", got[0].Call, "SM0ABC")
	}
}

// The registry is bounded and evicts by recency of hearing, not by insertion
// order: on a busy channel the stations lost must be the ones least likely to
// still be there.
func TestHeardEvictsTheLeastRecentlyHeardAtTheCap(t *testing.T) {
	t0 := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var h heardLog

	for i := 0; i < heardCap; i++ {
		h.record(fmt.Sprintf("N%dCL", i), t0.Add(time.Duration(i)*time.Second))
	}
	// Re-hear the oldest station, promoting it; the least recently heard is
	// now N1CL.
	h.record("N0CL", t0.Add(time.Duration(heardCap)*time.Second))
	// One past the cap must evict.
	h.record("NEWEST", t0.Add(time.Duration(heardCap+1)*time.Second))

	got := h.snapshot()
	if len(got) != heardCap {
		t.Fatalf("registry holds %d entries, want the cap of %d", len(got), heardCap)
	}
	if got[0].Call != "NEWEST" {
		t.Fatalf("front is %s, want NEWEST", got[0].Call)
	}
	seen := map[string]bool{}
	for _, e := range got {
		seen[e.Call] = true
	}
	if seen["N1CL"] {
		t.Fatal("N1CL was the least recently heard and should have been evicted")
	}
	if !seen["N0CL"] {
		t.Fatal("N0CL was re-heard after N1CL and must have survived the eviction")
	}
}

// Our own callsigns never appear: the only way to hear ourselves is audio
// finding a path back into the capture device, and that is a fault to fix,
// not a station to list. Aliases count as us, in any case.
func TestHeardNeverRecordsOurOwnCallsigns(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	cfg.Aliases = []string{"SM0ABC-RMS"}
	sess, err := New(cfg, newMonitorTransceiver())
	if err != nil {
		t.Fatal(err)
	}

	for _, src := range []string{"SM0ABC", "sm0abc", "SM0ABC-RMS", ""} {
		sess.noteHeard(&wire.Frame{Type: wire.TypeID, Src: src})
	}
	sess.noteHeard(&wire.Frame{Type: wire.TypeAck}) // no callsign to attribute

	if got := sess.Heard(); len(got) != 0 {
		t.Fatalf("our own station appears in the heard list: %v", got)
	}

	// A genuinely other station still lands, or the filter is eating everyone.
	sess.noteHeard(&wire.Frame{Type: wire.TypeID, Src: "W1AW"})
	if got := sess.Heard(); len(got) != 1 || got[0].Call != "W1AW" {
		t.Fatalf("heard = %v; want exactly W1AW", got)
	}
}

// The hook sits before the forMe check, so traffic addressed to somebody else
// — and a bare identification naming no destination at all — still registers.
// This drives frames through a running session's receive loop rather than
// calling the recorder directly, because the point under test is where the
// hook lives, not what it does.
func TestHeardSeesFramesAddressedToOtherStations(t *testing.T) {
	ea, eb, _ := newPair()
	st := newStation(t, "W1AW", ea, true)

	for _, f := range []*wire.Frame{
		{Type: wire.TypeConnect, Src: "SM5XYZ", Dst: "SM0AAA", Session: 7},
		{Type: wire.TypeID, Src: "SM7BEACON"},
	} {
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := eb.Send(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := st.sess.Heard()
		if len(got) == 2 {
			seen := map[string]bool{}
			for _, e := range got {
				seen[e.Call] = true
			}
			if !seen["SM5XYZ"] || !seen["SM7BEACON"] {
				t.Fatalf("heard = %v; want SM5XYZ and SM7BEACON", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("heard = %v; want two stations recorded from the receive path", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
