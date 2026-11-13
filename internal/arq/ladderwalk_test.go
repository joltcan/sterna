package arq

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A group that draws no reply steps down one rung per attempt, so the retry
// budget and the ladder's depth are secretly the same number. When the ladder
// is deeper than the budget, the session is declared lost partway down —
// having never transmitted at the rung most likely to work.
//
// It is not theoretical. On the simulated link at 3 dB, from a QAM64-3/4
// ceiling, the answerer test failed 10 runs in 20 and every single failure
// ended at QPSK-1/2: five attempts against six rungs, dying exactly one short
// of BPSK-1/2. The arithmetic is the whole bug.
//
// deafPeer is the cleanest statement of the conditions: a station whose frames
// go out and whose peer never answers, recording the mode of every
// transmission but the identifications. What is counted here is the walk of
// the data attempts, and a station identifies on its own schedule: ahead of a
// group once the interval has lapsed, and once more when the link is declared
// lost.
type deafPeer struct {
	mu    sync.Mutex
	modes []string
	rung  int
	rungs []string
	in    chan []byte
}

func newDeafPeer(rungs []string) *deafPeer {
	return &deafPeer{rung: len(rungs) - 1, rungs: rungs, in: make(chan []byte)}
}

func (d *deafPeer) Send(_ context.Context, raw []byte) error {
	d.mu.Lock()
	if f, err := wire.Decode(raw); err != nil || f.Type != wire.TypeID {
		d.modes = append(d.modes, d.rungs[d.rung])
	}
	d.mu.Unlock()
	return nil // transmitted, and nobody ever answers
}

func (d *deafPeer) SendBatch(ctx context.Context, frames [][]byte) error {
	for _, f := range frames {
		if err := d.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (d *deafPeer) Frames() <-chan []byte { return d.in }
func (d *deafPeer) Busy() bool            { return false }

func (d *deafPeer) TxMode() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.rungs[d.rung]
}

func (d *deafPeer) StepDown() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rung == 0 {
		return false
	}
	d.rung--
	return true
}

func (d *deafPeer) StepUp() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rung >= len(d.rungs)-1 {
		return false
	}
	d.rung++
	return true
}

func (d *deafPeer) sent() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.modes...)
}

// mustGiveUp sends to a station that will never answer and requires the
// session to conclude that, rather than transmitting forever.
//
// The deadline is the point. A retry bound that stops working does not produce
// a wrong answer, it produces no answer — the loop keeps retransmitting to
// nobody — and left to go test's own timeout that surfaces minutes later as an
// unrelated hang in whichever test was unlucky.
func mustGiveUp(t *testing.T, sess *Session, d *deafPeer, msg string) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- sess.Send([]byte(msg)) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a send to a station that never answers reported success")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the session never gave up: still going after %d transmissions, "+
			"so nothing is bounding the retries", len(d.sent()))
	}
}

// The claim: a link is not declared lost until the calling rung has been
// tried. Anything else throws away a session over arithmetic.
//
// The calling rung and not the floor, deliberately. atTheCallingRung argues it
// from this project's own measurements — the bottom rung is the most robust
// modulation but not the most robust *frame*, and a bring-up test decoded 6 of
// 6 at QPSK-1/2 over a path where BPSK-1/2 managed 1 of 18. It is also what
// Minstrel's fourth retry stage is for, and for the same stated reason: that
// rate carries the frames the link is set up with, so if it has stopped
// working the link is going away regardless.
func TestASessionIsNotDeclaredLostAboveTheCallingRung(t *testing.T) {
	rungs := []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM64-1/2", "QAM64-3/4"}
	calling := rungs[1]
	d := newDeafPeer(rungs)

	cfg := DefaultConfig()
	cfg.MyCall = "TESTA"
	cfg.AckTimeout = 20 * time.Millisecond
	// One retry against four rungs of descent: the budget alone cannot walk
	// that far, which is the shape the real defaults have and the whole reason
	// the last-ditch attempt exists.
	cfg.Retries = 1
	cfg.Adapt = true
	sess, err := New(cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	runStation(t, sess)

	sess.mu.Lock()
	sess.state, sess.peer, sess.sessID = StateConnected, "TESTZ", 0x99
	sess.mu.Unlock()

	mustGiveUp(t, sess, d, "does this reach the calling rung?")

	got := d.sent()
	if len(got) == 0 {
		t.Fatal("nothing was transmitted at all")
	}
	if !contains(got, calling) {
		t.Errorf("the session was given up after trying %v — %s was never "+
			"transmitted at, and it is the rung a call is made on",
			compress(got), calling)
	}
	if last := got[len(got)-1]; last != calling {
		t.Errorf("the last thing transmitted was %s, not %s: the final attempt "+
			"is the point, so it has to be the last one", last, calling)
	}
	t.Logf("walked %v", compress(got))
}

// A station with nowhere to descend to still stops, near the budget it was
// configured with. It gets the last-ditch attempt like any other — sendChunks
// grants it whether or not there is a more robust rung to make it at — but a
// ladder that cannot move must not buy it more than that one. Without this the
// previous test could be satisfied by retrying forever.
func TestAStationWithNowhereToGoStopsNearItsBudget(t *testing.T) {
	d := newDeafPeer([]string{"BPSK-1/2"}) // a one-rung ladder

	cfg := DefaultConfig()
	cfg.MyCall = "TESTA"
	cfg.AckTimeout = 20 * time.Millisecond
	cfg.Retries = 2
	cfg.Adapt = true
	sess, err := New(cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	runStation(t, sess)

	sess.mu.Lock()
	sess.state, sess.peer, sess.sessID = StateConnected, "TESTZ", 0x99
	sess.mu.Unlock()

	mustGiveUp(t, sess, d, "floor")
	// A range rather than an exact count: the budget is a span of time now, so
	// how many attempts fit inside it depends on what they cost. What must
	// hold is that it stops, and stops near what was configured rather than
	// running on because a rung it cannot reach keeps buying it more time.
	got := len(d.sent())
	if got < 2 || got > cfg.Retries+2 {
		t.Errorf("%d transmissions from a one-rung ladder with %d retries; "+
			"expected between 2 and %d", got, cfg.Retries, cfg.Retries+2)
	}
}

// What it costs when nobody is there at all, pinned so the number is on the
// table rather than in somebody's head.
//
// This is the figure the whole design argument turned on. An interim version
// of the fix earned the group an extra attempt for every new rung, which
// reached the bottom but cost **13 transmissions** on a dead link where the
// original buggy code cost 6 — and the extra ones went out at the slow modes,
// so the airtime grew by more than the count. Bounding by time instead, with
// one guaranteed attempt at the calling rung, gets both: the robust rung is
// always tried, and the dead-link cost is **back to about the configured
// budget**, because a walk that runs out of time stops walking.
//
// Asserted as a range, not an equality: the bound is a span of time now, so
// the count depends on what an attempt costs. The claims that matter are that
// it is close to the old cost rather than double it, and that the last thing
// tried is the calling rung.
func TestWhatADeadLinkCosts(t *testing.T) {
	full := []string{
		"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2",
		"QAM16-3/4", "QAM64-1/2", "QAM64-3/4", "QAM256-3/4",
	}
	d := newDeafPeer(full)

	cfg := DefaultConfig()
	cfg.MyCall = "TESTA"
	cfg.AckTimeout = 10 * time.Millisecond
	cfg.Adapt = true
	sess, err := New(cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	runStation(t, sess)

	sess.mu.Lock()
	sess.state, sess.peer, sess.sessID = StateConnected, "TESTZ", 0x99
	sess.mu.Unlock()

	mustGiveUp(t, sess, d, "nobody home")

	sent := d.sent()
	got := len(sent)
	// The interim count-based version cost Retries+1+7 here. Anything near
	// that means the budget has stopped bounding the walk.
	if ceiling := cfg.Retries + 3; got > ceiling {
		t.Errorf("a dead link cost %d transmissions, more than the %d a "+
			"time-bounded walk should need with %d retries; the budget is not "+
			"bounding it: %s", got, ceiling, cfg.Retries, compress(sent))
	}
	if last := sent[len(sent)-1]; last != full[1] {
		t.Errorf("the last attempt went out at %s, not the calling rung %s",
			last, full[1])
	}
	t.Logf("dead link costs %d transmissions: %s", got, compress(d.sent()))
}

// The line that announces the attempt beyond the budget says where it went.
// It said "at the most robust rung" whatever happened. The drop is made only
// when rate control has a ladder above the calling rung to drop from: with
// the mode pinned the attempt goes out where the group already is, and so
// does one from a walk with nowhere lower to go. The mode beside the sentence
// was right all along and the sentence was not, and the sentence is what an
// operator reads.
func TestTheLastAttemptIsLoggedWhereItWent(t *testing.T) {
	full := []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM64-1/2", "QAM64-3/4"}
	for _, tc := range []struct {
		name  string
		rungs []string
		adapt bool
		where string
		mode  string
	}{
		{"adapting, from above the calling rung", full, true, "at the calling rung", full[1]},
		{"adapting, on a ladder of one rung", full[:1], true, "at the rung already held", full[0]},
		{"with the mode pinned", full, false, "at the rung already held", full[4]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeafPeer(tc.rungs)
			cfg := DefaultConfig()
			cfg.MyCall = "TESTA"
			cfg.AckTimeout = 20 * time.Millisecond
			cfg.Retries = 1
			cfg.Adapt = tc.adapt
			sess, err := New(cfg, d)
			if err != nil {
				t.Fatal(err)
			}
			var log logBuf
			sess.SetLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo})))
			runStation(t, sess)

			sess.mu.Lock()
			sess.state, sess.peer, sess.sessID = StateConnected, "TESTZ", 0x99
			sess.mu.Unlock()

			mustGiveUp(t, sess, d, "where does the last attempt go?")

			var lines []string
			for _, l := range strings.Split(log.String(), "\n") {
				if strings.Contains(l, "one last attempt") {
					lines = append(lines, l)
				}
			}
			if len(lines) != 1 {
				t.Fatalf("%d lines announce the last attempt, want 1:\n%s", len(lines), log.String())
			}
			if want := `msg="retry budget spent; one last attempt, ` + tc.where + `"`; !strings.Contains(lines[0], want) {
				t.Errorf("the line does not say %s:\n%s", want, lines[0])
			}
			if want := " mode=" + tc.mode; !strings.HasSuffix(lines[0], want) {
				t.Errorf("the line does not end%s:\n%s", want, lines[0])
			}
			// And the line is true of the air: that is the rung the last
			// frame went out at.
			sent := d.sent()
			if last := sent[len(sent)-1]; last != tc.mode {
				t.Errorf("the last attempt went out at %s, and the line says %s: %s",
					last, tc.mode, compress(sent))
			}
		})
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// compress renders a transmission list as "MODE xN" runs, because the useful
// thing about it is the shape of the descent, not its length.
func compress(xs []string) string {
	var out []string
	for i := 0; i < len(xs); {
		j := i
		for j < len(xs) && xs[j] == xs[i] {
			j++
		}
		if j-i > 1 {
			out = append(out, xs[i]+" x"+strconv.Itoa(j-i))
		} else {
			out = append(out, xs[i])
		}
		i = j
	}
	return strings.Join(out, " -> ")
}
