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

// stopKeyer is a dropKeyer whose run is stopped from inside it: the context is
// cancelled as cycle stopAt is keyed (duringHold) or as it is released. The
// stop has then arrived before the wait that follows begins, and pttCycles
// never outwaits a stop that has, so which wait is cut short does not depend
// on timing.
type stopKeyer struct {
	dropKeyer
	stopAt     int
	duringHold bool
	stop       context.CancelFunc
}

func (k *stopKeyer) Key() error {
	err := k.dropKeyer.Key()
	if k.duringHold && k.cycle == k.stopAt {
		k.stop()
	}
	return err
}

func (k *stopKeyer) Unkey() error {
	err := k.dropKeyer.Unkey()
	if !k.duringHold && k.cycle == k.stopAt {
		k.stop()
	}
	return err
}

// runStoppedPTTCycles stops the run at cycle stopAt, in its hold or in the gap
// after it.
func runStoppedPTTCycles(t *testing.T, drops map[int]bool, stopAt int, duringHold bool, cycles int) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k := &stopKeyer{dropKeyer: dropKeyer{drops: drops}, stopAt: stopAt, duringHold: duringHold, stop: cancel}
	var out bytes.Buffer
	if err := pttCycles(ctx, &out, k, time.Millisecond, time.Millisecond, cycles); err != nil {
		t.Fatalf("a stopped run whose every release went through returned %v", err)
	}
	return out.String()
}

// A drop on the cycle the operator interrupts is said.
//
// That is the likeliest sequence there is: the interface is seen to drop and
// Ctrl-C follows. The interrupted cycle has no line of its own, and the run
// printed only "Stopped during cycle 1 of N ... unkeyed." for it.
func TestAPTTRunStoppedDuringADroppedCycleSaysSo(t *testing.T) {
	for _, cycles := range []int{1, 5} {
		out := runStoppedPTTCycles(t, map[int]bool{1: true}, 1, true, cycles)
		if !strings.Contains(out, "Stopped during cycle 1 of ") ||
			!strings.Contains(out, "unkeyed, but the interface dropped while keyed and came back") ||
			!strings.Contains(out, pttDroppedAdvice) {
			t.Errorf("-cycles %d stopped during a hold whose release needed a reopen printed:\n%s", cycles, out)
		}
		if got := strings.Contains(out, "On 1 of the 1 cycles run the interface dropped"); got != (cycles > 1) {
			t.Errorf("-cycles %d: the count of dropped cycles printed is %v:\n%s", cycles, got, out)
		}
	}
}

// A run stopped early still gives the count and the advice for the cycles it
// did run, whichever wait the stop arrived in.
func TestAPTTRunStoppedEarlyStillCountsItsDroppedCycles(t *testing.T) {
	// Cycle 2 dropped and got its line; the stop comes in the hold of cycle 3,
	// which was fine.
	out := runStoppedPTTCycles(t, map[int]bool{2: true}, 3, true, 5)
	if !strings.Contains(out, "cycle 2/5 INTERFACE DROPPED AND CAME BACK") ||
		!strings.Contains(out, "keyed; unkeyed.\n") ||
		!strings.Contains(out, "On 1 of the 3 cycles run the interface dropped while keyed and came back.\n"+pttDroppedAdvice) {
		t.Errorf("a run stopped in the hold after a dropped cycle printed:\n%s", out)
	}
	// The stop comes in the gap that follows the dropped cycle.
	out = runStoppedPTTCycles(t, map[int]bool{2: true}, 2, false, 5)
	if !strings.Contains(out, "Stopped after cycle 2 of 5") ||
		!strings.Contains(out, "On 1 of the 2 cycles run the interface dropped while keyed and came back.\n"+pttDroppedAdvice) {
		t.Errorf("a run stopped in the gap after a dropped cycle printed:\n%s", out)
	}
}

// A stopped run on an interface that stayed reads as it always has.
func TestAPTTRunStoppedOnAnInterfaceThatStayedReadsAsBefore(t *testing.T) {
	for _, duringHold := range []bool{true, false} {
		out := runStoppedPTTCycles(t, nil, 2, duringHold, 5)
		if strings.Contains(out, "dropped") || !strings.Contains(out, "Stopped ") {
			t.Errorf("a clean stopped run (during hold: %v) printed:\n%s", duringHold, out)
		}
	}
}

// halfKeyer asserts the line and reports that keying failed, as rigctld does
// when it obeys "T 1" and its reply is lost. stuck makes the release fail.
type halfKeyer struct {
	up     bool
	unkeys int
	stuck  bool
}

func (k *halfKeyer) Key() error {
	k.up = true
	return errors.New("rig: reading reply to \"T 1\": i/o timeout")
}
func (k *halfKeyer) Unkey() error {
	k.unkeys++
	if k.stuck {
		return errors.New("rig: connecting to rigctld: connection refused")
	}
	k.up = false
	return nil
}
func (k *halfKeyer) Close() error   { return nil }
func (k *halfKeyer) String() string { return "half keyer" }

// ptt-test opens its keyer without the guard, and on a key that failed it
// returned with no release of its own, leaving that to the Close its caller
// defers. A key that fails may have keyed, so it releases there and then, and
// says which way the release went.
func TestPTTCyclesReleaseAKeyThatFailed(t *testing.T) {
	k := &halfKeyer{}
	var out bytes.Buffer
	err := pttCycles(context.Background(), &out, k, time.Millisecond, time.Millisecond, 3)
	if err == nil || !strings.Contains(err.Error(), "keying on cycle 1 of 3") {
		t.Fatalf("returned %v; want the keying error", err)
	}
	if k.up || k.unkeys != 1 {
		t.Fatalf("after a key that failed: keyed=%v, %d releases", k.up, k.unkeys)
	}
	if strings.Contains(err.Error(), "CHECK YOUR RADIO") {
		t.Errorf("the release went through and the error says to check the radio: %v", err)
	}
	if strings.Contains(out.String(), "Keyed") {
		t.Errorf("a key that failed was announced as keyed:\n%s", out.String())
	}

	k = &halfKeyer{stuck: true}
	err = pttCycles(context.Background(), &out, k, time.Millisecond, time.Millisecond, 1)
	if err == nil || !strings.Contains(err.Error(), "CHECK YOUR RADIO") ||
		!strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "i/o timeout") {
		t.Errorf("a failed key that could not be released returned %v", err)
	}
}
