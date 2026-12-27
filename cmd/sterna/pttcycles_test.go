package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// dropKeyer stands in for a serial or CM108 keyer. On the cycles named in
// drops its release succeeds only after a reopen, which the real keyers
// report by returning nil and raising their Recovered count; on the cycle
// named in fails the release does not go through at all.
type dropKeyer struct {
	cycle     int
	recovered int
	drops     map[int]bool
	fails     int
}

func (k *dropKeyer) Key() error { k.cycle++; return nil }
func (k *dropKeyer) Unkey() error {
	if k.cycle == k.fails {
		return errors.New("ptt: the transmitter could not be released")
	}
	if k.drops[k.cycle] {
		k.recovered++
	}
	return nil
}
func (k *dropKeyer) Close() error   { return nil }
func (k *dropKeyer) String() string { return "drop keyer" }
func (k *dropKeyer) Recovered() int { return k.recovered }

func runPTTCycles(t *testing.T, k *dropKeyer, cycles int) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := pttCycles(context.Background(), &out, k, time.Millisecond, time.Millisecond, cycles)
	return out.String(), err
}

// A cycle on which the interface dropped while keyed and came back is not
// printed as ok.
//
// Since the keyers reopen a dead device to release it, such a cycle returns
// nil from Unkey, where it used to stop the test with CHECK YOUR RADIO. The
// test printed "cycle N/M ok" and "with no hang" for it, which is the one
// fault -cycles is there to reproduce reading as a clean run.
func TestPTTCyclesSayWhenTheInterfaceDroppedAndCameBack(t *testing.T) {
	// One recovery already counted before the run is not this run's.
	out, err := runPTTCycles(t, &dropKeyer{recovered: 1, drops: map[int]bool{2: true, 4: true}}, 5)
	if err != nil {
		t.Fatalf("a run whose every release went through returned %v", err)
	}
	for cycle, dropped := range map[string]bool{"1/5": false, "2/5": true, "3/5": false, "4/5": true, "5/5": false} {
		var line string
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "cycle "+cycle+" ") {
				line = l
			}
		}
		if line == "" {
			t.Fatalf("no line for cycle %s:\n%s", cycle, out)
		}
		if got := strings.Contains(line, "INTERFACE DROPPED AND CAME BACK"); got != dropped {
			t.Errorf("cycle %s: dropped reported as %v, want %v: %q", cycle, got, dropped, line)
		}
		if got := strings.Contains(line, " ok "); got == dropped {
			t.Errorf("cycle %s: ok reported as %v, want %v: %q", cycle, got, !dropped, line)
		}
	}
	if strings.Contains(out, "with no hang") {
		t.Errorf("a run with two dropped cycles ended as a clean one:\n%s", out)
	}
	if !strings.Contains(out, "on 2 of them the interface dropped while keyed and came back") {
		t.Errorf("the closing line does not count the dropped cycles:\n%s", out)
	}
}

// A clean run reads as it always has: the harnesses and operators who know
// these lines see no change.
func TestPTTCyclesOnAnInterfaceThatStaysReadAsBefore(t *testing.T) {
	out, err := runPTTCycles(t, &dropKeyer{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, " ok  (keyed ") != 3 || !strings.Contains(out, "All 3 cycles completed in ") ||
		!strings.Contains(out, " with no hang.") || strings.Contains(out, "dropped") {
		t.Errorf("a clean three-cycle run printed:\n%s", out)
	}
	out, err = runPTTCycles(t, &dropKeyer{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Unkeyed. If the radio did not transmit, check the cable and the -ptt spec.") {
		t.Errorf("a clean single cycle printed:\n%s", out)
	}
}

// The single keyup an operator runs first says it too.
func TestASinglePTTCycleSaysWhenTheInterfaceDropped(t *testing.T) {
	out, err := runPTTCycles(t, &dropKeyer{drops: map[int]bool{1: true}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Unkeyed, but the interface dropped while keyed and came back") ||
		strings.Contains(out, "If the radio did not transmit") {
		t.Errorf("a single cycle that needed a reopen printed:\n%s", out)
	}
}

// A release that fails outright still stops the run with the radio named.
func TestAPTTCycleThatCannotReleaseStillStops(t *testing.T) {
	out, err := runPTTCycles(t, &dropKeyer{fails: 2}, 5)
	if err == nil || !strings.Contains(err.Error(), "CHECK YOUR RADIO") ||
		!strings.Contains(err.Error(), "cycle 2 of 5") {
		t.Fatalf("a failed release on cycle 2 returned %v\n%s", err, out)
	}
	if strings.Contains(out, "cycle 2/5") || strings.Contains(out, "cycle 3/5") {
		t.Errorf("the run went on past a release that failed:\n%s", out)
	}
}
