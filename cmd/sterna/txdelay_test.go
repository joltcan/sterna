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
// The value itself is 500 ms because that is what measured FASTEST end to end,
// and the story is worth knowing before anyone lowers it again. Counting
// one-way frames says shorter is far better, consistently, over nine
// interleaved rounds. Moving a real file through ARQ says the opposite and
// says it decisively: 500 ms delivered 2000 bytes in 19 s where 200 ms never
// finished, stalling at 1740 with retries, in both interleaved positions.
//
// The one-way harness cannot see this setting. Its receiver never transmits,
// so it never has to recover from its own transmission — which is exactly what
// TXDelay buys at the far end.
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

	// Bracketed by what an END-TO-END transfer validated, not by the one-way
	// sweep. A real 2000-byte ARQ transfer completed at 500 ms in 19 s and
	// never completed at 200 ms; no value below 500 has been shown to carry a
	// session on this hardware, however good its one-way frame count looks.
	if radio.DefaultTXDelay < 500*time.Millisecond {
		t.Errorf("TXDelay default %v is below the only value shown to complete an ARQ "+
			"transfer. Counting one-way frames will tell you shorter is better and it "+
			"is measuring the wrong thing: the far station needs this long to recover "+
			"from its own transmission before it can hear a reply. Lower it only "+
			"against contrib/xfer-link.sh.", radio.DefaultTXDelay)
	}
}
