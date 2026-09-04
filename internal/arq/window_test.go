package arq

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// countingEndpoint is an endpoint that also implements SendBatch, so a test can
// see how many *transmissions* a transfer took as well as how many frames.
//
// That distinction is the whole point of the window: on a half-duplex radio the
// turnaround costs more than the frame, so the number to drive down is
// transmissions, not bytes.
type countingEndpoint struct {
	*endpoint
	mu            sync.Mutex
	transmissions int
	frames        int
	// dropSeqs discards a data frame the first time each listed sequence
	// number is transmitted, which is how a real burst loss looks.
	dropSeqs map[uint16]bool
}

func (c *countingEndpoint) SendBatch(ctx context.Context, frames [][]byte) error {
	c.mu.Lock()
	c.transmissions++
	c.mu.Unlock()
	for _, f := range frames {
		if err := c.sendOne(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (c *countingEndpoint) Send(ctx context.Context, frame []byte) error {
	c.mu.Lock()
	c.transmissions++
	c.mu.Unlock()
	return c.sendOne(ctx, frame)
}

func (c *countingEndpoint) sendOne(ctx context.Context, frame []byte) error {
	c.mu.Lock()
	c.frames++
	drop := false
	if len(c.dropSeqs) > 0 {
		if f, err := wire.Decode(frame); err == nil && f.Type == wire.TypeData && c.dropSeqs[f.Seq] {
			delete(c.dropSeqs, f.Seq)
			drop = true
		}
	}
	c.mu.Unlock()
	if drop {
		return nil // transmitted, and nobody heard it
	}
	return c.endpoint.Send(ctx, frame)
}

func (c *countingEndpoint) counts() (transmissions, frames int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.transmissions, c.frames
}

// A window has to move data in fewer transmissions than stop-and-wait, and it
// has to move it correctly. Both halves matter: a window that is fast and
// delivers the wrong bytes is worse than no window.
func TestWindowSendsAGroupPerTransmission(t *testing.T) {
	for _, window := range []int{1, 4} {
		ea, eb, _ := newPair()
		ca := &countingEndpoint{endpoint: ea}
		caller := newStationWindow(t, "N0CALL", ca, false, window)
		answerer := newStationWindow(t, "W1AW", eb, true, window)

		if err := caller.sess.Connect("W1AW"); err != nil {
			t.Fatalf("window %d: connect: %v", window, err)
		}
		answerer.await(t, EventConnected, 2*time.Second)

		before, _ := ca.counts()
		// Twelve frames' worth at the configured payload size.
		msg := bytes.Repeat([]byte("0123456789abcdef"), 12*128/16)
		if err := caller.sess.Send(msg); err != nil {
			t.Fatalf("window %d: send: %v", window, err)
		}

		var got []byte
		for len(got) < len(msg) {
			ev := answerer.await(t, EventData, 5*time.Second)
			got = append(got, ev.Data...)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("window %d: delivered %d bytes, not what was sent", window, len(got))
		}
		after, _ := ca.counts()
		t.Logf("window %d: %d transmissions for %d bytes", window, after-before, len(msg))

		if window == 1 {
			continue
		}
		// With a window of 4 the sender keys up once per group of four rather
		// than once per frame, so the same data costs about a quarter of the
		// transmissions. Assert something weaker than that so the test is
		// about the mechanism and not about an exact schedule.
		if after-before > 8 {
			t.Errorf("window 4 took %d transmissions for 12 frames; "+
				"a group should cost one transmission, not one per frame", after-before)
		}
	}
}

// The case selective repeat exists for: one frame in the middle of a window is
// lost. Only that frame should be resent — not the whole window after it, which
// is what go-back-N would do and what a third of this link's airtime would go
// on.
func TestSelectiveRepeatResendsOnlyWhatWasLost(t *testing.T) {
	ea, eb, _ := newPair()
	ca := &countingEndpoint{endpoint: ea, dropSeqs: map[uint16]bool{2: true, 6: true}}
	caller := newStationWindow(t, "N0CALL", ca, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	msg := bytes.Repeat([]byte("selective-repeat!"), 8*128/17)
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

	_, frames := ca.counts()
	chunks := (len(msg) + 127) / 128
	// Two frames were lost, so at least two extra go out. Anything close to a
	// whole extra window per loss means the holes are not being named.
	if frames > chunks+8 {
		t.Errorf("sent %d frames for %d chunks with 2 losses; "+
			"selective repeat should cost about 2 extra, not a window each", frames, chunks)
	}
	t.Logf("%d frames for %d chunks with 2 losses", frames, chunks)
}

// Out-of-order arrival must reach the host in order, because everything above
// this layer assumes a stream.
func TestOutOfOrderFramesAreDeliveredInOrder(t *testing.T) {
	ea, eb, _ := newPair()
	ca := &countingEndpoint{endpoint: ea, dropSeqs: map[uint16]bool{1: true}}
	caller := newStationWindow(t, "N0CALL", ca, false, 4)
	answerer := newStationWindow(t, "W1AW", eb, true, 4)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	// Four distinguishable chunks, the first of which is lost and has to be
	// filled in before any of them may be delivered.
	var msg []byte
	for i := 0; i < 4; i++ {
		msg = append(msg, bytes.Repeat([]byte{byte('A' + i)}, 128)...)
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
		t.Errorf("frames arrived out of order and were delivered that way")
	}
}

// The pending map is the receiver's reassembly buffer, and its size must be
// this station's decision rather than the sender's: a frame numbered far past
// anything deliverable cannot be used until thousands of predecessors arrive,
// so holding it hands memory to whichever peer — broken, or hostile — chooses
// to number that far ahead. It is ignored instead, and the sender retransmits
// once its window opens. The margin itself must stay generous, or selective
// repeat loses the held frames it exists for — both edges are pinned here.
func TestFarFutureFramesAreNotBuffered(t *testing.T) {
	s := &Session{cfg: DefaultConfig()}
	margin := uint16(recvMarginWindows * s.cfg.Window) //nolint:gosec // small constant

	// Far beyond the margin: neither delivered nor held.
	if out := s.accept(&wire.Frame{Type: wire.TypeData, Seq: 20000, Payload: []byte("x")}); out != nil {
		t.Fatalf("a far-future frame was delivered: %q", out)
	}
	if len(s.pending) != 0 {
		t.Fatalf("a far-future frame was buffered; pending holds %d frames", len(s.pending))
	}

	// Exactly at the margin: held, so no legitimate reordering is dropped.
	if out := s.accept(&wire.Frame{Type: wire.TypeData, Seq: margin, Payload: []byte("m")}); out != nil {
		t.Fatalf("an out-of-order frame at the margin was delivered early: %q", out)
	}
	if len(s.pending) != 1 {
		t.Fatalf("the frame at the margin was not held; pending holds %d frames", len(s.pending))
	}
	// One past it: refused, which pins the bound rather than its neighbourhood.
	if s.accept(&wire.Frame{Type: wire.TypeData, Seq: margin + 1, Payload: []byte("n")}); len(s.pending) != 1 {
		t.Fatalf("a frame one past the margin was buffered; pending holds %d frames", len(s.pending))
	}

	// Ordinary reassembly still works under the bound: frame 2 is held, frame
	// 1 fills the gap, and both come out in order.
	if s.accept(&wire.Frame{Type: wire.TypeData, Seq: 2, Payload: []byte("b")}); len(s.pending) != 2 {
		t.Fatalf("an in-window out-of-order frame was not held; pending holds %d frames", len(s.pending))
	}
	out := s.accept(&wire.Frame{Type: wire.TypeData, Seq: 1, Payload: []byte("a")})
	if len(out) != 2 || string(out[0]) != "a" || string(out[1]) != "b" {
		t.Fatalf("reassembly under the bound delivered %q, want [a b]", out)
	}
}

// newStationWindow is newStation with the window set before the session
// starts. Setting it afterwards would be a data race on cfg, which -race would
// rightly object to.
func newStationWindow(t *testing.T, call string, tx Transceiver, listen bool, window int) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 4
	cfg.Window = window
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	return runStation(t, sess)
}

// runStation starts a session's event loop and fans its events out the way
// every station constructor here needs.
func runStation(t *testing.T, sess *Session) *station {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(ctx) }()

	st := &station{sess: sess, events: make(chan Event, 64), cancel: cancel}
	go func() {
		for ev := range sess.Events() {
			select {
			case st.events <- ev:
			default:
			}
		}
	}()
	return st
}
