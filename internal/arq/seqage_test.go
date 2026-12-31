package arq

import (
	"bytes"
	"testing"
	"time"
)

// Two sequence numbers can be put in order only while they are less than half
// the number space apart (seqLE). These tests are about numbers that were in
// range when they were stored, or are when a message begins, and are not when
// they are compared.

// moveNumbers puts the numbers from sender to receiver where they stand after
// to frames have been sent and acknowledged, at both ends, without sending
// them. Everything sent so far must have been acknowledged and both stations
// idle, as they are when Send has returned.
func moveNumbers(sender, receiver *station, to uint16) {
	sender.sess.mu.Lock()
	sender.sess.txSeq, sender.sess.txSent = to, to
	sender.sess.mu.Unlock()
	receiver.sess.mu.Lock()
	receiver.sess.rxSeq = to
	receiver.sess.mu.Unlock()
}

// receivedThrough is the station's contiguous delivery point.
func receivedThrough(s *station) uint16 {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	return s.sess.rxSeq
}

// The far end sends data early in a session, which carries its Ack of the
// frame this station has sent, and from then on only receives. This station
// goes on sending. When a frame of its is then lost, the only acknowledgement
// it holds is the early one, and that says nothing about the lost frame
// however far the numbers have moved.
func TestAnOldPiggybackedAckNeverConfirmsALostFrame(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first uint16 // the lost frame's number; the stored Ack is 1
	}{
		{"the last distance the comparison can order", 32768},
		{"exactly half the number space on", 32769},
		{"just past half the number space", 32770},
		{"three quarters of the way round", 49152},
		{"all the way round, to the acknowledged number itself", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ea, eb, ch := newPair()
			caller := newStation(t, "N0CALL", ea, false)
			answerer := newStation(t, "W1AW", eb, true)
			if err := caller.sess.Connect("W1AW"); err != nil {
				t.Fatal(err)
			}
			answerer.await(t, EventConnected, 2*time.Second)
			if err := caller.sess.Send([]byte("one")); err != nil {
				t.Fatal(err)
			}
			answerer.await(t, EventData, 2*time.Second)
			if err := answerer.sess.Send([]byte("early")); err != nil {
				t.Fatal(err)
			}
			caller.await(t, EventData, 2*time.Second)

			moveNumbers(caller, answerer, tc.first-1)
			ch.drop(1) // the frame itself: the answerer never hears of it
			if err := caller.sess.Send([]byte("lost once")); err != nil {
				t.Fatalf("send: %v", err)
			}
			if got := receivedThrough(answerer); got != tc.first {
				t.Fatalf("Send reported frame %d delivered, and the far end holds nothing past %d",
					tc.first, got)
			}
			if ev := answerer.await(t, EventData, 2*time.Second); string(ev.Data) != "lost once" {
				t.Fatalf("the far end received %q", ev.Data)
			}
		})
	}
}

// The mirror of it. Half the number space on, the early Ack is not read as
// covering the new frame, but the comparison that keeps the newer of two reads
// the genuine Ack of that frame as the older. With the far end's own
// acknowledgements lost, its data is the only way to hear that the frame
// arrived, and it was not listened to.
func TestAnOldPiggybackedAckDoesNotShutOutANewOne(t *testing.T) {
	ea, eb, _ := newPair()
	deaf := &silenceAcks{endpoint: eb}
	caller := newStationPiggyback(t, "N0CALL", ea, false)
	answerer := newStationPiggyback(t, "W1AW", deaf, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)
	if err := answerer.sess.Send([]byte("early")); err != nil { // carries Ack 0
		t.Fatal(err)
	}
	caller.await(t, EventData, 2*time.Second)

	moveNumbers(caller, answerer, 32767)
	sent := make(chan error, 1)
	go func() { sent <- caller.sess.Send([]byte("frame 32768")) }()
	answerer.await(t, EventData, 2*time.Second)
	go func() { _ = answerer.sess.Send([]byte("roger")) }() // carries Ack 32768

	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("the far end holds the frame and said so on its own data: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the send never finished")
	}
	if deaf.count() == 0 {
		t.Fatal("no acknowledgement was dropped, so this proved nothing")
	}
}

// One message can be longer than half the number space, and then its own
// numbers are too far apart to compare: the acknowledgement of its first group
// was read as covering the frames from 32773 on, which were then never sent.
func TestAMessageLongerThanHalfTheNumberSpaceIsSentWhole(t *testing.T) {
	ea, eb, _ := newPair()
	station := func(call string, tx Transceiver, listen bool) *station {
		cfg := DefaultConfig()
		cfg.MyCall = call
		cfg.MaxPayload = 1 // a frame an octet: 40000 frames without 40000 full ones
		cfg.Window = 32
		sess, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		sess.SetListen(listen)
		return runStation(t, sess)
	}
	caller, answerer := station("N0CALL", ea, false), station("W1AW", eb, true)
	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	const frames = 40000
	if err := caller.sess.Send(bytes.Repeat([]byte("x"), frames)); err != nil {
		t.Fatal(err)
	}
	if got := receivedThrough(answerer); got != frames {
		t.Fatalf("Send reported %d frames delivered, and the far end holds %d", frames, got)
	}
}
