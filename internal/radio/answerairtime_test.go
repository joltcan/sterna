package radio

import (
	"testing"
	"time"

	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// The keyed times internal/arq's airtime bounds are derived from and SPEC
// §10.10.4 and §30.4.3 quote, between two six-letter callsigns, from the
// waveform's own durations at the shipped lead and tail.
func TestTheAirtimeBoundsFigures(t *testing.T) {
	size := func(f *wire.Frame) int {
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	path := wire.Path{Hops: []string{"SM2DIGI"}, Origin: "SM0ABC"}
	id := size(&wire.Frame{Type: wire.TypeID, Src: "SM0ABC", Payload: []byte("SM0ABC")})
	refusal := size(&wire.Frame{Type: wire.TypeConnAck, Session: 7, Src: "SM0ABC", Dst: "SM1XYZ", Reason: wire.ReasonBusy})
	denial := size(&wire.Frame{Type: wire.TypeDisc, Session: 7, Src: "SM0ABC", Dst: "SM1XYZ", Reason: wire.ReasonBusy})
	ackFrame := &wire.Frame{Type: wire.TypeAck, Session: 7}
	if err := wire.SetPath(ackFrame, path); err != nil {
		t.Fatal(err)
	}
	ack := size(ackFrame)
	const full = 448 // anyradio's frame
	for _, c := range []struct {
		profile *ofdm.Profile
		mode    string
		what    string
		sizes   []int
		want    time.Duration
	}{
		{ofdm.AnyRadio, "QPSK-1/2", "a refusal", []int{id, refusal}, 1210 * time.Millisecond},
		{ofdm.DataPort, "QPSK-1/2", "a refusal", []int{id, refusal}, 1070 * time.Millisecond},
		{ofdm.DataPortWide, "QPSK-1/2", "a refusal", []int{id, refusal}, 940 * time.Millisecond},
		{ofdm.AnyRadio, "BPSK-1/2", "a refusal", []int{id, refusal}, 1600 * time.Millisecond},
		{ofdm.AnyRadio, "QPSK-1/2", "a denial", []int{denial}, 840 * time.Millisecond},
		{ofdm.AnyRadio, "QAM16-3/4", "a full group", []int{full, full, full, full}, 4890 * time.Millisecond},
		{ofdm.AnyRadio, "QAM16-3/4", "a routed acknowledgement", []int{ack}, 780 * time.Millisecond},
	} {
		w, err := ofdm.NewWaveformProfile("QAM16-3/4", c.profile)
		if err != nil {
			t.Fatal(err)
		}
		r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, w, nil)
		for r.TxMode() != c.mode && r.StepDown() {
		}
		if r.TxMode() != c.mode {
			t.Fatalf("no rung %s", c.mode)
		}
		if got := r.KeyedTime(c.sizes).Round(10 * time.Millisecond); got != c.want {
			t.Errorf("%s at %s keys for %s; the documents say %s", c.what, c.mode, got, c.want)
		}
	}
}
