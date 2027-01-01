package ofdm

import (
	"bytes"
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"github.com/joltcan/sterna/channel"
)

// What one look reads is bounded, whatever audio it is handed: the region it
// is offered and descentPasses times that under the region's own level.
//
// The audio is the security review's (2026-12-27, L-1): noise that steps down
// 3.2 dB at a time, eighteen times, six symbols a step, and then holds its
// lowest level, 26 rms, for as long as it is given. Under one step after
// another lies a stretch that is nearly all of it, and before there was a
// bound each was read in full: the one look at the end of the burst read it
// 10.9 times over with the 10 s tail used here, and with one of 70 s took
// 8.4 s of an Apple M4 Pro. The count is asserted and not the time, which is
// the machine's.
func TestAStaircaseOfLevelsIsNotReadForEveryStep(t *testing.T) {
	const steps, tail = 19, 10
	rng := rand.New(rand.NewSource(4))
	noise := func(n int, rms float64) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(max(-32768, min(32767, rng.NormFloat64()*rms)))
		}
		return out
	}
	level := func(k int) float64 { return 20000 * math.Pow(10, -3.2*float64(k)/20) }
	air := noise(2*sampleRate, 3)
	quiet := len(air)
	for k := 0; k < steps-1; k++ {
		air = append(air, noise(6*symLen, level(k))...)
	}
	air = append(air, noise(tail*sampleRate, level(steps-1))...)
	burst := len(air) - quiet
	air = append(air, noise(2*sampleRate, 3)...)

	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	most := 0
	for i := 0; i < len(air); i += 4800 {
		if got := rx.Process(air[i:min(len(air), i+4800)]); len(got) != 0 {
			t.Fatalf("noise was delivered as %d frames", len(got))
		}
		most = max(most, rx.read)
	}
	t.Logf("the longest look read %.1f times the burst", float64(most)/float64(burst))
	if most < 2*burst {
		t.Errorf("the longest look read %d samples of a burst of %d; the scene does not send it under a level and shows nothing", most, burst)
	}
	// The region has a margin of six symbols at the most about the burst. The
	// three is written out and not taken from descentPasses: it is what SPEC
	// 20.9.2 and SECURITY.md state, and a limit that moved with the constant
	// would pass whatever the constant said.
	if limit := 3 * (burst + 8*symLen); most > limit {
		t.Errorf("the longest look read %d samples, want %d at the most", most, limit)
	}
}

// relayedHeaders is the scene of the test below: six headers, the k-th for
// stated(k) octets, whose frames are kept heard, and a staircase that ends in
// tail seconds. The burst is air[quiet:quiet+burst].
func relayedHeaders(t *testing.T, prof *Profile, stated func(k int) int, tail int) (air []int16, quiet, burst int) {
	t.Helper()
	const headers, relay, dip, seg = 6, 14, 2, preambleSyms + 14 + 2
	const steps = 19
	rng := rand.New(rand.NewSource(4))
	noise := func(n int, rms float64) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(max(-32768, min(32767, rng.NormFloat64()*rms)))
		}
		return out
	}
	w, err := NewWaveformProfile("BPSK-1/2", prof)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	// pilots lays one symbol's pilots so that each body symbol in idx is read
	// in it as well as can be: the best of some random mixtures of their own.
	pilots := func(idx []int) []complex128 {
		best, bestV := make([]complex128, prof.nCar), -1.0
		for try := 0; try < 3000; try++ {
			c := make([]complex128, prof.nCar)
			for _, s := range idx {
				ph := cmplx.Rect(1, rng.Float64()*2*math.Pi)
				for i := range c {
					if prof.isPilot[i] {
						c[i] += ph * complex(pilotVal(i, s), 0)
					}
				}
			}
			var e, n float64
			for i, v := range c {
				if prof.isPilot[i] {
					e += real(v)*real(v) + imag(v)*imag(v)
					n++
				}
			}
			worst := 1.0
			for _, s := range idx {
				var g complex128
				for i, v := range c {
					if prof.isPilot[i] {
						g += v * complex(pilotVal(i, s), 0)
					}
				}
				worst = min(worst, (real(g)*real(g)+imag(g)*imag(g))/e/n)
			}
			if worst > bestV {
				best, bestV = c, worst
			}
		}
		return best
	}
	peak := 0.0
	for _, v := range w.symbolTime(prof.refFD, clipThreshold(1)) {
		peak = max(peak, math.Abs(v))
	}
	sum := make([]float64, (headers*seg+2)*symLen)
	for c, hz := range []float64{-40, 0, 40} {
		x := make([]float64, len(sum))
		for k := 0; k < headers; k++ {
			at := k * seg * symLen
			if k%3 == c {
				frame, err := w.Modulate(payload(stated(k), 1))
				if err != nil {
					t.Fatal(err)
				}
				for i, v := range frame[:rampLen+preambleSyms*symLen] {
					x[at+i] += float64(v)
				}
			}
			for m := 0; m < relay; m++ {
				var idx []int // of the headers so far at this offset, half in each half
				for q := c; q <= k; q += 3 {
					if q/3%2 == m*2/relay {
						idx = append(idx, (k-q)*seg+m)
					}
				}
				if len(idx) == 0 {
					continue
				}
				fd := make([]complex128, fftN)
				for i, v := range pilots(idx) {
					fd[prof.carLo+i] = 3 * v
				}
				for i, v := range w.symbolTime(fd, 1e9) {
					x[at+(preambleSyms+m)*symLen+i] += v * txPeak / peak * 0.56
				}
			}
		}
		if hz != 0 {
			x = derotate(x, hilbertAligned(x), hz)
		}
		for i, v := range x {
			sum[i] += v
		}
	}
	air = noise(2*sampleRate, 3)
	quiet = len(air)
	for _, v := range sum[:(headers*seg-dip)*symLen] {
		air = append(air, int16(max(-32000, min(32000, v+rng.NormFloat64()*3))))
	}
	for k := 0; k < steps; k++ {
		n := 6 * symLen
		if k == steps-1 {
			n = tail * sampleRate
		}
		air = append(air, noise(n, 20000*math.Pow(10, -3.2*float64(k)/20))...)
	}
	burst = len(air) - quiet
	return append(air, noise(3*sampleRate, 3)...), quiet, burst
}

// Nor may the looks one call makes add up to more. A settled region that
// delivers nothing is gone back into, at the first quiet that only a hold
// bridged, and behind that can be another header whose hold does the same.
//
// The audio was made for it (review of 2026-12-30). Six headers for 4095
// octets, at three carrier offsets in turn, each with fourteen symbols behind
// it and two of quiet. The symbols carry nothing but pilots, laid so that the
// headers before go on reading as heard: that keeps the quiet bridged, and
// each region that is gone back into runs to the end again. Behind them is the
// staircase of the test above, so that every look also uses up its descent.
// With nothing to stop it one 100 ms call read the burst 11.4 times over; with
// a tail of 45 s that took 5.9 s of an Apple M4 Pro.
//
// Three times the burst and 30 s, written out as in the test above, is what
// SPEC 20.9.2 and SECURITY.md state.
func TestARegionIsNotGoneBackIntoForEveryHeader(t *testing.T) {
	prof := AnyRadio
	air, _, burst := relayedHeaders(t, prof, func(int) int { return 4095 }, 20)
	for _, chunk := range []int{4800, len(air)} {
		q, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		rx := q.NewRx()
		most := 0
		for i := 0; i < len(air); i += chunk {
			before := rx.readTotal
			if got := rx.Process(air[i:min(len(air), i+chunk)]); len(got) != 0 {
				t.Fatalf("chunk %d: %d frames delivered, and none was sent whole", chunk, len(got))
			}
			most = max(most, rx.readTotal-before)
		}
		t.Logf("chunk %d: the longest call read %.1f times the burst; %d headers counted", chunk, float64(most)/float64(burst), rx.Undecoded())
		if most <= 3*(burst+8*symLen) {
			t.Errorf("chunk %d: the longest call read %d samples of a burst of %d; it went back over none of it and the scene shows nothing", chunk, most, burst)
		}
		if limit := 3*(burst+8*symLen) + 30*sampleRate; most > limit {
			t.Errorf("chunk %d: the longest call read %d samples, want %d at the most", chunk, most, limit)
		}
	}
}

// The 30 s is given once to the looks at a burst that is still arriving, and
// not again to each of them. The settled looks' account does not count what
// they read.
//
// The same scene with headers for 300 to 1000 octets, whose frames end one
// after another while the staircase arrives in calls of one second: settled
// looks have been over its start by then, and each call ends in a look that
// begins there. With the 30 s for each of those looks the calls read 136 s
// beyond three times the burst as it stood, and 24 s now (2026-12-31).
func TestTheThirtySecondsAreGivenOnceToAnArrivingBurst(t *testing.T) {
	air, quiet, burst := relayedHeaders(t, AnyRadio, func(k int) int { return 300 + 140*k }, 12)
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	beyond := 0
	for i, n := 0, quiet+3*sampleRate; i < len(air); i, n = i+n, sampleRate {
		end := min(len(air), i+n)
		before := rx.readTotal
		if got := rx.Process(air[i:end]); len(got) != 0 {
			t.Fatalf("%d frames delivered, and none was sent whole", len(got))
		}
		here := rx.readTotal - before
		t.Logf("call to %.1f s: read %.1f s", float64(end)/sampleRate, float64(here)/sampleRate)
		beyond += max(0, here-3*(min(end-quiet, burst)+8*symLen))
	}
	t.Logf("%.1f s read, %.1f s of it beyond three times the burst", float64(rx.readTotal)/sampleRate, float64(beyond)/sampleRate)
	if beyond > 30*sampleRate {
		t.Errorf("the calls read %.1f s beyond three times the burst as it stood, want 30 s at the most between them", float64(beyond)/sampleRate)
	}
}

// But they are given it. A settled look behind one of them does not find
// every frame it does, and refused the 30 s, two of 2000 random scenes lost a
// frame in calls of one second (2026-12-31). This is one of the two: hiss
// and three frames that lose their ends, of which the second still decodes.
func TestALookAtAnArrivingBurstMayUseTheThirtySeconds(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	air := levelAt(rng, 8*sampleRate, -85)
	copy(air[144000:], levelAt(rng, 3504, -28))
	copy(air[147504:], levelAt(rng, 6864, -32))
	second := payload(333, 2)
	for _, f := range []struct {
		at   int
		mode string
		p    []byte
		keep float64
	}{
		{154368, "BPSK-1/2", payload(162, 1), 0.57},
		{184542, "QPSK-1/2", second, 0.89},
		{226853, "QPSK-1/2", payload(269, 3), 0.93},
	} {
		w, err := NewWaveformProfile(f.mode, DataPortWide)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		x, err := w.Modulate(f.p)
		if err != nil {
			t.Fatal(err)
		}
		x = onCarrier(rng, x[:int(f.keep*float64(len(x)))], -48, -200)
		x = channel.New(channel.Config{NoNoise: true, Seed: 1, FreqOffsetHz: 40}, sampleRate).Apply(x)
		for i, v := range x {
			air[f.at+i] += v
		}
	}
	w, err := NewWaveformProfile("QPSK-1/2", DataPortWide)
	if err != nil {
		t.Fatal(err)
	}
	rx, heard := w.NewRx(), 0
	for i := 0; i < len(air); i += sampleRate {
		for _, p := range rx.Process(air[i:min(len(air), i+sampleRate)]) {
			if bytes.Equal(p, second) {
				heard++
			}
		}
	}
	if heard != 1 {
		t.Errorf("the second frame was delivered %d times, want once", heard)
	}
}

// And they are given it again for the next burst. A count that never began
// anew would leave a receiver on a busy channel without the 30 s for good, and
// only the frames lost under louder audio would say so. It begins anew when
// the scan has passed the audio it was taken for, and when a frame decodes.
func TestTheThirtySecondsComeBackForTheNextBurst(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	w.SetPayloadBlocks(maxFrameBlocks)
	air := levelAt(rand.New(rand.NewSource(1)), 2*sampleRate, -60)
	quiet := int64(len(air))

	// Two bursts that are no frames. The 30 s went on audio that ends with the
	// first, so the look at the second has the scan past it.
	rx := w.NewRx()
	rx.ahead, rx.aheadTo = goBackFree, quiet+sampleRate
	for i := 0; i < 2; i++ {
		burst := levelAt(rand.New(rand.NewSource(int64(2+i))), sampleRate, -20)
		before := rx.readTotal
		if got := rx.Process(append(append(append([]int16(nil), air...), burst...), air...)); len(got) != 0 || rx.readTotal == before {
			t.Fatalf("burst %d: %d frames delivered and %d samples read, want none and some", i, len(got), rx.readTotal-before)
		}
		if i == 0 && rx.ahead != goBackFree {
			t.Errorf("%.1f s counted as taken while the scan stood in that audio, want 30 s", float64(rx.ahead)/sampleRate)
		}
	}
	if rx.ahead != 0 {
		t.Errorf("%.1f s still counted as taken after the scan has passed that audio", float64(rx.ahead)/sampleRate)
	}

	// A frame inside the audio the 30 s went on.
	want := payload(200, 1)
	frame, err := w.Modulate(want)
	if err != nil {
		t.Fatal(err)
	}
	rx = w.NewRx()
	rx.ahead, rx.aheadTo = goBackFree, quiet+int64(60*sampleRate)
	got := rx.Process(append(append(append([]int16(nil), air...), frame...), air...))
	if len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("%d frames delivered, want the one sent", len(got))
	}
	if rx.aheadTo != 0 {
		t.Error("the 30 s stay used up after a frame has decoded")
	}
}

// The other way back is on the same account: a region that a cut frame's
// header would make longer is not asked for again when the account is empty.
//
// A frame with three symbols of its body cut out, handed over in one call, is
// delivered by going back: the first look has only the part ahead of the cut.
// With the account empty it is not, it is counted once, and the frame after
// it is delivered. The account is emptied by hand, because no scene has been
// found that comes to this limit by the reopening alone.
func TestARegionIsNotReopenedOnAnEmptyAccount(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		p := payload(400, 1)
		frame, err := w.Modulate(p)
		if err != nil {
			t.Fatal(err)
		}
		quiet := func(seconds float64) []int16 {
			return levelAt(rand.New(rand.NewSource(2)), int(seconds*sampleRate), -60)
		}
		cut := append([]int16(nil), frame...)
		at := rampLen + (preambleSyms+4)*symLen
		copy(cut[at:at+3*symLen], quiet(1))
		first := append(append(quiet(1), cut...), quiet(1)...)
		second := append(append([]int16(nil), frame...), quiet(1)...)

		for _, empty := range []bool{false, true} {
			rx := w.NewRx()
			if empty {
				rx.judgedTo, rx.judged = int64(len(first)), 100*len(first)
			}
			want := 1
			if empty {
				want = 0
			}
			if got := len(rx.Process(first)); got != want || rx.Undecoded() != 1-want {
				t.Errorf("%s, account empty %v: %d frames delivered and Undecoded %d, want %d and %d", prof.name, empty, got, rx.Undecoded(), want, 1-want)
			}
			if got := rx.Process(second); len(got) != 1 || !bytes.Equal(got[0], p) {
				t.Errorf("%s, account empty %v: %d frames delivered of the one behind it", prof.name, empty, len(got))
			}
		}
	}
}

// A frame that decodes closes the account: what is behind it is not charged
// for what was read ahead of it.
//
// The account is emptied by hand over the whole of the audio, which holds a
// frame and then one with three symbols of its body cut out. The second is
// delivered only by going back (the test above), so it comes out only if the
// first one closed the account.
func TestAFrameThatDecodesClosesTheAccount(t *testing.T) {
	for _, prof := range []*Profile{AnyRadio, DataPort, DataPortWide} {
		w, err := NewWaveformProfile("QPSK-1/2", prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		whole, behind := payload(400, 1), payload(400, 2)
		air := levelAt(rand.New(rand.NewSource(2)), sampleRate, -60)
		for _, p := range [][]byte{whole, behind} {
			frame, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(p, behind) {
				at := rampLen + (preambleSyms+4)*symLen
				copy(frame[at:at+3*symLen], levelAt(rand.New(rand.NewSource(3)), 3*symLen, -60))
			}
			air = append(append(air, frame...), levelAt(rand.New(rand.NewSource(4)), sampleRate, -60)...)
		}
		rx := w.NewRx()
		rx.judgedTo, rx.judged = int64(len(air)), 100*len(air)
		got := rx.Process(air)
		if len(got) != 2 || !bytes.Equal(got[0], whole) || !bytes.Equal(got[1], behind) {
			t.Errorf("%s: %d frames delivered, want the whole one and the cut one behind it", prof.name, len(got))
		}
	}
}

// The look that goes back may use the 30 s for its own descent, and not only
// for the way back: the frame it goes back for can lie under louder hiss.
//
// A frame that stops short, a whole one at another carrier offset, and hiss
// behind them, all in one call. The hiss sets the level the look begins at, so
// the whole frame is found only in the stretch under it. With the 30 s kept
// for the way back alone, 31 of 600 random scenes of this shape lost the whole
// frame and none does now (2026-12-31); these are three of them.
func TestAFrameUnderHissIsFoundOnTheWayBack(t *testing.T) {
	for _, tc := range []struct {
		prof              *Profile
		cut, whole, gapMs int     // octets, octets, and the quiet between the two
		keep, hz          float64 // how much of the first is sent, and half the offset between them
		hiss              [2]float64
	}{
		{AnyRadio, 450, 350, 80, 0.85, 20, [2]float64{-44, -36}},
		{DataPort, 500, 250, 50, 0.85, 40, [2]float64{-44, -40}},
		{DataPortWide, 350, 350, 50, 0.65, 20, [2]float64{-44, -40}},
	} {
		w, err := NewWaveformProfile("QPSK-1/2", tc.prof)
		if err != nil {
			t.Fatal(err)
		}
		w.SetPayloadBlocks(maxFrameBlocks)
		rng := rand.New(rand.NewSource(1))
		frame := func(p []byte, keep, hz float64) []int16 {
			f, err := w.Modulate(p)
			if err != nil {
				t.Fatal(err)
			}
			f = onCarrier(rng, f[:int(keep*float64(len(f)))], -48, -200)
			f = channel.New(channel.Config{NoNoise: true, Seed: 1, FreqOffsetHz: hz}, sampleRate).Apply(f)
			out := levelAt(rng, len(f), -85)
			for i, v := range f {
				out[i] += v
			}
			return out
		}
		whole := payload(tc.whole, 2)
		air := levelAt(rng, 3*sampleRate, -85)
		air = append(air, frame(payload(tc.cut, 1), tc.keep, tc.hz)...)
		air = append(air, levelAt(rng, tc.gapMs*sampleRate/1000, -85)...)
		air = append(air, frame(whole, 1, -tc.hz)...)
		for _, db := range tc.hiss {
			air = append(air, levelAt(rng, sampleRate/10, db)...)
		}
		air = append(air, levelAt(rng, 2*sampleRate, -85)...)

		rx := w.NewRx()
		if got := rx.Process(air); len(got) != 1 || !bytes.Equal(got[0], whole) || rx.Undecoded() != 1 {
			t.Errorf("%s: %d frames delivered and Undecoded %d, want the whole one, and the short one counted", tc.prof.name, len(got), rx.Undecoded())
		}
	}
}
