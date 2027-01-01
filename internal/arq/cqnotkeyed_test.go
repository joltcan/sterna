package arq

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// countingTransceiver is a radio that counts its keyups, as the real one
// does (KeyCounter), and fails as told: refuseAll refuses every frame before
// keying, the way carrier sense does on a channel that never clears, and
// failType lets everything before a frame of that type go out and refuses
// that frame. dropAfterKey fails a frame after counting it, the way a keyer
// or an audio device fails with the transmitter up.
type countingTransceiver struct {
	mu           sync.Mutex
	keyups       uint64
	refuseAll    bool
	failType     wire.Type
	dropAfterKey bool
	inbox        chan []byte
}

func (c *countingTransceiver) Send(_ context.Context, frame []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuseAll {
		return errChannelBusy
	}
	if f, err := wire.Decode(frame); err == nil && c.failType != 0 && f.Type == c.failType {
		return errChannelBusy
	}
	c.keyups++
	if c.dropAfterKey {
		return errors.New("radio: keying transmitter: the device has gone")
	}
	return nil
}
func (c *countingTransceiver) Frames() <-chan []byte { return c.inbox }
func (c *countingTransceiver) Keyups() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keyups
}

// uncounted hides the count, leaving a radio that cannot say what it keyed.
type uncounted struct{ Transceiver }

// A general call that failed says whether the station transmitted anything
// for it, and says "nothing" only when that is known.
//
// The host interface holds general calls to a minimum interval to bound
// airtime, and started it from every call that came back, failed or not: a
// client whose call was refused by carrier sense could not try again for
// thirty seconds though nothing had gone out. The error alone cannot tell
// that case from one where the identification went out and the call behind it
// was refused, so the claim rests on the radio's own count of keyups.
func TestAFailedGeneralCallSaysWhetherAnythingWasTransmitted(t *testing.T) {
	cases := []struct {
		name      string
		tx        func() Transceiver
		wantErr   bool
		notKeyed  bool
		wantCause error
	}{
		{"sent", func() Transceiver {
			return &countingTransceiver{inbox: make(chan []byte)}
		}, false, false, nil},
		{"refused before anything was keyed", func() Transceiver {
			return &countingTransceiver{inbox: make(chan []byte), refuseAll: true}
		}, true, true, errChannelBusy},
		{"the identification went out and the call was refused", func() Transceiver {
			return &countingTransceiver{inbox: make(chan []byte), failType: wire.TypeCQ}
		}, true, false, errChannelBusy},
		{"failed with the transmitter keyed", func() Transceiver {
			return &countingTransceiver{inbox: make(chan []byte), dropAfterKey: true}
		}, true, false, nil},
		{"refused by a radio that does not count its keyups", func() Transceiver {
			return uncounted{&countingTransceiver{inbox: make(chan []byte), refuseAll: true}}
		}, true, false, errChannelBusy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := newStation(t, "SM0ABC", tc.tx(), false)
			err := caller.sess.SendCQ("NARROW")
			if (err != nil) != tc.wantErr {
				t.Fatalf("SendCQ = %v, want an error: %v", err, tc.wantErr)
			}
			if got := errors.Is(err, ErrNotKeyed); got != tc.notKeyed {
				t.Errorf("errors.Is(%v, ErrNotKeyed) = %v, want %v", err, got, tc.notKeyed)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Errorf("SendCQ = %v, which no longer carries the radio's own error", err)
			}
			if tc.notKeyed && err.Error() != tc.wantCause.Error() {
				t.Errorf("the mark changed what the error says: %q, want %q", err, tc.wantCause)
			}
		})
	}
}

// A token refused before any frame is built transmitted nothing, on any
// radio.
func TestAGeneralCallRefusedForItsTokenTransmittedNothing(t *testing.T) {
	caller := newStation(t, "SM0ABC", uncounted{&countingTransceiver{inbox: make(chan []byte)}}, false)
	if err := caller.sess.SendCQ("NAR ROW"); !errors.Is(err, ErrNotKeyed) {
		t.Fatalf("SendCQ with an unusable token = %v, want it marked ErrNotKeyed", err)
	}
}

// A request the run loop never ran transmitted nothing, and is still the
// cancellation it was to a requester that asks.
func TestARequestOfAStoppedStationTransmittedNothing(t *testing.T) {
	ea, _, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatalf("Run returned %v on a stop", err)
	}
	err = s.SendCQ("NARROW")
	if !errors.Is(err, ErrNotKeyed) {
		t.Errorf("SendCQ of a stopped station = %v, want it marked ErrNotKeyed", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("SendCQ of a stopped station = %v, which is no longer a cancellation", err)
	}
}
