package arq

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// An acknowledgement is a claim about frames, and a sender can check one part
// of it alone: whether the frames were ever transmitted. Nothing did. A far
// end that answered the first poll of a six-frame message with ACK 6 was
// believed, and Send returned nil with two frames on the air — the host told
// that data went which never did, which is "a delivered frame was really
// sent" broken from the sender's side.
//
// A conforming receiver cannot produce such a frame: its Ack is its
// contiguous delivery point, which only a frame that was sent can advance. So
// what sends one is a faulty implementation or a forgery, and these tests are
// a station of that kind: a far end written out by hand, since two honest
// sessions will not do it.

// scriptedPeer is the far end of a session, played by the test. It accepts
// the call and from then on records every DATA sequence number it hears and
// answers each poll: honestly (a cumulative ACK, or a SREJ naming the holes,
// as SPEC §30.5.4-5 has a receiver do) unless onPoll returns a reply of its
// own. It answers a DISC, and a session after the first starts it from
// nothing, as a receiver does: what it heard in the one before is forgotten.
type scriptedPeer struct {
	ep *endpoint

	mu      sync.Mutex
	session uint32
	base    uint16          // the sequence number before the first one of the message
	held    map[uint16]bool // DATA sequence numbers taken in
	onAir   map[uint16]bool // every DATA sequence number heard, lost or not
	lose    map[uint16]int  // hear this sequence number, and do not take it in, this many times
	polls   int
	// answered says which end of the session the far station is: true once
	// it has answered a CONNECT, false when it made the call.
	answered bool
	// onPoll may answer the n-th poll (from 1) itself; nil means answer
	// honestly, and a non-nil empty slice means say nothing.
	onPoll func(n int, poll *wire.Frame, honest *wire.Frame) []*wire.Frame
}

func newScriptedPeer(ep *endpoint, base uint16) *scriptedPeer {
	p := &scriptedPeer{ep: ep, base: base,
		held: map[uint16]bool{}, onAir: map[uint16]bool{}, lose: map[uint16]int{}}
	go p.run()
	return p
}

func (p *scriptedPeer) run() {
	for raw := range p.ep.Frames() {
		f, err := wire.Decode(raw)
		if err != nil {
			continue
		}
		switch f.Type {
		case wire.TypeConnect:
			p.begin(f.Session)
			p.mu.Lock()
			p.answered = true
			p.mu.Unlock()
			p.send(&wire.Frame{Type: wire.TypeConnAck, Version: 1,
				Src: f.Dst, Dst: f.Src, Session: f.Session, Reason: wire.ReasonNormal})
		case wire.TypeDisc:
			p.send(&wire.Frame{Type: wire.TypeDiscAck, Version: 1,
				Src: f.Dst, Dst: f.Src, Session: f.Session, Reason: wire.ReasonNormal})
		case wire.TypeData:
			p.mu.Lock()
			p.onAir[f.Seq] = true
			if p.lose[f.Seq] > 0 {
				p.lose[f.Seq]--
			} else {
				p.held[f.Seq] = true
			}
			if f.Flags&wire.FlagPoll == 0 {
				p.mu.Unlock()
				continue
			}
			p.polls++
			n, honest, onPoll := p.polls, p.honest(), p.onPoll
			p.mu.Unlock()
			replies := []*wire.Frame{honest}
			if onPoll != nil {
				if r := onPoll(n, f, honest); r != nil {
					replies = r
				}
			}
			for _, r := range replies {
				p.send(r)
			}
		}
	}
}

// begin takes up a session. The first is the one the peer was made for, base
// and all; a later one has a sequence space of its own, from 1.
func (p *scriptedPeer) begin(session uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != 0 && p.session != session {
		p.base, p.polls = 0, 0
		p.held, p.onAir, p.lose = map[uint16]bool{}, map[uint16]bool{}, map[uint16]int{}
	}
	p.session = session
}

// call has the scripted end make the call, to a station that is listening.
func (p *scriptedPeer) call(from, to string, session uint32) {
	p.begin(session)
	p.mu.Lock()
	p.answered = false
	p.mu.Unlock()
	p.send(&wire.Frame{Type: wire.TypeConnect, Version: 1, Src: from, Dst: to, Session: session})
}

// honest is the reply a conforming receiver gives to a poll now. Called with
// the lock held.
func (p *scriptedPeer) honest() *wire.Frame {
	point := p.base
	for p.held[point+1] {
		point++
	}
	// The bitmap runs to the highest frame held above the hole. A message
	// here is a handful of frames, so sixty-four is past any of them.
	top := 0
	for i := 1; i <= 64; i++ {
		if p.held[point+uint16(i)] { //nolint:gosec // bounded by the loop
			top = i
		}
	}
	if top == 0 {
		return &wire.Frame{Type: wire.TypeAck, Version: 1, Session: p.session, Ack: point}
	}
	bitmap := make([]byte, (top+7)/8)
	for i := 0; i < top; i++ {
		if !p.held[point+1+uint16(i)] { //nolint:gosec // bounded by the loop
			bitmap[i/8] |= 1 << (i % 8)
		}
	}
	// Padded with set bits, as a conforming receiver pads (SPEC §30.5.5).
	for i := top; i < len(bitmap)*8; i++ {
		bitmap[i/8] |= 1 << (i % 8)
	}
	return &wire.Frame{Type: wire.TypeSREJ, Version: 1, Session: p.session, Ack: point, Payload: bitmap}
}

// send transmits a frame as the far end's own. A session frame goes out
// with the mark of the end the far station is (wire.FlagAnswerer), whatever
// the frame was built with: a test that writes a reply by hand means "from
// the far end", and the station under test drops one marked as its own.
func (p *scriptedPeer) send(f *wire.Frame) {
	if !f.Type.CarriesCallsigns() {
		p.mu.Lock()
		answered := p.answered
		p.mu.Unlock()
		out := *f
		out.Flags &^= wire.FlagAnswerer
		if answered {
			out.Flags |= wire.FlagAnswerer
		}
		f = &out
	}
	if raw, err := f.Encode(); err == nil {
		_ = p.ep.Send(context.Background(), raw)
	}
}

// play puts octets on the air as they are, for a frame that is not the far
// end's own: a recording of somebody's transmission.
func (p *scriptedPeer) play(raw []byte) {
	_ = p.ep.Send(context.Background(), raw)
}

// aired is how many of the message's n sequence numbers were ever heard.
func (p *scriptedPeer) aired(n int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	got := 0
	for i := 1; i <= n; i++ {
		if p.onAir[p.base+uint16(i)] { //nolint:gosec // bounded by the loop
			got++
		}
	}
	return got
}

// taken is how many of the message's n sequence numbers the far end holds.
func (p *scriptedPeer) taken(n int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	got := 0
	for i := 1; i <= n; i++ {
		if p.held[p.base+uint16(i)] { //nolint:gosec // bounded by the loop
			got++
		}
	}
	return got
}

func (p *scriptedPeer) sessionID() uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session
}

// callScripted connects a real session, window as given, to a scripted far
// end, with the sequence space moved to start just after base: 0 is a fresh
// session, and a base near 65535 puts the message across the wrap.
func callScripted(t *testing.T, tx Transceiver, eb *endpoint, window int, base uint16) (*station, *scriptedPeer) {
	t.Helper()
	peer := newScriptedPeer(eb, base)
	caller := newStationWindow(t, "N0CALL", tx, false, window)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	// As a session that has already moved base frames, every one of them sent
	// and acknowledged.
	caller.sess.mu.Lock()
	caller.sess.txSeq, caller.sess.txSent = base, base
	caller.sess.mu.Unlock()
	return caller, peer
}

// sixChunks is a message of exactly six DATA frames at the default payload.
func sixChunks() []byte { return bytes.Repeat([]byte("sixchunk"), 6*128/8) }

// sendWithin runs Send and fails the test if it does not return.
func sendWithin(t *testing.T, s *Session, msg []byte, within time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Send(msg) }()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		t.Fatal("Send never returned")
		return nil
	}
}

// The reproduction, on the ACK frame: Window 2, six chunks, and the first poll
// answered with ACK seq+4. One such frame and an honest far end after it: the
// frame is ignored, so the wait goes on to the real reply and the whole
// message goes out. Across the wrap as well, where "ahead" is decided in
// serial-number arithmetic or not at all.
func TestAnAcknowledgementOfFramesNeverSentIsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name string
		base uint16
	}{
		{"from the start of a session", 0},
		{"across the sequence-number wrap", 65533},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ea, eb, _ := newPair()
			caller, peer := callScripted(t, ea, eb, 2, tc.base)
			peer.onPoll = func(n int, poll, honest *wire.Frame) []*wire.Frame {
				if n != 1 {
					return nil
				}
				// The violation, and then what the far end really has: the
				// first must not be taken for the answer to the poll.
				return []*wire.Frame{
					{Type: wire.TypeAck, Version: 1, Session: honest.Session, Ack: poll.Seq + 4},
					honest,
				}
			}
			err := sendWithin(t, caller.sess, sixChunks(), 20*time.Second)
			if got := peer.aired(6); got != 6 {
				t.Fatalf("Send returned %v with %d of 6 DATA sequence numbers ever on the air: "+
					"the host was told data went that was never transmitted", err, got)
			}
			if err != nil {
				t.Fatalf("one acknowledgement of unsent frames ended a transfer "+
					"the far end went on to acknowledge honestly: %v", err)
			}
			if got := caller.sess.State(); got != StateConnected {
				t.Fatalf("state is %v after one ignored acknowledgement; "+
					"a forged frame must not be a way to end a session", got)
			}
		})
	}
}

// And a far end that does nothing else: every poll is answered ahead. Nothing
// it says is believed, so to the sender it is a station that never answers,
// and the session ends the way that one does: the retry budget, and an error
// out of Send. What must never happen is the nil.
func TestAFarEndThatOnlyAcknowledgesAheadIsALostLinkNotADelivery(t *testing.T) {
	ea, eb, _ := newPair()
	caller, peer := callScripted(t, ea, eb, 2, 0)
	peer.onPoll = func(_ int, poll, honest *wire.Frame) []*wire.Frame {
		return []*wire.Frame{{Type: wire.TypeAck, Version: 1, Session: honest.Session, Ack: poll.Seq + 4}}
	}
	err := sendWithin(t, caller.sess, sixChunks(), 30*time.Second)
	if err == nil {
		t.Fatalf("Send returned nil with %d of 6 DATA sequence numbers ever on the air",
			peer.aired(6))
	}
	if got := peer.aired(6); got != 2 {
		t.Errorf("%d sequence numbers went out; only the first group of 2 was ever due", got)
	}
}

// The same on the acknowledgement that rides the far end's own DATA. No ACK
// frame at all for the first poll, only a DATA frame saying Ack seq+4: the
// wait times out, the piggyback is consulted, and it used to confirm the
// whole message. The frame is ignored whole, so its payload does not reach the
// host either.
func TestAPiggybackedAcknowledgementOfFramesNeverSentIsIgnored(t *testing.T) {
	ea, eb, _ := newPair()
	caller, peer := callScripted(t, ea, eb, 2, 0)
	peer.onPoll = func(n int, poll, honest *wire.Frame) []*wire.Frame {
		if n != 1 {
			return nil
		}
		return []*wire.Frame{{Type: wire.TypeData, Version: 1, Session: honest.Session,
			Seq: 1, Ack: poll.Seq + 4, Payload: []byte("from a station that acknowledges ahead")}}
	}
	err := sendWithin(t, caller.sess, sixChunks(), 20*time.Second)
	if got := peer.aired(6); got != 6 {
		t.Fatalf("Send returned %v with %d of 6 DATA sequence numbers ever on the air: "+
			"an acknowledgement riding on data confirmed frames never transmitted", err, got)
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	for {
		select {
		case ev := <-caller.events:
			if ev.Kind == EventData {
				t.Errorf("the payload of the ignored frame reached the host: %q", ev.Data)
			}
			continue
		default:
		}
		break
	}
}

// What made the piggyback the worse of the two: the highest value heard is
// kept, so one that was ahead when it arrived would wait for transmission to
// catch up and confirm those frames then, in range by that time and long after
// the frame that carried it. It has to be refused on the way in.
func TestAnAcknowledgementAheadIsNotKeptUntilItComesTrue(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	s.mu.Lock()
	s.state, s.peer, s.sessID = StateConnected, "W1AW", 7
	s.txSeq, s.txSent = 6, 2 // six frames numbered, two of them sent
	s.mu.Unlock()

	raw, err := (&wire.Frame{Type: wire.TypeData, Version: 1, Session: 7,
		Seq: 1, Ack: 6, Payload: []byte("x")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	s.handleIncoming(context.Background(), raw)

	s.noteSent(6) // and now the rest has gone out, unanswered
	confirmed := make([]bool, 6)
	if s.foldPeerAck(1, []int{2, 3, 4, 5}, confirmed) {
		t.Error("an acknowledgement heard before the frames were sent confirmed them once they were")
	}
	s.mu.Lock()
	rx := s.rxSeq
	s.mu.Unlock()
	if rx != 0 {
		t.Errorf("the ignored frame's data was taken in: receive point %d", rx)
	}
}

// Ahead is a serial-number comparison against the highest sequence number
// sent, on both sides of the wrap, and at or below that number nothing is
// refused: a stale acknowledgement is an ordinary thing to hear.
func TestAheadIsDecidedInSerialNumberArithmetic(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	for _, tc := range []struct {
		sent, ack uint16
		ahead     bool
	}{
		{0, 0, false}, // nothing sent, nothing acknowledged: every session's first frames
		{0, 1, true},
		{2, 2, false},
		{2, 3, true},
		{2, 6, true},
		{6, 2, false}, // stale
		{65534, 65534, false},
		{65534, 65535, true},
		{65534, 0, true}, // ahead, through the wrap
		{65534, 3, true},
		{1, 65535, false}, // behind, through the wrap
		{1, 0, false},
		{1, 1, false},
		{1, 2, true},
	} {
		s.mu.Lock()
		s.txSent = tc.sent
		s.mu.Unlock()
		for _, typ := range []wire.Type{wire.TypeAck, wire.TypeSREJ, wire.TypeData} {
			if got := s.acksUnsent(&wire.Frame{Type: typ, Ack: tc.ack}); got != tc.ahead {
				t.Errorf("%v with Ack %d, highest sent %d: refused=%v, want %v",
					typ, tc.ack, tc.sent, got, tc.ahead)
			}
		}
		// Only where the field is read is it judged. A DISC is an addressed
		// frame and has no Ack on the wire; whatever the decoded struct
		// holds there must not stand in the way of a teardown.
		if s.acksUnsent(&wire.Frame{Type: wire.TypeDisc, Ack: tc.ack}) {
			t.Errorf("a DISC with Ack %d in the struct, highest sent %d, was refused", tc.ack, tc.sent)
		}
	}
}

// In range, an acknowledgement means what it always meant. Across the wrap as
// well.
func TestAnAcknowledgementInRangeConfirmsExactlyWhatItCovers(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	for _, first := range []uint16{1, 65534} {
		s.mu.Lock()
		s.txSent = first + 3 // four of eight sent
		s.mu.Unlock()

		confirmed := make([]bool, 8)
		s.applyAck(&wire.Frame{Type: wire.TypeAck, Ack: first + 1}, first, first+3, confirmed)
		for i, want := range []bool{true, true, false, false, false, false, false, false} {
			if confirmed[i] != want {
				t.Errorf("first %d, ACK +1: chunk %d confirmed=%v, want %v", first, i, confirmed[i], want)
			}
		}
		s.applyAck(&wire.Frame{Type: wire.TypeAck, Ack: first + 3}, first, first+3, confirmed)
		for i, want := range []bool{true, true, true, true, false, false, false, false} {
			if confirmed[i] != want {
				t.Errorf("first %d, ACK +3: chunk %d confirmed=%v, want %v", first, i, confirmed[i], want)
			}
		}

		// A SREJ: the run below Ack, the clear bits above it as far as the
		// poll it answers, and no further. Ack +0 with one octet 0x02 names the third
		// frame; the fourth is a clear bit, and the bits past it are padding.
		confirmed = make([]bool, 8)
		s.applyAck(&wire.Frame{Type: wire.TypeSREJ, Ack: first, Payload: []byte{0x02}}, first, first+3, confirmed)
		for i, want := range []bool{true, true, false, true, false, false, false, false} {
			if confirmed[i] != want {
				t.Errorf("first %d, SREJ: chunk %d confirmed=%v, want %v", first, i, confirmed[i], want)
			}
		}

		// And ahead, handed straight to applyAck, confirms nothing at all.
		confirmed = make([]bool, 8)
		s.applyAck(&wire.Frame{Type: wire.TypeAck, Ack: first + 4}, first, first+3, confirmed)
		for i, c := range confirmed {
			if c {
				t.Errorf("first %d: chunk %d confirmed by an acknowledgement of a frame never sent", first, i)
			}
		}
	}
}

// trimAfter is a transceiver whose transmit-time limit stops fitting more
// than one frame after a number of transmissions, as a radio's does when the
// modem has walked to a slower rung mid-message.
type trimAfter struct {
	*endpoint
	mu    sync.Mutex
	after int
	keyed int
}

func (r *trimAfter) SendBatch(ctx context.Context, frames [][]byte) error {
	// Transmissions of data only: the call and the identification are keyed
	// through here as well.
	for _, raw := range frames {
		if f, err := wire.Decode(raw); err == nil && f.Type == wire.TypeData {
			r.mu.Lock()
			r.keyed++
			r.mu.Unlock()
			break
		}
	}
	for _, f := range frames {
		if err := r.endpoint.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (r *trimAfter) MaxBatch(sizes []int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keyed >= r.after {
		return 1
	}
	return len(sizes)
}

// The SREJ's bound had the same hole from the other side, and it needs no
// faulty peer. The bitmap was bounded by the poll of the group just sent, and
// a group cut short by the transmit-time limit can have a poll below the
// reply's Ack: frames 1-7 sent, 1 and 6 outstanding, the group trimmed to
// frame 1 alone, and a conforming far end answers SREJ Ack=5 with one octet
// naming 6. "highest - Ack" is then 1 - 5 in sixteen bits, 65532, so the bound
// was the bitmap's own length and its six pad bits confirmed frames 8-12,
// which were never sent.
func TestASelectiveRejectAboveATrimmedGroupDoesNotTrustItsPadBits(t *testing.T) {
	ea, eb, _ := newPair()
	radio := &trimAfter{endpoint: ea, after: 2}
	caller, peer := callScripted(t, radio, eb, 4, 0)
	peer.mu.Lock()
	peer.lose[1], peer.lose[6] = 2, 1
	peer.mu.Unlock()

	msg := bytes.Repeat([]byte("pad-bits"), 12*128/8)
	err := sendWithin(t, caller.sess, msg, 30*time.Second)
	if got := peer.aired(12); got != 12 {
		t.Fatalf("Send returned %v with %d of 12 DATA sequence numbers ever on the air: "+
			"the pad bits of a selective reject confirmed frames never transmitted", err, got)
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}

// The bitmap is read as far as the poll being answered and no further, and a
// reply that arrives late shows why. Frames 1-7 are sent; the answer to the
// first group, 1-4, was SREJ Ack=0 with one octet naming frame 1, and a second
// copy of it turns up as the reply to a later group that the transmit-time
// limit cut down to frame 1 alone. Its seven bits above frame 1 are 2-4, which
// it did report, and then padding. Read as far as the highest frame sent in
// the session, the padding confirms 5, 6 and 7, and the far end has said
// nothing about them: 6 may be lost. Across the wrap as well.
func TestALateSelectiveRejectConfirmsNothingAboveThePollItIsReadAgainst(t *testing.T) {
	ea, _, _ := newPair()
	s := newSessionPiggyback(t, "N0CALL", ea)
	for _, first := range []uint16{1, 65533} {
		s.mu.Lock()
		s.txSent = first + 6 // seven of eight sent
		s.mu.Unlock()

		confirmed := make([]bool, 8)
		s.applyAck(&wire.Frame{Type: wire.TypeSREJ, Ack: first - 1, Payload: []byte{0x01}}, first, first, confirmed)
		for i, c := range confirmed {
			if c {
				t.Errorf("first %d: chunk %d confirmed by a bit above the poll, which is padding "+
					"for all this reply can know", first, i)
			}
		}

		// And the reply whose Ack is above the poll, which is the honest one
		// when 1 and 6 were outstanding and frame 1 went alone: SREJ Ack=5
		// naming 6. The Ack confirms 1-5 and no bit is read, so neither 6,
		// which it names, nor 8, which is padding, is confirmed. Nor is 7,
		// which the far end does hold: it is sent once more.
		confirmed = make([]bool, 8)
		s.applyAck(&wire.Frame{Type: wire.TypeSREJ, Ack: first + 4, Payload: []byte{0x01}}, first, first, confirmed)
		for i, want := range []bool{true, true, true, true, true, false, false, false} {
			if confirmed[i] != want {
				t.Errorf("first %d, SREJ above the poll: chunk %d confirmed=%v, want %v", first, i, confirmed[i], want)
			}
		}
	}
}

// The same over a whole transfer, which is where the poll is worked out: the
// test above hands applyAck its poll, and the one that matters is the one
// sendChunks passes. The exchange is the trimmed one of the test before:
// 1-4 sent and 1 lost, then 1 and 5-7 with 1 and 6 lost, then frame 1 alone.
// The far end's answer to that last one is replaced by a second copy of its
// first reply, SREJ Ack=0 naming frame 1, as a reply held up on the way would
// arrive. Frame 6 has been transmitted, so counting what went on the air
// shows nothing; what the far end holds does. Read up to the highest frame
// sent, the copy's pad bits confirm 6, it is never sent again, and Send
// reports delivered a message the far end has eleven twelfths of.
//
// The copy here is padded with zeros, which a conforming receiver no longer
// sends (TestASelectiveRejectPadsItsBitmapWithOnes), so this is what is left
// to hold a far end that pads the old way: the bitmap is read no further
// than the poll. Without the trim that bound does not help, and only the
// padding does (TestALateSelectiveRejectConfirmsNothingItsReceiverDoesNotHold).
func TestALateSelectiveRejectDoesNotConfirmALostFrameAboveATrimmedGroup(t *testing.T) {
	ea, eb, _ := newPair()
	radio := &trimAfter{endpoint: ea, after: 2}
	caller, peer := callScripted(t, radio, eb, 4, 0)
	peer.mu.Lock()
	peer.lose[1], peer.lose[6] = 2, 1
	var late atomic.Bool
	peer.onPoll = func(_ int, poll, honest *wire.Frame) []*wire.Frame {
		if poll.Seq != 1 || late.Swap(true) {
			return nil
		}
		if honest.Type != wire.TypeSREJ || honest.Ack != 5 {
			t.Errorf("the exchange is not the one this test is about: frame 1 alone drew %v Ack=%d, "+
				"want a SREJ at 5 naming 6", honest.Type, honest.Ack)
		}
		return []*wire.Frame{{Type: wire.TypeSREJ, Version: 1, Session: honest.Session, Ack: 0, Payload: []byte{0x01}}}
	}
	peer.mu.Unlock()

	msg := bytes.Repeat([]byte("late-rej"), 12*128/8)
	err := sendWithin(t, caller.sess, msg, 30*time.Second)
	if !late.Load() {
		t.Fatal("frame 1 was never the poll; the late reply was not played")
	}
	if got := peer.taken(12); err == nil && got != 12 {
		t.Fatalf("Send returned nil and the far end holds %d of 12 frames: "+
			"a late selective reject's pad bits confirmed a frame that was lost", got)
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}

// The highest sequence number sent belongs to a session, and has to start
// again when the sequence numbers do. Left standing, it is the previous
// session's high-water mark, and every acknowledgement up to that is in range
// in the next one: the reproduction comes back whole, for any message shorter
// than the last session was. So a session of six frames first, properly ended,
// and then the reproduction in the session after it. There are two places a
// session starts, and each restarts the count itself.

// usedThenEnded runs a first session to the scripted far end, moves six
// frames over it and ends it, leaving a station that has sent up to 6.
func usedThenEnded(t *testing.T, eb *endpoint, tx Transceiver) (*station, *scriptedPeer) {
	t.Helper()
	peer := newScriptedPeer(eb, 0)
	st := newStationWindow(t, "N0CALL", tx, true, 2)
	if err := st.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	if err := sendWithin(t, st.sess, sixChunks(), 20*time.Second); err != nil {
		t.Fatalf("the first session's send: %v", err)
	}
	if got := peer.aired(6); got != 6 {
		t.Fatalf("the first session put %d of 6 frames on the air; it is there to send six", got)
	}
	if err := st.sess.Disconnect(); err != nil {
		t.Fatalf("ending the first session: %v", err)
	}
	waitState(t, st.sess, StateListening)
	return st, peer
}

// aheadInANewSession is the reproduction, in a session that is not the
// station's first.
func aheadInANewSession(t *testing.T, st *station, peer *scriptedPeer, first uint32) {
	t.Helper()
	if now := peer.sessionID(); now == first {
		t.Fatalf("the second session has the first one's identifier, %#x", now)
	}
	peer.mu.Lock()
	peer.onPoll = func(n int, poll, honest *wire.Frame) []*wire.Frame {
		if n != 1 {
			return nil
		}
		return []*wire.Frame{
			{Type: wire.TypeAck, Version: 1, Session: honest.Session, Ack: poll.Seq + 4},
			honest,
		}
	}
	peer.mu.Unlock()
	err := sendWithin(t, st.sess, sixChunks(), 20*time.Second)
	if got := peer.aired(6); got != 6 {
		t.Fatalf("Send returned %v with %d of 6 DATA sequence numbers on the air in this session: "+
			"an acknowledgement was checked against what the session before it had sent", err, got)
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}

func TestTheHighestSequenceSentRestartsWithASessionThisStationCalls(t *testing.T) {
	ea, eb, _ := newPair()
	st, peer := usedThenEnded(t, eb, ea)
	first := peer.sessionID()
	if err := st.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	aheadInANewSession(t, st, peer, first)
}

func TestTheHighestSequenceSentRestartsWithASessionThisStationAnswers(t *testing.T) {
	ea, eb, _ := newPair()
	st, peer := usedThenEnded(t, eb, ea)
	first := peer.sessionID()
	peer.call("W1AW", "N0CALL", first+1)
	waitState(t, st.sess, StateConnected)
	aheadInANewSession(t, st, peer, first)
}
