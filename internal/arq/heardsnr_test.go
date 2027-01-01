package arq

import (
	"math"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/wire"
)

// heardFrom builds a session on tx, registers one identification frame from
// call, and returns the heard list.
func heardFrom(t *testing.T, tx Transceiver, call string) []HeardStation {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.noteHeard(&wire.Frame{Type: wire.TypeID, Src: call})
	return sess.Heard()
}

// The heard list said who and when and never how well. The figure is the one
// SN reports: signal-to-noise over the whole sample band, which is the
// in-band measurement less the profile's fixed gap (10.1 dB on 50 carriers).
func TestHeardCarriesTheSNROfTheStationsLastFrame(t *testing.T) {
	ea, _, _ := newPair()
	tx := newProbeStation(ea) // measures; its sounding is 21.5 dB in band on dataport

	got := heardFrom(t, tx, "W1AW")
	if len(got) != 1 || !got[0].SNRValid {
		t.Fatalf("heard = %+v; want W1AW with a signal-to-noise figure", got)
	}
	want := 21.5 - path.WidebandGapDB(50)
	if math.Abs(got[0].SNRdB-want) > 1e-9 {
		t.Errorf("SNR = %.3f dB, want the wideband figure %.3f", got[0].SNRdB, want)
	}
}

// No figure is better than a wrong one. Each of these is a frame registered
// with no measurement of it to be had, and each must leave the field unset
// rather than carry a number from somewhere else.
func TestHeardCarriesNoSNRItCannotStandBehind(t *testing.T) {
	ea, _, _ := newPair()

	// A transceiver that measures nothing: the simulated channel, or any
	// waveform without the capability.
	if got := heardFrom(t, ea, "W1AW"); len(got) != 1 || got[0].SNRValid {
		t.Errorf("a transceiver with no measurements gave %+v; want W1AW with no figure", got)
	}

	// The receiver's newest measurement is of a frame whose payload died.
	// The frame being registered decoded, so that measurement is of some
	// other frame, perhaps another station's.
	died := newProbeStation(ea)
	died.snd.Stage = phy.StageHeader
	if got := heardFrom(t, died, "W1AW"); len(got) != 1 || got[0].SNRValid {
		t.Errorf("a header-only measurement gave %+v; want W1AW with no figure", got)
	}

	// Nothing measured yet.
	none := newProbeStation(ea)
	none.measures = false
	if got := heardFrom(t, none, "W1AW"); len(got) != 1 || got[0].SNRValid {
		t.Errorf("no measurement gave %+v; want W1AW with no figure", got)
	}
}

// The figure belongs to the last frame, as the last-heard time does. A later
// frame with no measurement clears it: an old figure beside a new time would
// be read as the new frame's.
func TestHeardSNRFollowsTheLastFrame(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var h heardLog

	h.note("W1AW", t0, 11.4, true)
	h.note("W1AW", t0.Add(time.Second), 9.2, true)
	if got := h.snapshot(); !got[0].SNRValid || got[0].SNRdB != 9.2 || got[0].Frames != 2 {
		t.Fatalf("after two measured frames: %+v; want the second frame's 9.2 dB", got[0])
	}
	h.note("W1AW", t0.Add(2*time.Second), 0, false)
	if got := h.snapshot(); got[0].SNRValid {
		t.Fatalf("after an unmeasured frame: %+v; want no figure", got[0])
	}
	// And record, the form without a figure, is the same thing.
	h.note("SM5XYZ", t0, 3, true)
	h.record("SM5XYZ", t0.Add(time.Second))
	if got := h.snapshot(); got[0].Call != "SM5XYZ" || got[0].SNRValid {
		t.Fatalf("after record: %+v; want SM5XYZ with no figure", got[0])
	}
}
