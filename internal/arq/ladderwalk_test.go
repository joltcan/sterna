package arq

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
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
// transmission.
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

func (d *deafPeer) Send(_ context.Context, _ []byte) error {
	d.mu.Lock()
	d.modes = append(d.modes, d.rungs[d.rung])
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

// The claim: a link is not declared lost until the most robust mode has been
// tried. Anything else throws away a session over arithmetic.
func TestASessionIsNotDeclaredLostAboveTheFloor(t *testing.T) {
	rungs := []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM64-1/2", "QAM64-3/4"}
	d := newDeafPeer(rungs)

	cfg := DefaultConfig()
	cfg.MyCall = "TESTA"
	cfg.AckTimeout = 20 * time.Millisecond
	// One retry against four rungs of descent: the budget alone cannot reach
	// the floor, which is the shape the real defaults have and the reason the
	// bug was invisible in a four-rung fake at Retries=4.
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

	// Never completes: nobody is answering. The error is the point.
	if err := sess.Send([]byte("does this reach the floor?")); err == nil {
		t.Fatal("a send to a station that never answers reported success")
	}

	got := d.sent()
	if len(got) == 0 {
		t.Fatal("nothing was transmitted at all")
	}
	if !contains(got, rungs[0]) {
		t.Errorf("the session was given up after trying %v — %s was never "+
			"transmitted at, and it is the rung most likely to be heard",
			compress(got), rungs[0])
	}
	// Bounded, and that bound is the other half of the change: earning an
	// attempt per new rung must not become an open-ended licence to keep
	// transmitting at a floor that is not working either.
	if max := cfg.Retries + 1 + len(rungs); len(got) > max {
		t.Errorf("%d transmissions for a ladder of %d rungs and %d retries; "+
			"the walk is meant to be bounded by the ladder, not unbounded: %v",
			len(got), len(rungs), cfg.Retries, compress(got))
	}
	t.Logf("walked %v", compress(got))
}

// Attempts are earned by finding a new rung, so a station already at its floor
// earns nothing and spends exactly the budget it was configured with. Without
// this the previous test could pass by simply retrying forever.
func TestAStationAtItsFloorEarnsNoExtraAttempts(t *testing.T) {
	d := newDeafPeer([]string{"BPSK-1/2"}) // nowhere to descend to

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

	if err := sess.Send([]byte("floor")); err == nil {
		t.Fatal("a send to a station that never answers reported success")
	}
	if got, want := len(d.sent()), cfg.Retries+1; got != want {
		t.Errorf("%d transmissions from the floor, want exactly %d: a rung that "+
			"cannot be descended from must not buy another attempt", got, want)
	}
}

// What the walk costs when nobody is there at all, written down because it is
// the price of this change and the maintainer should be able to see it without
// running anything.
//
// A station whose peer has vanished mid-session now transmits its way down the
// whole ladder before giving up, instead of stopping partway. With the shipped
// eight-rung ladder and the default five retries that is 13 transmissions
// where it used to be 6, and the extra ones go out at the slower modes, so the
// airtime grows by more than the count does.
//
// The judgement behind accepting that: a session declared lost is not the end
// of the transmitting. The client reconnects, which costs a fresh handshake
// and another full budget starting back at the ceiling, having learnt nothing
// — so stopping early mostly moves the airtime rather than saving it. This
// test exists so that if the judgement is revisited, the number being traded
// is on the table rather than in somebody's head.
func TestWhatTheLadderWalkCostsOnADeadLink(t *testing.T) {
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

	if err := sess.Send([]byte("nobody home")); err == nil {
		t.Fatal("a send to a station that never answers reported success")
	}

	got := len(d.sent())
	want := cfg.Retries + 1 + len(full) - 1 // the budget, plus one per rung descended
	if got != want {
		t.Errorf("a dead link cost %d transmissions, expected exactly %d "+
			"(%d retries + 1, plus %d rungs of descent): %s",
			got, want, cfg.Retries, len(full)-1, compress(d.sent()))
	}
	t.Logf("dead link costs %d transmissions: %s", got, compress(d.sent()))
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
