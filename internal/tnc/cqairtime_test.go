package tnc

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// cqKeyed is how long the transmitter stays keyed for one general call from a
// station whose callsign is n characters long, on this waveform at the rung it
// stands on: the identification and the call in one transmission, as the link
// layer sends them, from key to unkey at the radio's defaults. ok is false
// where the waveform cannot carry one of the two frames at all.
//
// It is a count of the samples the modulator produces, so it is the same on
// every machine and every run.
func cqKeyed(t *testing.T, w *ofdm.Waveform, n int) (keyed time.Duration, ok bool) {
	t.Helper()
	call := strings.Repeat("A", n)
	bw := bwNarrow
	if w.Bandwidth() != "" {
		bw = w.Bandwidth()
	}
	id, err := (&wire.Frame{Type: wire.TypeID, Src: call, Payload: []byte(call)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	cq, err := (&wire.Frame{Type: wire.TypeCQ, Src: call, Dst: "CQ", Payload: []byte(bw)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	samples := 0
	for _, raw := range [][]byte{id, cq} {
		s, err := w.Modulate(raw)
		if err != nil {
			return 0, false
		}
		samples += len(s)
	}
	cfg := radio.DefaultConfig()
	audio := time.Duration(float64(samples) / float64(w.SampleRate()) * float64(time.Second))
	return cfg.TXDelay + audio + cfg.InterFrameGap + cfg.TXTail, true
}

// The figures the general-call interval is justified by, in cqMinInterval's
// comment and in docs/TNC.md, computed here so that they cannot drift from
// the waveform: a change to a frame's length, to the radio's defaults or to
// the interval that makes one of them untrue fails this test.
//
// `go test ./internal/tnc -run TestWhatTheGeneralCallIntervalCosts -v` prints
// the whole table, every profile at every rung.
func TestWhatTheGeneralCallIntervalCosts(t *testing.T) {
	// A client calling as often as it is allowed keys for one call, then
	// waits out the interval, which runs from the call's end.
	share := func(keyed time.Duration) float64 {
		return 100 * keyed.Seconds() / (keyed + cqMinInterval).Seconds()
	}
	sec := func(d time.Duration) float64 { return math.Round(d.Seconds()*100) / 100 }

	type worst struct {
		keyed time.Duration
		where string
	}
	note := func(w *worst, d time.Duration, where string) {
		if d > w.keyed {
			w.keyed, w.where = d, where
		}
	}
	// upTo10 and upTo24 are over every rung of every profile; ceiling is the
	// shipped QAM16-3/4 alone, where a station that has not yet held a
	// session stands. longest is the longest callsign each profile can
	// identify under at all: the identification carries the callsign twice,
	// as its source and as its payload, and has to fit one frame.
	//
	// A longer callsign never makes a shorter transmission, so the worst case
	// up to a length is the case at that length, and only the lengths the
	// documents name are modulated: every length took half a minute.
	var upTo10, upTo24, upToAny worst
	ceilMin, ceilMax := time.Hour, time.Duration(0)
	longest := map[string]int{}
	for _, p := range ofdm.Profiles() {
		w, err := ofdm.NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		fits := 0
		for n := 1; n <= wire.MaxCallsign; n++ {
			call := strings.Repeat("A", n)
			id, err := (&wire.Frame{Type: wire.TypeID, Src: call, Payload: []byte(call)}).Encode()
			if err != nil {
				t.Fatal(err)
			}
			if len(id) > w.MaxPayload() {
				break
			}
			fits = n
		}
		longest[p.Name()] = fits
		if fits == wire.MaxCallsign {
			// Nothing longer exists to be refused.
		} else if _, ok := cqKeyed(t, w, fits+1); ok {
			t.Fatalf("%s: a callsign of %d characters was modulated, past the %d its frame size allows",
				p.Name(), fits+1, fits)
		}
		for top := true; ; top = false {
			var row []string
			prev := time.Duration(0)
			for _, n := range []int{1, 3, 10, 11, 16, 24, 32, 64, 128, fits} {
				d, ok := cqKeyed(t, w, n)
				if !ok {
					t.Fatalf("%s at %s: a callsign of %d characters could not be modulated", p.Name(), w.Mode().Name, n)
				}
				if d < prev {
					t.Fatalf("%s at %s: %d characters keyed for less than a shorter callsign", p.Name(), w.Mode().Name, n)
				}
				prev = d
				where := fmt.Sprintf("%s at %s, %d characters", p.Name(), w.Mode().Name, n)
				note(&upToAny, d, where)
				if n <= 24 {
					note(&upTo24, d, where)
				}
				if n <= 10 {
					note(&upTo10, d, where)
					if top {
						ceilMin, ceilMax = min(ceilMin, d), max(ceilMax, d)
					}
				}
				row = append(row, fmt.Sprintf("%d:%.2fs/%.1f%%", n, sec(d), share(d)))
			}
			t.Logf("%-13s %-9s %s", p.Name(), w.Mode().Name, strings.Join(row, " "))
			if !w.StepDown() {
				break
			}
		}
	}
	t.Logf("longest callsign a station can identify under: %v", longest)

	check := func(what string, w worst, wantSec, wantShare float64, wantWhere string) {
		t.Helper()
		t.Logf("%s: %.2f s keyed, %.1f%% of the time (%s)", what, sec(w.keyed), share(w.keyed), w.where)
		if sec(w.keyed) != wantSec || math.Round(share(w.keyed)*10)/10 != wantShare ||
			!strings.HasPrefix(w.where, wantWhere) {
			t.Errorf("%s: %.2f s and %.1f%% (%s); cqMinInterval's comment and docs/TNC.md say "+
				"%.2f s and %.1f%% on %s", what, sec(w.keyed), share(w.keyed), w.where,
				wantSec, wantShare, wantWhere)
		}
	}
	check("callsigns up to 10 characters, slowest case", upTo10, 1.60, 5.1, "anyradio at BPSK-1/2")
	check("callsigns up to 24 characters, slowest case", upTo24, 2.42, 7.5, "anyradio at BPSK-1/2")
	check("the longest callsign that can be sent, slowest case", upToAny, wantLongestSec, wantLongestShare, wantLongestWhere)
	// The two intervals the comment compares thirty seconds with.
	for _, alt := range []struct {
		interval time.Duration
		want     float64
	}{{10 * time.Second, 13.8}, {60 * time.Second, 2.6}} {
		got := 100 * upTo10.keyed.Seconds() / (upTo10.keyed + alt.interval).Seconds()
		if math.Round(got*10)/10 != alt.want {
			t.Errorf("at %s the slowest ordinary call would key %.1f%% of the time; the comment says %.1f%%",
				alt.interval, got, alt.want)
		}
	}
	if w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio); err != nil {
		t.Fatal(err)
	} else if d, ok := cqKeyed(t, w, wantLongestAnyradio); !ok || sec(d) != 2.27 || math.Round(share(d)*10)/10 != 7.0 {
		t.Errorf("anyradio at QAM16-3/4, %d characters: %.2f s and %.1f%%; the comment says 2.27 s and 7.0%%",
			wantLongestAnyradio, sec(d), share(d))
	}
	// The lead is the one part of the keyed time that is not the radio's
	// default on every station: -txdelay sets it and the link layer lengthens
	// it during a session, both up to radio.MaxLeadTime, and a general call
	// is not refused during a session. The documents give the figures at the
	// default lead and this one at the longest.
	stretched := upTo10.keyed - radio.DefaultConfig().TXDelay + radio.MaxLeadTime
	t.Logf("callsigns up to 10 characters, slowest case, at the longest lead (%s): %.2f s keyed, %.1f%% of the time",
		radio.MaxLeadTime, sec(stretched), share(stretched))
	if radio.MaxLeadTime != 2*time.Second || sec(stretched) != 3.10 || math.Round(share(stretched)*10)/10 != 9.4 {
		t.Errorf("at the longest lead, %s, the slowest ordinary call keys for %.2f s, %.1f%% of the time; "+
			"cqMinInterval's comment and docs/TNC.md say 3.10 s and 9.4%% at a 2 s lead",
			radio.MaxLeadTime, sec(stretched), share(stretched))
	}
	if sec(ceilMin) != 0.86 || sec(ceilMax) != 0.94 {
		t.Errorf("at QAM16-3/4, callsigns up to 10 characters: %.2f to %.2f s; the documents say 0.86 to 0.94 s",
			sec(ceilMin), sec(ceilMax))
	}
	if got := math.Round(share(ceilMax)*10) / 10; got != 3.1 {
		t.Errorf("at QAM16-3/4 a caller keys %.1f%% of the time at most; the documents say 3.1%%", got)
	}
	if longest["anyradio"] != wantLongestAnyradio || longest["dataport"] != wire.MaxCallsign ||
		longest["dataport-wide"] != wire.MaxCallsign {
		t.Errorf("longest callsign per profile is %v; the documents say %d on anyradio and the "+
			"wire's %d on the others", longest, wantLongestAnyradio, wire.MaxCallsign)
	}
}

// The longest case: anyradio's frame holds an identification for a callsign
// of 218 characters and no longer.
const (
	wantLongestSec      = 9.67
	wantLongestShare    = 24.4
	wantLongestWhere    = "anyradio at BPSK-1/2"
	wantLongestAnyradio = 218
)
