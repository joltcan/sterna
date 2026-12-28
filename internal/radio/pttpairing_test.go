package radio

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/joltcan/sterna/phy/fsk"
)

// hardwareLog is the order in which a radio touched its keyer, its sound card
// and its host. recordingKeyer and recordingDevice count; what these tests
// hold is a sequence, and a count cannot show that the host was told the
// transmitter is down while it was still up.
type hardwareLog struct {
	mu     sync.Mutex
	events []string
}

func (l *hardwareLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *hardwareLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type loggingKeyer struct {
	log      *hardwareLog
	keyErr   error
	closeErr error
}

func (k *loggingKeyer) Key() error     { k.log.add("key"); return k.keyErr }
func (k *loggingKeyer) Unkey() error   { k.log.add("unkey"); return nil }
func (k *loggingKeyer) Close() error   { k.log.add("keyer closed"); return k.closeErr }
func (k *loggingKeyer) String() string { return "logging" }

type loggingDevice struct {
	recordingDevice
	log      *hardwareLog
	playErr  error
	closeErr error
}

func (d *loggingDevice) Play([]int16) error { d.log.add("play"); return d.playErr }
func (d *loggingDevice) Close() error       { d.log.add("device closed"); return d.closeErr }

// A host that does its own rig control keys its radio on PTT ON and releases
// it on PTT OFF (docs/TNC.md, "PTT ON / PTT OFF"), so an ON that is never
// followed by its OFF is a transmitter left on by a station whose own keyer
// released correctly. Nothing held the OFF: the call could be deleted from
// keyAndPlay and every test passed (audit 2026-12-27, radio-audio-07).
//
// Three things are held, on a transmission that works and on the two ways one
// fails: every ON has its OFF, the OFF is the last thing that happens, and so
// comes after the station's own release, and the ON comes before any audio.
// Whether a key that failed should have announced an ON at all is not settled
// here: the key may have keyed, and the audit's refuter questions the
// announcement. Only the pairing is asked of that case.
func TestEveryPTTOnHasItsOff(t *testing.T) {
	for _, tc := range []struct {
		name            string
		keyErr, playErr error
		// keyed is whether the keyer accepted the key, so the host must have
		// been told.
		keyed bool
	}{
		{name: "a transmission that works", keyed: true},
		{name: "one whose audio fails", playErr: errors.New("audio: the device is gone"), keyed: true},
		{name: "one whose key fails", keyErr: errors.New("the PTT device has gone")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &hardwareLog{}
			cfg := DefaultConfig()
			cfg.TXDelay, cfg.TXTail = 0, 0
			cfg.BusyThreshold = 1.0 // never busy: nothing captures
			cfg.Persistence = 1.0
			r := New(cfg, &loggingDevice{log: log, playErr: tc.playErr}, &loggingKeyer{log: log, keyErr: tc.keyErr},
				fsk.New(), func(on bool) {
					if on {
						log.add("ptt on")
					} else {
						log.add("ptt off")
					}
				})
			for send := 1; send <= 2; send++ {
				err := r.Send(context.Background(), []byte("a frame"))
				if failed := tc.keyErr != nil || tc.playErr != nil; (err != nil) != failed {
					t.Fatalf("send %d returned %v", send, err)
				}
			}
			events := log.all()
			count := func(e string) (n int) {
				for _, have := range events {
					if have == e {
						n++
					}
				}
				return n
			}
			on, off := count("ptt on"), count("ptt off")
			if on != off {
				t.Fatalf("the host was told PTT ON %d times and PTT OFF %d times: %q", on, off, events)
			}
			if tc.keyed && on != 2 {
				t.Fatalf("two transmissions keyed and the host was told PTT ON %d times: %q", on, events)
			}
			if n := count("unkey"); n != 2 {
				t.Fatalf("two transmissions and %d releases: %q", n, events)
			}
			// One transmission at a time, in the order it happened.
			open := false
			var since []string
			for _, e := range events {
				switch e {
				case "ptt on":
					if open {
						t.Fatalf("PTT ON twice with no OFF between: %q", events)
					}
					open, since = true, nil
				case "ptt off":
					if !open {
						t.Fatalf("PTT OFF with no ON before it: %q", events)
					}
					if !slices.Contains(since, "unkey") {
						t.Fatalf("the host was told PTT OFF before the transmitter was released: %q", events)
					}
					open = false
				case "play":
					if on > 0 && !open {
						t.Fatalf("audio was played with the host not told PTT ON: %q", events)
					}
					since = append(since, e)
				default:
					since = append(since, e)
				}
			}
			if on > 0 && events[len(events)-1] != "ptt off" {
				t.Fatalf("something happened after the last PTT OFF: %q", events)
			}
		})
	}
}

// Radio.Close is documented as unkeying the transmitter, and what unkeys it
// is the keyer's own Close: the guard's releases a line still asserted, and
// rigctld's sends "T 0". Nothing checked that Radio.Close reaches the keyer at
// all (audit 2026-12-27, radio-audio-13). The keyer goes first because the
// sound card's Close can fail or take its time, and a transmitter is not left
// keyed behind either; it is closed whatever the sound card then says.
//
// And the other way round: a keyer that cannot close (its device gone) does
// not keep the sound card open. A Close that returned at the keyer's error
// passed while only the sound card's was varied (review 2026-12-28).
func TestCloseReleasesTheKeyerThenTheDevice(t *testing.T) {
	deviceErr := errors.New("audio: the device would not close")
	keyerErr := errors.New("ptt: the device has gone")
	for _, tc := range []struct{ keyer, device error }{
		{nil, nil}, {nil, deviceErr}, {keyerErr, nil}, {keyerErr, deviceErr},
	} {
		log := &hardwareLog{}
		r := New(DefaultConfig(), &loggingDevice{log: log, closeErr: tc.device},
			&loggingKeyer{log: log, closeErr: tc.keyer}, fsk.New(), nil)
		if err := r.Close(); !errors.Is(err, tc.device) {
			t.Errorf("close returned %v; the sound card said %v", err, tc.device)
		}
		if got := strings.Join(log.all(), ", "); got != "keyer closed, device closed" {
			t.Errorf("close did %q; want the keyer closed once, then the device (keyer error %v, device error %v)",
				got, tc.keyer, tc.device)
		}
	}
}
