//go:build !windows

package main

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// tx interrupted part way identifies before it goes. txLoop's rule is tested
// with a stand-in for the send; what tells the rule that a keyup went out is
// cmdTX's own count of the radio's PTT edges, which no test ran. With the
// count lost, or never read, every send reports "not keyed": nothing is ever
// owed, and an interrupted run leaves the air without its callsign.
//
// The real binary, over a recording of hiss so that carrier sense clears,
// writing its audio nowhere and with no PTT device. The second frame is the
// first whose keyup carries no identification, so the run is interrupted
// once that one has gone out.
func TestTXInterruptedIdentifiesOnTheWayOut(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	cmd := exec.Command(buildSterna(t), "tx", "-mycall", "N0CALL", "-audio", "wav", "-in", longHissWAV(t),
		"-ptt", "none", "-count", "1000", "-interval", "10ms")
	p := startStopping(t, cmd, "msg=sent frame=2 ")
	p.signal(t, syscall.SIGINT)
	if err := p.wait(t); err != nil {
		t.Fatalf("tx exited with %v on an interrupt:\n%s", err, p.output())
	}
	out := p.output()
	// Frame 2 carries no identification, which is what leaves one owed. It
	// carries one only when tx does not know that frame 1's keyup, which
	// had it, went out.
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "msg=sent frame=2 ") && strings.Contains(l, "identified=") {
			t.Fatalf("frame 2 identified again: tx did not count frame 1's keyup as one that "+
				"went out, so it will never owe an identification either:\n%s", out)
		}
	}
	if !strings.Contains(out, `msg="identifying before stopping" call=N0CALL`) ||
		!strings.Contains(out, "msg=identified call=N0CALL") {
		t.Errorf("tx was interrupted after a keyup with no identification in it, and did not "+
			"identify before stopping:\n%s", out)
	}
}
