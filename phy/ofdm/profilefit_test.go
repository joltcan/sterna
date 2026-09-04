package ofdm

import (
	"bytes"
	"strings"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// A profile too narrow to carry its own header is undecodable by everything,
// and nothing about it looks wrong until it is on the air.
//
// It was on the air. A 29-carrier profile was built to test a group-delay
// theory, deployed to two stations, and scored 0 of 60 both ways with the
// signal arriving at a healthy -26 dBFS. The profile was the bug: it modulates
// correctly, transmits correctly, and cannot be decoded by any receiver
// including one running the same profile. On a clean simulated channel at
// 30 dB it scores 0 of 5, which is where it should have been caught.
//
// The cause is that headerSymbol lays 2*(16+16+tail) coded bits onto 2*nCar
// QPSK cells and wraps -- bits[i] = coded[i%len(coded)]. Wrapping adds margin
// when there is room and truncates when there is not, and what falls off the
// end is the tail of the CRC.
func TestAProfileTooNarrowForItsHeaderIsRefused(t *testing.T) {
	// 29 carriers satisfies pilot congruence -- (29-1) % 7 == 0 -- so the
	// existing panic does not catch it. That is exactly why this one exists.
	for _, tc := range []struct{ carLo, carHi int }{
		{8, 22},  // 15 carriers
		{8, 29},  // 22
		{8, 36},  // 29
		{29, 57}, // 29, the one that was actually transmitted
	} {
		n := tc.carHi - tc.carLo + 1
		func() {
			defer func() {
				r := recover()
				if r == nil {
					t.Errorf("newProfile accepted %d carriers (%d..%d); such a profile "+
						"transmits perfectly and can never be decoded", n, tc.carLo, tc.carHi)
					return
				}
				if msg, _ := r.(string); !strings.Contains(msg, "header") {
					t.Errorf("%d carriers panicked with %q, which does not name the header "+
						"as the reason", n, msg)
				}
			}()
			newProfile("toonarrow", tc.carLo, tc.carHi, "NARROW")
		}()
	}

	// And the width that does work is still accepted, so the guard has not
	// simply been set above everything.
	newProfile("wide-enough", 8, 43, "NARROW") // 36 carriers
}

// Every profile the modem ships must survive its own loopback. This is the
// check that would have caught the above in seconds rather than on the air,
// and it guards the catalogue against the next addition too.
func TestEveryCatalogueProfileDecodesItsOwnFrames(t *testing.T) {
	if testing.Short() {
		t.Skip("modulates and demodulates every profile")
	}
	for _, p := range Profiles() {
		w, err := NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Errorf("%s: %v", p.Name(), err)
			continue
		}
		sent := payload(60, 3)
		burst, err := w.Modulate(sent)
		if err != nil {
			t.Errorf("%s: modulate: %v", p.Name(), err)
			continue
		}
		ok := 0
		for seed := int64(0); seed < 5; seed++ {
			var stream []int16
			stream = append(stream, make([]int16, sampleRate/2)...)
			stream = append(stream, burst...)
			stream = append(stream, make([]int16, sampleRate/2)...)
			ch := channel.New(channel.Config{SNRdB: 30, Seed: seed}, sampleRate)
			for _, f := range feed(w.NewRx(), ch.Apply(stream), 4800) {
				if bytes.Equal(f, sent) {
					ok++
					break
				}
			}
		}
		if ok != 5 {
			t.Errorf("%s (%d carriers, bins %d..%d) decoded %d of 5 of its own frames on a "+
				"clean 30 dB channel; a profile that cannot hear itself cannot hear anyone",
				p.Name(), p.nCar, p.carLo, p.carHi, ok)
		}
	}
}
