package ofdm

import (
	"bytes"
	"fmt"
	"math"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// DataPort is the default and has to stay the default, in the constructor as
// well as in the flags. Everything above this waveform — every existing
// capability record, every band plan, every radio without a data port —
// depends on an unqualified NewWaveform meaning narrow.
func TestNarrowIsTheDefault(t *testing.T) {
	w, err := NewWaveform("QPSK-1/2")
	if err != nil {
		t.Fatal(err)
	}
	if w.Profile() != DataPort {
		t.Fatalf("NewWaveform built the %s profile; narrow is the only safe default",
			w.Profile().Name())
	}
	if got := w.NewRx().Profile(); got != DataPort {
		t.Fatalf("the receiver inherited the %s profile from a narrow waveform", got.Name())
	}
	// A nil profile is the same defaulting decision, taken one layer down.
	w2, err := NewWaveformProfile("QPSK-1/2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w2.Profile() != DataPort {
		t.Fatalf("a nil profile built %s; it must fall back to narrow", w2.Profile().Name())
	}
	if newReceiver(nil).Profile() != DataPort {
		t.Fatal("a receiver built with no profile must fall back to narrow")
	}
}

// The narrow numerology is a published figure and a compatibility surface:
// it is in the package header, in docs/HARDWARE.md, and on the air. Moving it
// while making the width configurable would be the exact accident this test
// exists to prevent.
func TestNarrowNumerologyIsUnchanged(t *testing.T) {
	lo, hi, n := DataPort.Carriers()
	if lo != 8 || hi != 57 || n != 50 {
		t.Errorf("narrow occupies bins %d..%d (%d carriers), want 8..57 (50)", lo, hi, n)
	}
	if DataPort.nData != 42 {
		t.Errorf("narrow has %d data cells, want 42 (50 carriers less 8 pilots)", DataPort.nData)
	}
	if got := DataPort.TopHz(); math.Abs(got-2671.875) > 0.001 {
		t.Errorf("narrow's top carrier is %.3f Hz, want 2671.875", got)
	}
	if got := DataPort.Bandwidth(); got != "NARROW" {
		t.Errorf("narrow advertises %q", got)
	}
	// The 40-block clamp must not have started biting at narrow.
	for _, m := range Modes {
		if b := m.BlocksFor(DataPort); b < 1 {
			t.Errorf("%s: %d blocks", m.Name, b)
		}
	}
}

// Pilots must stay evenly spaced, with the top carrier a pilot and no pair of
// them adjacent. It is an unwritten constraint on the carrier range —
// (nCar-1) has to be a whole number of strides — and getting it wrong costs a
// data cell and puts two references side by side at the band edge, which is
// exactly where the estimate is worst and the spacing matters most.
func TestPilotsAreEvenlySpacedOnEveryProfile(t *testing.T) {
	for _, p := range Profiles() {
		last := -1
		pilots := 0
		for i, isP := range p.isPilot {
			if !isP {
				continue
			}
			pilots++
			if last >= 0 && i-last != pilotStride {
				t.Errorf("%s: pilots at %d and %d are %d carriers apart, want %d",
					p.name, last, i, i-last, pilotStride)
			}
			last = i
		}
		if !p.isPilot[0] || !p.isPilot[p.nCar-1] {
			t.Errorf("%s: the first and last carriers must both be pilots", p.name)
		}
		if pilots+p.nData != p.nCar {
			t.Errorf("%s: %d pilots + %d data != %d carriers", p.name, pilots, p.nData, p.nCar)
		}
		t.Logf("%-6s bins %3d..%3d  %3d carriers  %2d pilots  %3d data  top %7.1f Hz  "+
			"occupied %6.1f Hz  in-band gap %.2f dB",
			p.name, p.carLo, p.carHi, p.nCar, pilots, p.nData, p.TopHz(), p.OccupiedHz(),
			10*math.Log10(fftN/(2*float64(p.nCar))))
	}
}

// A carrier range that breaks the pilot spacing must be refused at
// construction, not shipped. 128 is the trap: 6000 Hz is the round number a
// data port is specified at, and it is the one value in the neighbourhood
// whose pilots collide.
func TestAnUnusableCarrierRangeIsRefused(t *testing.T) {
	for _, bad := range []struct {
		name     string
		lo, hi   int
		expected string
	}{
		{"pilot collision", 8, 128, "(nCar-1) not a multiple of the stride"},
		{"past Nyquist", 8, 512, "carHi at or above the Nyquist bin"},
		{"inverted", 57, 8, "carHi below carLo"},
		{"DC", 0, 57, "carLo at DC"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("newProfile(%d, %d) was accepted; %s must be refused",
						bad.lo, bad.hi, bad.expected)
				}
			}()
			newProfile(bad.name, bad.lo, bad.hi, "NARROW")
		}()
	}
}

// Every mode of every profile has to carry a payload, and the sizes that
// matter are the extremes: a full frame, and an acknowledgement.
//
// The short case is the one that found a real fault. The burst gate's minimum
// used to be a flat six symbols, which is right for narrow — no narrow mode
// can build a frame shorter than that — and wrong for wide, where the two
// densest modes fit a 13-byte frame into a single data symbol. Every wide ACK
// in QAM64-3/4 and QAM256-3/4 was thrown away before acquisition ran.
func TestEveryModeRoundTripsOnEveryProfile(t *testing.T) {
	for _, p := range Profiles() {
		for _, m := range Modes {
			w, err := NewWaveformProfile(m.Name, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{13, w.MaxPayload()} {
				want := payload(n, int64(n))
				pcm, err := w.Modulate(want)
				if err != nil {
					t.Fatalf("%s/%s n=%d: %v", p.name, m.Name, n, err)
				}
				got := feed(w.NewRx(), pad(pcm), 4800)
				if len(got) != 1 || !bytes.Equal(got[0], want) {
					t.Errorf("%s/%s n=%d: decoded %d frames from a %d-sample burst "+
						"(%.2f symbols), want one matching",
						p.name, m.Name, n, len(got), len(pcm), float64(len(pcm))/symLen)
				}
			}
		}
	}
}

// The two profiles must not hear each other, and must be silent about it.
//
// There is no negotiation and there cannot be: a receiver matched-filters
// against its own profile's sync symbol, so a foreign burst never acquires,
// and even if it did the header is QPSK across a different number of carriers
// and folds into the CRC differently. What matters is the failure mode. "A bad
// decode must be silent, never wrong" is the standing rule here, so the bar is
// zero frames, zero panics and — the part worth stating separately — never a
// payload that the far end did not send.
func TestProfilesDoNotHearEachOther(t *testing.T) {
	// The full product is every profile pair, every mode, both payload
	// sizes and three channel cases: ~32 s of brute force. Under -race the
	// same cells cost an order of magnitude more and the package blows past
	// go test's 600 s default timeout — the timeout that CLAUDE.md's
	// `go test -race ./...` hand-back check trips on. The race detector is
	// here to find data races, not to re-prove this table, so under it run a
	// representative subset that keeps the bar intact: one profile pair in
	// both directions, the first and last mode (the bits-per-symbol
	// extremes), both payload sizes, and the two channel cases that earn
	// their keep — near-clean, the strongest false-acquisition case, and
	// 15 dB, the case where a header CRC passes by accident.
	profilesToTest := Profiles()
	modesToTest := Modes
	cfgs := []channel.Config{
		{NoNoise: true},
		{SNRdB: 30, Seed: 1},
		{SNRdB: 15, Seed: 2},
	}
	if raceEnabled {
		profilesToTest = profilesToTest[:2]
		modesToTest = []Mode{Modes[0], Modes[len(Modes)-1]}
		cfgs = cfgs[1:]
	}
	for _, tx := range profilesToTest {
		for _, rx := range profilesToTest {
			if tx == rx {
				continue
			}
			for _, m := range modesToTest {
				sender, err := NewWaveformProfile(m.Name, tx)
				if err != nil {
					t.Fatal(err)
				}
				listener, err := NewWaveformProfile(m.Name, rx)
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range []int{13, sender.MaxPayload()} {
					sent := payload(n, int64(n))
					pcm, err := sender.Modulate(sent)
					if err != nil {
						t.Fatal(err)
					}
					// Clean, then noisy. A perfect channel is the strongest
					// case for a false acquisition, and noise is the case
					// where a header CRC is most likely to pass by accident.
					for _, cfg := range cfgs {
						dirty := channel.New(cfg, sampleRate).Apply(pad(pcm))
						r := listener.NewRx()
						got := feed(r, dirty, 4800)
						if len(got) != 0 {
							t.Errorf("%s transmitter, %s receiver, %s, %d bytes: "+
								"delivered %d frames (first %d bytes, equal to what was "+
								"sent: %v) — a foreign profile must be silence, never bytes",
								tx.name, rx.name, m.Name, n, len(got), len(got[0]),
								bytes.Equal(got[0], sent))
						}
					}
				}
			}
		}
	}
}

// Two receivers of *different* profiles in one process, at once.
//
// TestConcurrentReceiversDoNotRace already covers one profile in eight
// goroutines, and it would have kept passing through the fault this case
// exists to catch: the matched-filter template used to be a package-level
// slice filled under a sync.Once, so with two widths alive the first receiver
// to run would have installed its own and every receiver of the other profile
// would have correlated against carriers it does not use. Race-free, silent,
// and completely deaf. Run with -race.
func TestConcurrentReceiversOfTwoProfilesDoNotRace(t *testing.T) {
	type arm struct {
		w    *Waveform
		want []byte
		pcm  []int16
	}
	var arms []arm
	for i, p := range Profiles() {
		w, err := NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		want := payload(w.MaxPayload(), int64(90+i))
		pcm, err := w.Modulate(want)
		if err != nil {
			t.Fatal(err)
		}
		arms = append(arms, arm{w, want, pad(pcm)})
	}

	const perArm = 4
	errs := make(chan error, perArm*len(arms))
	for _, a := range arms {
		for i := 0; i < perArm; i++ {
			go func(a arm) {
				got := a.w.NewReceiver().Process(a.pcm)
				if len(got) != 1 || !bytes.Equal(got[0], a.want) {
					errs <- fmt.Errorf("%s: decoded %d frames, want one matching",
						a.w.Profile().Name(), len(got))
					return
				}
				errs <- nil
			}(a)
		}
	}
	// And the cross case in the same storm: a receiver of one profile fed the
	// other's burst must still deliver nothing.
	cross := make(chan error, len(arms))
	for i, a := range arms {
		other := arms[(i+1)%len(arms)]
		go func(listener *Waveform, pcm []int16) {
			if got := listener.NewReceiver().Process(pcm); len(got) != 0 {
				cross <- fmt.Errorf("%s receiver delivered %d frames of a foreign profile",
					listener.Profile().Name(), len(got))
				return
			}
			cross <- nil
		}(a.w, other.pcm)
	}
	for i := 0; i < perArm*len(arms); i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	for range arms {
		if err := <-cross; err != nil {
			t.Error(err)
		}
	}
}

// What the wide profile buys and what it costs, recorded rather than asserted
// loosely: the ladder's payload capacity and airtime at both widths.
//
// The one hard assertion is the direction. DataPortWide has to carry meaningfully more
// per second or there is no reason to accept 20 kHz of channel for it.
func TestWideCarriesMoreThanNarrow(t *testing.T) {
	rate := func(p *Profile, m Mode) (int, float64, float64) {
		w, err := NewWaveformProfile(m.Name, p)
		if err != nil {
			t.Fatal(err)
		}
		n := w.MaxPayload()
		d := w.FrameDuration(n).Seconds()
		return n, d, float64(n*8) / d
	}
	for _, m := range Modes {
		nn, nd, nbps := rate(DataPort, m)
		wn, wd, wbps := rate(DataPortWide, m)
		t.Logf("%-11s narrow %4d B %.3f s %6.0f bps   wide %4d B %.3f s %6.0f bps   x%.2f",
			m.Name, nn, nd, nbps, wn, wd, wbps, wbps/nbps)
		if wbps <= nbps*1.2 {
			t.Errorf("%s: wide carries %.0f bps against narrow's %.0f — the extra "+
				"bandwidth is not buying anything", m.Name, wbps, nbps)
		}
	}
}

// The in-band SNR the receiver reports is measured over the occupied carriers,
// so converting a wideband figure to it depends on how many there are. The
// formula in Rx.SNR's comment follows the profile; this checks that the
// estimator itself does too, on a profile it was never developed against.
//
// The applied level is 24 dB rather than the 18 the narrow test uses, because
// the wide profile takes 2.97 dB less in-band SNR from the same wideband noise
// and 18 dB applied is no longer a level at which the top of the ladder
// decodes. That is not an estimator fault, it is the conversion doing its job.
func TestReportedSNRFollowsTheProfile(t *testing.T) {
	const applied = 24
	gap := inBandGap(DataPortWide)
	for _, mode := range []string{"BPSK-1/2", "QAM16-1/2"} {
		w, err := NewWaveformProfile(mode, DataPortWide)
		if err != nil {
			t.Fatal(err)
		}
		var sum float64
		got := 0
		for i := 0; i < 4; i++ {
			ch := channel.New(channel.Config{SNRdB: applied, Seed: int64(i + 1)}, sampleRate)
			p := payload(w.MaxPayload()-13, int64(i))
			pcm, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			s := make([]int16, 0, len(pcm)+sampleRate)
			s = append(s, make([]int16, sampleRate/2)...)
			s = append(s, ch.Apply(pcm)...)
			s = append(s, make([]int16, sampleRate/2)...)
			rx := w.NewRx()
			if f := rx.Process(s); len(f) > 0 {
				sum += rx.SNR()
				got++
			}
		}
		if got == 0 {
			t.Fatalf("wide/%s did not decode at %d dB applied", mode, applied)
		}
		mean := sum / float64(got)
		t.Logf("wide/%-10s %.2f dB reported, %.2f dB in-band (gap %.2f)",
			mode, mean, applied+gap, gap)
		if d := mean - (applied + gap); math.Abs(d) > 1.5 {
			t.Errorf("wide/%s reported %.2f dB against %.2f dB in-band — off by %.2f. "+
				"The conversion is 10*log10(fftN/(2*nCar)) and nCar moves with the profile; "+
				"a %.2f dB error is the narrow value (%.2f) baked in somewhere",
				mode, mean, applied+gap, d, inBandGap(DataPort)-gap, inBandGap(DataPort))
		}
	}
}

// The foreign-profile probes are built on the radio's goroutine while the rate
// ladder moves the mode on the session's, with no lock between them, so the
// probes must be built from the profile alone. They were built through
// NewWaveformProfile(w.mode.Name, ...), reading the very field StepDown
// writes. Run with -race.
func TestForeignProfileProbesDoNotReadTheLadder(t *testing.T) {
	w, err := NewWaveformProfile("QAM16-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			for w.StepDown() {
			}
			for w.StepUp() {
			}
		}
	}()
	for i := 0; i < 200; i++ {
		probes := w.ForeignProfileProbes()
		if len(probes) != len(Profiles())-1 {
			t.Fatalf("%d probes for %d other profiles", len(probes), len(Profiles())-1)
		}
		if _, own := probes[AnyRadio.Name()]; own {
			t.Fatal("a probe for our own profile: it can only repeat what our receiver said")
		}
	}
	<-done
}
