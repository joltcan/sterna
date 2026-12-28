package radio

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
)

// The first audio delivered after this station's own keyup is not a reading of
// the channel as it is now. The capture pipeline still holds audio from
// during the keyup, and the radio takes a while to receive again after it, so
// those chunks sound quiet whoever is on the air. The rule that wanted one
// chunk judged after the unkey took the first of them for a clear channel and
// keyed over a station that had come up meanwhile.
func TestQuietStraightAfterOurOwnKeyupIsNotAClearChannel(t *testing.T) {
	for _, muted := range []int{1, 2, 3, 7, 9} {
		f := newFedRadio(t)
		f.feed(40, quietAmp)
		if err := f.r.Send(context.Background(), []byte("one")); err != nil {
			t.Fatal(err)
		}
		f.feed(muted, quietAmp)
		if err := f.r.Send(context.Background(), []byte("two")); err == nil {
			t.Errorf("keyed on %d ms of quiet straight after our own transmission", muted*100)
		}
		// The receiver is back, and there is the other station.
		f.feed(5, loudAmp)
		if err := f.r.Send(context.Background(), []byte("two")); err == nil {
			t.Errorf("keyed over the other station, heard after %d ms of quiet", muted*100)
		}
		if k := f.key.keys.Load(); k != 1 {
			t.Errorf("with %d ms muted: keyed %d times, want only the first", muted*100, k)
		}
	}
}

// And the wait ends: once afterKeyupSettle of audio has gone by, a quiet
// channel is a clear one.
func TestAQuietChannelIsClearOnceTheReceiverHasSettled(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	if err := f.r.Send(context.Background(), []byte("one")); err != nil {
		t.Fatal(err)
	}
	f.feed(settleChunks, quietAmp)
	if err := f.r.Send(context.Background(), []byte("two")); err != nil {
		t.Fatalf("after %s of quiet: %v", afterKeyupSettle, err)
	}
}

// Audio that arrives in a burst was not taken in over the time it fills: a
// device that stalled and then hands over its backlog delivers a second of old
// audio at once. The clock has to have run as well.
func TestABacklogDeliveredAtOnceDoesNotSettleTheReceiver(t *testing.T) {
	f := newFedRadio(t)
	f.feed(40, quietAmp)
	if err := f.r.Send(context.Background(), []byte("one")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		f.dev.chunks <- quietChunk()
	}
	f.feed(1, quietAmp)
	if busy, deaf := f.r.carrierSense(); !busy || !deaf {
		t.Fatalf("two seconds of audio 100 ms after the unkey: busy=%v deaf=%v, want no reading", busy, deaf)
	}
}

// A frame from another station is proof that the receiver is hearing again, so
// the answer to it is not held for the rest of the settling time. A frame of
// this station's own, heard back, proves nothing.
func TestADecodedFrameEndsTheWaitAndOurOwnEchoDoesNot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
		deaf  bool
	}{
		{"another station's frame", "a reply", false},
		{"our own, heard back", "one", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rx := &hookedModem{Modem: fsk.New()}
			f := newFedRadioWith(t, newFedDevice(), rx)
			f.feed(40, quietAmp)
			if err := f.r.Send(context.Background(), []byte("one")); err != nil {
				t.Fatal(err)
			}
			rx.process = func() [][]byte { return [][]byte{[]byte(tc.frame)} }
			f.feed(1, quietAmp)
			if _, deaf := f.r.carrierSense(); deaf != tc.deaf {
				t.Fatalf("one chunk after the unkey, holding a frame: deaf=%v, want %v", deaf, tc.deaf)
			}
		})
	}
}

// A chunk judged while another is already waiting behind it is not the newest
// thing this station has heard. A receiver slower than the audio, by however
// little, runs with its queue full and judges everything late; each call
// renewed the reading's date all the same, so carrier sense called audio up to
// 0.9 s old current for as long as it lasted.
func TestAReceiverBehindTheAudioHasNoCurrentReading(t *testing.T) {
	rx := &hookedModem{Modem: fsk.New()}
	dev := &fedDevice{chunks: make(chan []int16, 8)}
	f := newFedRadioWith(t, dev, rx)
	f.feed(40, quietAmp)
	if f.r.Busy() {
		t.Fatal("a quiet channel reads busy")
	}
	f.clk.advance(time.Second) // the reading from before is out of date

	inside, release := make(chan struct{}), make(chan struct{})
	rx.process = func() [][]byte {
		inside <- struct{}{}
		<-release
		return nil
	}
	dev.chunks <- quietChunk()
	<-inside // the receiver has the first chunk, and the second comes in behind it
	f.clk.advance(100 * time.Millisecond)
	dev.chunks <- quietChunk()
	release <- struct{}{}
	<-inside // the first has been judged; the receiver has the second
	if busy, deaf := f.r.carrierSense(); !busy || !deaf {
		t.Errorf("one chunk behind: busy=%v deaf=%v, want no current reading", busy, deaf)
	}
	release <- struct{}{}
	waitFor(t, "the receiver to catch up", func() bool { return !f.r.Busy() })
}

// A station whose capture has ended sends its farewell only while the last
// thing it heard is still current: the DISC and the identification wait for a
// clear channel like everything else, and after that it cannot hear one.
func TestAFarewellAfterTheCaptureEndedNeedsACurrentReading(t *testing.T) {
	for _, tc := range []struct {
		since time.Duration
		keys  int32
	}{{0, 1}, {time.Second, 0}} {
		f := newFedRadio(t)
		f.feed(40, quietAmp)
		close(f.dev.chunks)
		for range f.r.Frames() {
		}
		f.clk.advance(tc.since)
		err := f.r.Send(context.Background(), []byte("the farewell"))
		if (err == nil) != (tc.keys == 1) || int32(f.key.keys.Load()) != tc.keys {
			t.Errorf("%s after the capture ended: err=%v, keyed %d times, want %d",
				tc.since, err, f.key.keys.Load(), tc.keys)
		}
	}
}

func quietChunk() []int16 {
	c := make([]int16, fsk.SampleRate/10)
	for j := range c {
		c[j] = int16((j%7 - 3) * quietAmp)
	}
	return c
}

// hookedModem is a modem whose receiver, once process is set, takes as long
// and returns what the test says. process is set only while the capture loop
// is waiting for audio; the chunk that wakes it orders the two.
type hookedModem struct {
	phy.Modem
	process func() [][]byte
}

func (m *hookedModem) NewReceiver() phy.Receiver {
	return hookedReceiver{m.Modem.NewReceiver(), m}
}

type hookedReceiver struct {
	phy.Receiver
	m *hookedModem
}

func (s hookedReceiver) Process(x []int16) [][]byte {
	out := s.Receiver.Process(x)
	if s.m.process != nil {
		return s.m.process()
	}
	return out
}
