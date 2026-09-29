package arq

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// The poll and its repeats, one rung down.
//
// Measured on the air 2026-09-29: sixteen 2000-byte transfers opening at
// QAM16-3/4 on a path with no margin for it. 41 of 78 frames failed at that
// rung and none of 54 at QAM16-1/2. Transfer time was decided by the polled
// frames: when one died no reply came, and the sender waited AckTimeout for
// each of the group's four frames — 16 s. The twelve runs where that happened
// took 39-54 s, against 19-26 s for the four where it never did. A frame
// repeated at the rung it had failed at failed again on the same block.
//
// These drive the session over an in-memory channel whose loss rule sees the
// rung each frame went at, so each claim is pinned without a waveform.

// ladderNames8 is the ofdm ladder, bottom first. The fakes open at its
// QAM16-3/4 rung, as the measured transfers did.
var ladderNames8 = []string{
	"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2",
	"QAM16-3/4", "QAM64-1/2", "QAM64-3/4", "QAM256-3/4",
}

const (
	rungTop  = "QAM16-3/4" // where the fakes open, and their ceiling
	rungDown = "QAM16-1/2" // one below it
)

// dataTx is one data frame as it left the transmitter.
type dataTx struct {
	seq  uint16
	rung string
	poll bool
	copy int // how many times this sequence number went out before
	tx   int // which transmission carried it, counted from 1
}

// rungedEndpoint is one end of the in-memory channel with a mode ladder whose
// batches may put each frame at its own rung, as internal/radio's SendBatchAt
// does, and a loss rule that sees the rung. It records every data frame it
// puts on the air.
type rungedEndpoint struct {
	*endpoint

	mu    sync.Mutex
	idx   int // current rung, an index into ladderNames8
	ceil  int
	lose  func(d dataTx) bool
	sent  []dataTx
	seen  map[uint16]int
	txs   int
	named int // transmissions that named at least one rung below the current
	// airtime, when set, is one frame's duration at each rung and budget the
	// transmit-time limit a whole transmission must fit, as the radio's
	// MaxTransmit is; refused counts transmissions turned away for it.
	airtime map[string]time.Duration
	budget  time.Duration
	refused int
}

func newRunged(e *endpoint, lose func(d dataTx) bool) *rungedEndpoint {
	top := rungIndex(rungTop)
	return &rungedEndpoint{endpoint: e, idx: top, ceil: top, lose: lose, seen: map[uint16]int{}}
}

func rungIndex(name string) int {
	for i, n := range ladderNames8 {
		if n == name {
			return i
		}
	}
	return -1
}

func (e *rungedEndpoint) TxMode() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ladderNames8[e.idx]
}

// StepDown refuses a rung whose frame would not fit a transmission, as
// Radio.StepDown does.
func (e *rungedEndpoint) StepDown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.idx == 0 {
		return false
	}
	if e.budget > 0 && e.airtime[ladderNames8[e.idx-1]] > e.budget {
		return false
	}
	e.idx--
	return true
}

func (e *rungedEndpoint) StepUp() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.idx >= e.ceil {
		return false
	}
	e.idx++
	return true
}

func (e *rungedEndpoint) Send(ctx context.Context, frame []byte) error {
	return e.transmit(ctx, [][]byte{frame}, nil)
}

func (e *rungedEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	return e.transmit(ctx, frames, nil)
}

func (e *rungedEndpoint) SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error {
	if modes != nil && len(modes) != len(frames) {
		return fmt.Errorf("%d rungs for %d frames", len(modes), len(frames))
	}
	return e.transmit(ctx, frames, modes)
}

func (e *rungedEndpoint) BatchFitsAt(sizes []int, modes []string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fits(len(sizes), modes)
}

func (e *rungedEndpoint) MaxBatch(sizes []int) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k := len(sizes); k > 1; k-- {
		if e.fits(k, nil) {
			return k
		}
	}
	return 1
}

// fits judges n frames at the rungs modes names under the budget. Called with
// mu held.
func (e *rungedEndpoint) fits(n int, modes []string) bool {
	if e.budget <= 0 {
		return true
	}
	var d time.Duration
	for i := 0; i < n; i++ {
		d += e.airtime[e.rungFor(modes, i)]
	}
	return d <= e.budget
}

// rungFor is the rung frame i of a transmission goes at. Called with mu held.
func (e *rungedEndpoint) rungFor(modes []string, i int) string {
	if i < len(modes) && modes[i] != "" {
		return modes[i]
	}
	return ladderNames8[e.idx]
}

func (e *rungedEndpoint) transmit(ctx context.Context, frames [][]byte, modes []string) error {
	e.mu.Lock()
	for i := range frames {
		if at := rungIndex(e.rungFor(modes, i)); at < 0 || at > e.idx {
			e.mu.Unlock()
			return fmt.Errorf("frame %d named at %s, above the %s transmit rung",
				i, e.rungFor(modes, i), ladderNames8[e.idx])
		}
	}
	if !e.fits(len(frames), modes) {
		e.refused++
		e.mu.Unlock()
		return errors.New("over the transmit-time budget")
	}
	e.txs++
	for _, m := range modes {
		if m != "" && m != ladderNames8[e.idx] {
			e.named++
			break
		}
	}
	var out [][]byte
	for i, raw := range frames {
		if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeData {
			d := dataTx{seq: f.Seq, rung: e.rungFor(modes, i), poll: f.Flags&wire.FlagPoll != 0,
				copy: e.seen[f.Seq], tx: e.txs}
			e.seen[f.Seq]++
			e.sent = append(e.sent, d)
			if e.lose != nil && e.lose(d) {
				continue // transmitted, and not heard
			}
		}
		out = append(out, raw)
	}
	e.mu.Unlock()
	for _, raw := range out {
		if err := e.endpoint.Send(ctx, raw); err != nil {
			return err
		}
	}
	return nil
}

func (e *rungedEndpoint) data() []dataTx {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]dataTx(nil), e.sent...)
}

// copiesOf is every transmission of one sequence number, in order.
func (e *rungedEndpoint) copiesOf(seq uint16) []dataTx {
	var out []dataTx
	for _, d := range e.data() {
		if d.seq == seq {
			out = append(out, d)
		}
	}
	return out
}

// polls is the polled frame of each first transmission of a group, in order.
func (e *rungedEndpoint) polls() []dataTx {
	var out []dataTx
	for _, d := range e.data() {
		if d.poll && d.copy == 0 {
			out = append(out, d)
		}
	}
	return out
}

// plainLadder is the same endpoint with the per-frame capability hidden: its
// SendBatchAt has another signature, so the promoted one is shadowed and the
// session sees only a ladder and SendBatch — which is every transceiver there
// was before the capability existed.
type plainLadder struct{ *rungedEndpoint }

func (plainLadder) SendBatchAt() {}

// moveChunks opens a session from a caller on tx to an answerer on the other
// end and moves n distinguishable 128-byte chunks, failing unless all of them
// arrive intact.
func moveChunks(t *testing.T, tx Transceiver, answererEnd *endpoint, window int, adapt bool, n int) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	cfg.AckTimeout = 150 * time.Millisecond
	cfg.Retries = 4
	cfg.Window = window
	cfg.Adapt = adapt
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	caller := runStation(t, sess)
	answerer := newStationWindow(t, "W1AW", answererEnd, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	var msg []byte
	for i := 0; i < n; i++ {
		msg = append(msg, bytes.Repeat([]byte{byte('A' + i%26)}, 128)...)
	}
	if err := caller.sess.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	var got []byte
	for len(got) < len(msg) {
		ev := answerer.await(t, EventData, 10*time.Second)
		got = append(got, ev.Data...)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("delivered %d of %d bytes, and not intact", len(got), len(msg))
	}
}

func rungsOf(ds []dataTx) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.rung
	}
	return out
}

// A fresh session has no record at its opening rung, so the group's polled
// frame goes one rung down and the rest stay where rate control put them —
// all in the one transmission.
func TestAnUnprovenRungSendsItsPollOneRungDown(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, nil)
	moveChunks(t, e, eb, 4, true, 4)

	first := e.data()
	if len(first) < 4 {
		t.Fatalf("only %d data frames went out", len(first))
	}
	for n, d := range first[:4] {
		if d.tx != first[0].tx {
			t.Errorf("seq %d went in transmission %d, not with the rest of its group in %d",
				d.seq, d.tx, first[0].tx)
		}
		want, poll := rungTop, n == 3
		if poll {
			want = rungDown
		}
		if d.rung != want || d.poll != poll {
			t.Errorf("seq %d went at %s (poll=%v); want %s (poll=%v): an unproven rung "+
				"keeps the group's frames and sends only the poll one rung down",
				d.seq, d.rung, d.poll, want, poll)
		}
	}
}

// The measured failure itself: every poll at QAM16-3/4 dies, and so does one
// other frame. Today that is a silence, a step down on it, and the whole group
// again. With the poll one rung down the reply comes, names the one frame
// missing, and that frame and the last chunk go in a second transmission.
func TestADeadPollNoLongerCostsASilence(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, func(d dataTx) bool {
		return d.rung == rungTop && (d.poll || d.seq == 2)
	})
	moveChunks(t, e, eb, 4, true, 5)

	if c := e.copiesOf(1); len(c) != 1 {
		t.Errorf("seq 1 went out %d times (%v): it arrived the first time, so the group "+
			"was resent whole — the reply to it never came", len(c), rungsOf(c))
	}
	txs := map[int]bool{}
	for _, d := range e.data() {
		txs[d.tx] = true
	}
	if len(txs) != 2 {
		t.Errorf("five chunks took %d data transmissions; want 2 — the group, then the "+
			"missing frame with the last chunk", len(txs))
	}
	if c := e.copiesOf(2); len(c) != 2 || c[1].rung != rungDown {
		t.Errorf("seq 2 went at %v; want %s, then %s once the reply named it missing",
			rungsOf(c), rungTop, rungDown)
	}
}

// The protection ends once the rung has carried pollAtRungAfter frames clean
// for this peer: three frames a group, so after the third group.
func TestTheRungEarnsItsPollsAfterEightCleanFrames(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, nil)
	moveChunks(t, e, eb, 4, true, 20)

	got := rungsOf(e.polls())
	want := []string{rungDown, rungDown, rungDown, rungTop, rungTop}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("polls went at %v; want %v — lowered until the rung has carried eight "+
			"frames clean, then at the rung", got, want)
	}
	for _, d := range e.data() {
		if !d.poll && d.rung != rungTop {
			t.Errorf("unpolled seq %d went at %s on a clean channel; only the poll moves", d.seq, d.rung)
		}
	}
}

// A frame a reply named missing goes one rung below where it was lost, and so
// does a poll that drew no reply; a repeat never climbs back, and nothing goes
// below the calling rung. Here seq 2 dies at every rung from QPSK-3/4 up.
func TestAMissedFrameGoesBelowWhereItWasMissed(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, func(d dataTx) bool {
		return d.seq == 2 && rungIndex(d.rung) >= rungIndex("QPSK-3/4")
	})
	moveChunks(t, e, eb, 4, true, 4)

	got := rungsOf(e.copiesOf(2))
	want := []string{rungTop, rungDown, "QPSK-3/4", "QPSK-1/2"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("seq 2 went at %v; want %v — one rung lower each time it was lost, "+
			"stopping at the calling rung", got, want)
	}
}

// A lone frame is the whole group, so lowering its poll would leave a rung
// that carries only lone frames — stop-and-wait — unmeasurable for ever.
func TestALoneFrameIsNotLowered(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, nil)
	moveChunks(t, e, eb, 1, true, 4)

	for _, d := range e.data() {
		if d.rung != rungTop {
			t.Errorf("seq %d went at %s with a window of one; a lone frame stays at the "+
				"current rung", d.seq, d.rung)
		}
	}
}

// With adaptation off the operator pinned the mode, and meant it.
func TestAPinnedModeNeverMixesRungs(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, func(d dataTx) bool { return d.poll && d.copy == 0 })
	moveChunks(t, e, eb, 4, false, 8)

	for _, d := range e.data() {
		if d.rung != rungTop {
			t.Errorf("seq %d went at %s with adaptation off", d.seq, d.rung)
		}
	}
	if e.named != 0 {
		t.Errorf("%d transmissions named a lower rung with adaptation off", e.named)
	}
}

// A transceiver without the capability gets every frame at the current rung,
// exactly as before it existed.
func TestWithoutTheCapabilityEveryFrameGoesAtTheCurrentRung(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, nil)
	moveChunks(t, plainLadder{e}, eb, 4, true, 8)

	for _, d := range e.data() {
		if d.rung != rungTop {
			t.Errorf("seq %d went at %s through a transceiver that cannot mix rungs", d.seq, d.rung)
		}
	}
}

// A lowered frame is longer. Where the budget holds four frames at the rung
// but not three and a lowered poll, the group is trimmed, and the poll rides
// the last frame actually sent (SPEC §30.5.3) — at the lower rung.
func TestTrimKeepsThePollOnTheLastFrameTransmitted(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, nil)
	e.airtime = map[string]time.Duration{
		"BPSK-1/2": 4 * time.Second, "QPSK-1/2": 3 * time.Second, "QPSK-3/4": 2 * time.Second,
		rungDown: 1500 * time.Millisecond, rungTop: time.Second,
	}
	e.budget = 4200 * time.Millisecond
	moveChunks(t, e, eb, 4, true, 4)

	var first []dataTx
	for _, d := range e.data() {
		if d.tx == e.data()[0].tx {
			first = append(first, d)
		}
	}
	if len(first) != 3 {
		t.Fatalf("the first transmission carried %d frames; want 3 — four at %s fit the "+
			"budget, three and a lowered poll do not", len(first), rungTop)
	}
	if last := first[2]; !last.poll || last.seq != 3 || last.rung != rungDown {
		t.Errorf("the last frame sent was seq %d at %s (poll=%v); want seq 3, polled, at %s",
			last.seq, last.rung, last.poll, rungDown)
	}
	if e.refused != 0 {
		t.Errorf("%d transmissions were over the budget", e.refused)
	}
}

// A retry after a silence goes out a rung lower than its group was trimmed
// for. If lowering its poll a further rung would no longer fit, the poll goes
// at the current rung: a lowered rung must never cost a transmission the
// current rung can make.
func TestALoweredRungNeverCostsATransmission(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, func(d dataTx) bool { return d.poll && d.copy == 0 })
	e.airtime = map[string]time.Duration{
		"BPSK-1/2": 5 * time.Second, "QPSK-1/2": 2500 * time.Millisecond, "QPSK-3/4": 2 * time.Second,
		rungDown: 1200 * time.Millisecond, rungTop: time.Second,
	}
	e.budget = 5 * time.Second
	moveChunks(t, e, eb, 4, true, 4)

	if e.refused != 0 {
		t.Errorf("%d transmissions were refused over the budget", e.refused)
	}
	retry := e.copiesOf(4)
	if len(retry) < 2 {
		t.Fatalf("the lost poll went out %d times", len(retry))
	}
	if retry[1].rung != rungDown {
		t.Errorf("the retried poll went at %s; with no room for it lower it goes at the "+
			"rung the ladder stepped to, %s", retry[1].rung, rungDown)
	}
}

// A rung that has earned its polls loses them on a silence: the next attempt's
// poll goes one rung down, and so do the next group's.
func TestASilenceOnAProvenRungLowersTheRetrysPoll(t *testing.T) {
	ea, eb, _ := newPair()
	e := newRunged(ea, func(d dataTx) bool { return d.seq == 16 && d.copy == 0 })
	moveChunks(t, e, eb, 4, true, 20)

	c := e.copiesOf(16)
	if len(c) != 2 || c[0].rung != rungTop || c[1].rung != rungDown {
		t.Errorf("the fourth group's poll went at %v; want %s (the rung had earned it) "+
			"and then %s after the silence", rungsOf(c), rungTop, rungDown)
	}
	for _, seq := range []uint16{13, 14, 15} {
		for _, d := range e.copiesOf(seq) {
			if d.rung != rungTop {
				t.Errorf("seq %d went at %s; the silence said nothing about the frames "+
					"before the poll", seq, d.rung)
			}
		}
	}
	if p := e.polls(); len(p) != 5 || p[4].rung != rungDown {
		t.Errorf("the fifth group's poll went at %v; want %s until the rung earns its "+
			"run again", rungsOf(p), rungDown)
	}
}
