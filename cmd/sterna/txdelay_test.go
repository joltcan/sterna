package main

import (
	"flag"
	"io"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/radio"
)

// The command and the radio package must ship the same TXDelay.
//
// They did not: the command shipped 500 ms and the radio package 150 ms, with
// a comment recommending 100 ms. Three numbers for the most expensive setting
// in the modem — charged once per transmission and so twice per round trip.
//
// The value itself is 500 ms and is NOT currently supported by a sound
// measurement — see radio.DefaultTXDelay. The ARQ transfer that chose it ran
// its acknowledgements across a path later found to be badly distorted, while
// the one-way sweep that argued for 150-200 ms ran in the healthy direction.
// Both values have an argument; neither has a clean measurement.
func TestTXDelayIsOneMeasuredNumber(t *testing.T) {
	var rf radioFlags
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rf.register(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if rf.txDelay != radio.DefaultTXDelay {
		t.Errorf("the command defaults TXDelay to %v and the radio package to %v; they drifted "+
			"apart once already and the gap cost 43%% of every round trip",
			rf.txDelay, radio.DefaultTXDelay)
	}
	if got := radio.DefaultConfig().TXDelay; got != radio.DefaultTXDelay {
		t.Errorf("radio.DefaultConfig uses %v rather than DefaultTXDelay %v", got, radio.DefaultTXDelay)
	}

	// NOT bracketed by a measurement, because there is not currently a sound
	// one, and a test that enforces an unjustified number is worse than a test
	// that enforces none.
	//
	// The 500 ms default rests on three interleaved ARQ transfers of
	// 2026-09-05 in which 200 ms never completed. Every acknowledgement in
	// those transfers crossed the alder->birch path, which was later found to be
	// carrying 3 frames for every 12 the forward path carried, because one
	// radio's audio was badly distorted. The winning 500 ms row is a single
	// completed transfer over that link.
	//
	// The one-way sweep that said the opposite — 150 to 200 ms delivering
	// 66-85% where 500 ms delivered 23-55% — ran in the healthy direction, so
	// its numbers are the sound ones and its conclusion is the one currently
	// unrefuted. It remains true that the sweep cannot see a turnaround; it is
	// no longer true that the transfer which overruled it was trustworthy.
	//
	// So both values have an argument and neither has a clean measurement.
	// This only holds the two constants together and keeps the value inside
	// the range anything has ever been measured at, until someone re-runs
	// contrib/xfer-link.sh on a link with both directions proven.
	if radio.DefaultTXDelay < 100*time.Millisecond || radio.DefaultTXDelay > 1*time.Second {
		t.Errorf("TXDelay default %v is outside every range this project has measured. "+
			"Below 100 ms the preamble is clipped and frames vanish silently; above a "+
			"second it is most of a round trip.", radio.DefaultTXDelay)
	}
}
