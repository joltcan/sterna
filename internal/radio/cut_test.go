package radio

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/ptt"
	"github.com/joltcan/sterna/phy/fsk"
)

// heldDevice is a sound card that is still playing: Play says it has begun
// and returns when the test lets it.
type heldDevice struct {
	recordingDevice
	began   chan struct{}
	release chan struct{}
}

func newHeldDevice() *heldDevice {
	return &heldDevice{began: make(chan struct{}, 4), release: make(chan struct{})}
}

func (d *heldDevice) Play(s []int16) error {
	d.began <- struct{}{}
	<-d.release
	return d.recordingDevice.Play(s)
}

// A station told to stop while it is transmitting unkeys then, and not when
// the transmission ends. It used to wait: a stop signal cancelled a context
// the transmit path does not look at once it has keyed, and a group runs to
// -max-transmit, a minute by default (security review 2026-12-28, L-23).
//
// The sound card here is still playing when the cut arrives and goes on
// playing after it. The transmitter must already be released while it does,
// and the send must not report the frame as sent.
func TestCuttingATransmissionUnkeysWhileTheAudioIsStillPlaying(t *testing.T) {
	for _, guarded := range []bool{false, true} {
		name := "a bare keyer"
		if guarded {
			name = "through the guard"
		}
		t.Run(name, func(t *testing.T) {
			inner := &lostAckKeyer{}
			var key ptt.Keyer = inner
			if guarded {
				key = ptt.NewGuarded(inner, time.Hour, nil)
			}
			dev := newHeldDevice()
			var ptts atomic.Int32
			r, _ := failedKeyRadio(dev, key)
			r.onPTT = func(on bool) {
				if on {
					ptts.Add(1)
				} else {
					ptts.Add(-1)
				}
			}
			sent := make(chan error, 1)
			go func() { sent <- r.Send(context.Background(), []byte("a long frame")) }()
			<-dev.began
			if !inner.up.Load() {
				t.Fatal("the audio began with the transmitter not keyed")
			}

			r.CutTransmission()
			// CutTransmission has returned and Play has not: the line is
			// down now, with the audio still running.
			if inner.up.Load() {
				t.Fatal("the transmitter is still keyed after the cut returned")
			}
			select {
			case err := <-sent:
				t.Fatalf("the send returned %v before its audio ended", err)
			default:
			}

			close(dev.release)
			if err := <-sent; !errors.Is(err, ErrTransmissionCut) {
				t.Fatalf("a cut transmission returned %v; want ErrTransmissionCut", err)
			}
			if inner.up.Load() || r.isTransmitting() {
				t.Errorf("after the send returned: keyed=%v transmitting=%v", inner.up.Load(), r.isTransmitting())
			}
			if n := ptts.Load(); n != 0 {
				t.Errorf("the host's PTT ON and OFF are %d apart after a cut transmission", n)
			}

			// The station still sends what it is asked to after the stop: its
			// DISC and its identification go out as transmissions of their own.
			unkeys := inner.unkeys.Load()
			if err := r.Send(context.Background(), []byte("the farewell")); err != nil {
				t.Fatalf("a send begun after the cut: %v", err)
			}
			if p := dev.plays.Load(); p != 2 {
				t.Fatalf("%d transmissions reached the sound card, want the cut one and the farewell", p)
			}
			if inner.up.Load() || inner.unkeys.Load() == unkeys {
				t.Errorf("after the farewell: keyed=%v, releases %d then %d", inner.up.Load(), unkeys, inner.unkeys.Load())
			}
		})
	}
}

// A send that carrier sense had already let through when the station was told
// to stop does not key afterwards: it was asked for before the stop.
func TestASendLetThroughBeforeTheCutDoesNotKey(t *testing.T) {
	key := &recordingKeyer{}
	dev := &recordingDevice{}
	var ptts atomic.Int32
	r, _ := failedKeyRadio(dev, key)
	r.onPTT = func(bool) { ptts.Add(1) }
	before := r.cutCount() // read by the send, ahead of its carrier sense
	r.CutTransmission()    // nothing is keyed: only the count moves
	if n := key.unkeys.Load(); n != 0 {
		t.Fatalf("a cut with nothing transmitting reached the keyer %d times", n)
	}
	err := r.keyAndPlay([][]byte{[]byte("asked for before the stop")}, nil, 0, before)
	if !errors.Is(err, ErrTransmissionCut) {
		t.Fatalf("returned %v; want ErrTransmissionCut", err)
	}
	if k, p, u := key.keys.Load(), dev.plays.Load(), r.Keyups(); k != 0 || p != 0 || u != 0 || ptts.Load() != 0 {
		t.Fatalf("keys=%d plays=%d keyups=%d host PTT lines=%d; want nothing touched", k, p, u, ptts.Load())
	}
	// One asked for now goes out.
	if err := r.Send(context.Background(), []byte("asked for after it")); err != nil {
		t.Fatal(err)
	}
	if k := key.keys.Load(); k != 1 {
		t.Fatalf("keyed %d times, want 1", k)
	}
}

// A cut that arrives in the lead, before any audio, ends the keyup there.
func TestACutDuringTheLeadPlaysNothing(t *testing.T) {
	key := &lostAckKeyer{}
	dev := &recordingDevice{}
	r, _ := failedKeyRadio(dev, key)
	r.SetLeadTime(2 * time.Second) // the most a lead may be: the test cuts it short
	sent := make(chan error, 1)
	go func() { sent <- r.Send(context.Background(), []byte("a frame")) }()
	waitFor(t, "the transmitter to be keyed", key.up.Load)
	began := time.Now()
	r.CutTransmission()
	if err := <-sent; !errors.Is(err, ErrTransmissionCut) {
		t.Fatalf("returned %v; want ErrTransmissionCut", err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("the send came back %s after the cut; it sat out its lead", took)
	}
	if key.up.Load() || dev.plays.Load() != 0 {
		t.Errorf("keyed=%v plays=%d after a cut in the lead", key.up.Load(), dev.plays.Load())
	}
}

// After the guard has latched it refuses every key without touching the
// transmitter, and the host was still told PTT ON and PTT OFF around each
// refusal: a client saw a station that could no longer transmit key and
// unkey for every frame (security review 2026-12-28, L-16). The radio also
// says, once and for good, that its transmitter is lost, so that whoever
// runs it can stop it.
func TestALatchedStationTellsTheHostNothingAndSaysItIsLost(t *testing.T) {
	inner := &lostAckKeyer{}
	inner.stuck.Store(1000) // no release goes through
	var ons, offs atomic.Int32
	r, _ := failedKeyRadio(&recordingDevice{}, ptt.NewGuarded(inner, time.Hour, nil))
	r.onPTT = func(on bool) {
		if on {
			ons.Add(1)
		} else {
			offs.Add(1)
		}
	}
	lost := r.TransmitterLost()
	select {
	case <-lost:
		t.Fatal("the transmitter is reported lost before anything was sent")
	default:
	}

	// The transmission that latches: it did key, so the host is told.
	err := r.Send(context.Background(), []byte("the one that could not be released"))
	if !errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("returned %v; want ErrTransmitterLost", err)
	}
	if ons.Load() != 1 || offs.Load() != 1 {
		t.Fatalf("the latching transmission: PTT ON %d, OFF %d; want one of each", ons.Load(), offs.Load())
	}
	select {
	case <-lost:
	default:
		t.Fatal("the guard latched and the radio did not report its transmitter lost")
	}

	// Every later one is refused at the guard: no keyup, and no lines.
	for i := 0; i < 3; i++ {
		if err := r.Send(context.Background(), []byte("refused")); !errors.Is(err, ptt.ErrTransmitterLost) {
			t.Fatalf("send %d after the latch returned %v", i, err)
		}
	}
	if ons.Load() != 1 || offs.Load() != 1 {
		t.Fatalf("after three refused sends the host has been told PTT ON %d times and OFF %d; "+
			"want still one of each", ons.Load(), offs.Load())
	}
}

// A keyer that cannot latch reports nothing, and waiting on it never ends.
func TestAKeyerThatCannotLatchIsNeverLost(t *testing.T) {
	r := New(DefaultConfig(), &recordingDevice{}, &recordingKeyer{}, fsk.New(), nil)
	if ch := r.TransmitterLost(); ch != nil {
		t.Fatalf("a bare keyer gave a channel to wait on: %v", ch)
	}
}
