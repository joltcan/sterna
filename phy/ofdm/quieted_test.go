package ofdm

import (
	"math"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/internal/gatediag"
)

// Four alignments of the capture grid rather than the ten the gate's decode
// tests use: this is a count, not a decode on a knife edge, and the package
// under -race already runs close to go test's ten-minute default. The race
// build runs the first two (see sweep): each alignment is asserted on its
// own, on one goroutine, so the other two buy the detector nothing.
//
// The departure gate's own count (see quietedOnly), which the deaf-receiver
// warning reads to know that a margin taken from the peak level describes
// the hiss a region sat under rather than the region. It has to count what
// the departure gate alone admitted, and nothing a level over the idle
// channel's threshold would have admitted anyway: a count that claims a loud
// signal was a quieting takes away advice that was right.
func TestQuietedBurstsCountWhatOnlyTheDepartureGateAdmitted(t *testing.T) {
	w, want, frames := idAndConnect(t)
	ms := func(n int) int { return n * sampleRate / 1000 }
	// hear feeds a receiver idle for three seconds at idle dBFS, then air up
	// to upTo samples, in capture-sized chunks with the grid moved by shift.
	hear := func(rng *rand.Rand, idle float64, air []int16, upTo, shift int) (*Rx, int) {
		rx := w.NewRx()
		feed(rx, levelAt(rng, 3*sampleRate+shift, idle), 4800)
		got := len(feed(rx, air[:upTo], 4800))
		return rx, got
	}

	t.Run("a keyup that quiets open-squelch hiss", func(t *testing.T) {
		// birch's first keyup of 2026-09-28 (see TestTheFirstKeyupHeardOverHissIsDecoded):
		// everything it gated from the carrier's arrival to its drop was
		// the departure gate's alone — the frames are twenty dB under the
		// hiss the threshold was set from.
		for a := 0; a < sweep(4); a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			air, ends := quietedKeyup(rng, frames, -30, -61, -52, -92, 430, 230)
			rx, got := hear(rng, -30, air, ends[len(ends)-1]+ms(230), a*1200)
			if got != len(want) {
				t.Fatalf("grid moved %d: %d frames delivered, want %d; this test is not starting where the gate's own tests do", a*1200, got, len(want))
			}
			if b, q := rx.Bursts(), rx.quietedBursts(); b == 0 || q != b {
				t.Errorf("grid moved %d: %d bursts, %d of them counted as quieted; want every one, since nothing in the keyup stood over the hiss", a*1200, b, q)
			}
		}
	})

	t.Run("the same keyup through a closed squelch", func(t *testing.T) {
		// The floor learned from the radio's own noise is under the chain's
		// silence, so there is no band and no quieting: the ordinary gate
		// took all of it, and the margin describes it.
		for a := 0; a < sweep(4); a++ {
			rng := rand.New(rand.NewSource(int64(a + 1)))
			air, _ := quietedKeyup(rng, frames, -91, -61, -52, -92, 430, 230)
			rx, got := hear(rng, -91, air, len(air), a*1200)
			if got != len(want) {
				t.Fatalf("grid moved %d: %d frames delivered, want %d", a*1200, got, len(want))
			}
			if b, q := rx.Bursts(), rx.quietedBursts(); b == 0 || q != 0 {
				t.Errorf("grid moved %d: %d bursts, %d counted as quieted; a closed squelch has no departure to count", a*1200, b, q)
			}
		}
	})

	t.Run("a quieting that turns out to be loud", func(t *testing.T) {
		// A pending region is offered, and counted, as soon as a shortest
		// frame's worth has arrived — on a station idling in hiss that is
		// the carrier's quieting alone. What follows it here stands 14 dB
		// over the hiss, over the threshold the idle channel set, so the
		// count must give the region back to the ordinary gate: the peak
		// level is then that signal's, and so is the margin read from it.
		for a := 0; a < sweep(4); a++ {
			rng := rand.New(rand.NewSource(int64(a + 21)))
			var air []int16
			air = append(air, levelAt(rng, ms(1000), -61)...)
			lead := len(air)
			air = append(air, levelAt(rng, ms(1500), -16)...)
			loud := len(air)
			rx, _ := hear(rng, -30, air, lead, a*1200)
			if b, q := rx.Bursts(), rx.quietedBursts(); b != 1 || q != 1 {
				t.Fatalf("grid moved %d: after the quieted lead alone, %d bursts and %d quieted; want the lead offered and counted as one quieting", a*1200, b, q)
			}
			feed(rx, air[lead:loud], 4800)
			if q := rx.quietedBursts(); q != 0 {
				t.Errorf("grid moved %d: %d bursts still counted as quieted after a signal 14 dB over the hiss arrived in them (%d bursts in all)", a*1200, q, rx.Bursts())
			}
		}
	})

	t.Run("a weak carrier that quiets the hiss by 8 dB", func(t *testing.T) {
		// The case the count exists for. A carrier too weak to quiet the
		// hiss fully takes it down only 8 dB, the floor falls onto it, and
		// when the hiss comes back it stands under the threshold, so the
		// peak the status line reads is the hiss's while the floor is the
		// carrier's: a thin margin, whatever the signal was.
		for a := 0; a < sweep(4); a++ {
			rng := rand.New(rand.NewSource(int64(a + 61)))
			var air []int16
			air = append(air, levelAt(rng, ms(1500), -38)...)
			air = append(air, levelAt(rng, 2*sampleRate, -30)...)
			rx, got := hear(rng, -30, air, len(air), a*1200)
			if got != 0 {
				t.Fatalf("grid moved %d: noise decoded as %d frames", a*1200, got)
			}
			if b, q := rx.Bursts(), rx.quietedBursts(); b == 0 || q != b {
				t.Errorf("grid moved %d: %d bursts, %d counted as quieted; want every one", a*1200, b, q)
			}
			// cmd/sterna's TestDeafWatchGivesNoGainAdviceForAQuietedRegion
			// takes its margin from this floor.
			if f, _ := rx.Floor(); math.Abs(20*math.Log10(f)-(-38.7)) > 1.5 {
				t.Errorf("grid moved %d: the floor ended at %.1f dBFS, not on the carrier near -38.7", a*1200, 20*math.Log10(f))
			}
		}
	})
}

// The count reaches the radio through gatediag, not through a method, so the
// registration is the whole of its API and needs a test of its own.
func TestQuietedBurstsReachTheRadioThroughGatediag(t *testing.T) {
	w, _, frames := idAndConnect(t)
	rng := rand.New(rand.NewSource(1))
	air, _ := quietedKeyup(rng, frames, -30, -61, -52, -92, 430, 230)
	rx := w.NewRx()
	feed(rx, levelAt(rng, 3*sampleRate, -30), 4800)
	feed(rx, air, 4800)
	got, ok := gatediag.QuietedBursts(rx)
	if !ok || got != rx.quietedBursts() || got == 0 {
		t.Errorf("gatediag reports (%d, %v) for a receiver that counted %d", got, ok, rx.quietedBursts())
	}
	if n, ok := gatediag.QuietedBursts("not a receiver"); ok || n != 0 {
		t.Errorf("gatediag reports (%d, %v) for something that is not a receiver", n, ok)
	}
}
