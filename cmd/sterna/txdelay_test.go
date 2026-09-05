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
// a comment recommending 100 ms. Three numbers, none measured, for the most
// expensive setting in the modem — it is charged once per transmission and so
// twice per round trip, which at 500 ms was 43% of a full-frame exchange.
//
// Measured over the radios with contrib/txdelay-sweep.sh, interleaved: 500 ms
// delivered 23-55% where 150-200 ms delivered 66-85%, losing in all nine
// rounds, while 100 ms delivered nothing at all. Longer is worse as well as
// slower, and there is a cliff just below.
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

	// Bracketed by what was measured. Below 150 ms the sweep found a cliff at
	// 100 ms where the preamble is clipped and frames vanish silently; above
	// 300 ms delivery was measurably worse in every round. A default outside
	// that window is not supported by any measurement this project has taken.
	if radio.DefaultTXDelay < 150*time.Millisecond {
		t.Errorf("TXDelay default %v is within 50 ms of the measured cliff at 100 ms, where "+
			"the burst arrives at full strength and decodes as nothing", radio.DefaultTXDelay)
	}
	if radio.DefaultTXDelay > 300*time.Millisecond {
		t.Errorf("TXDelay default %v is in the range the sweep measured as worse, and it is "+
			"charged twice per round trip", radio.DefaultTXDelay)
	}
}
