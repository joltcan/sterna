package ofdm

import (
	"bytes"
	"math/rand"
	"runtime"
	"testing"
)

// A listening station spends almost all of its life hearing a quiet channel,
// and the receiver used to keep every sample of it: the buffer trim only ran
// when a burst completed, and a quiet channel never completes one. Both bench
// stations leaked at the raw capture rate as float64 — 365 MB in nine
// minutes, 2.5 GB peak in a quarter of an hour — while re-scanning and
// re-sorting the whole history on every chunk. The fix releases audio that
// has been scanned and found quiet; these tests pin it, and pin that the
// release does not eat the front of a frame that follows the quiet.

// An hour-scale quiet channel must hold the buffer at seconds, not history.
func TestQuietChannelDoesNotAccumulate(t *testing.T) {
	rx := newReceiver(AnyRadio)
	rng := rand.New(rand.NewSource(1))

	// One minute of low-level noise in sound-card sized chunks. At the old
	// behaviour this ends at 2.88M samples retained; bounded behaviour stays
	// within the scan hysteresis (eight symbols) plus the retained tail.
	chunk := make([]int16, 4800)
	for i := 0; i < 600; i++ {
		for j := range chunk {
			chunk[j] = int16(rng.Intn(64) - 32)
		}
		rx.Process(chunk)
	}

	if limit := 16 * symLen; len(rx.buf) > limit {
		t.Fatalf("after one minute of quiet the receiver retains %d samples, want at most %d — the quiet-channel release is not running", len(rx.buf), limit)
	}
}

// A continuous carrier above the gate threshold is "a burst still arriving"
// forever. The buffer may hold the carrier, never the session: the quiet
// before it must still be released.
func TestContinuousCarrierBoundsTheBufferAtTheCarrier(t *testing.T) {
	rx := newReceiver(AnyRadio)
	rng := rand.New(rand.NewSource(2))

	// Ten seconds of quiet to learn a floor and pile up history...
	chunk := make([]int16, 4800)
	for i := 0; i < 100; i++ {
		for j := range chunk {
			chunk[j] = int16(rng.Intn(64) - 32)
		}
		rx.Process(chunk)
	}
	// ...then a loud unmodulated-carrier stand-in that never ends.
	for i := 0; i < 100; i++ {
		for j := range chunk {
			chunk[j] = int16(8000 * (1 - 2*(j%2)))
		}
		rx.Process(chunk)
	}

	// The carrier itself is ten seconds = 480000 samples; the quiet decade
	// before it must be gone.
	if limit := 480000 + 16*symLen; len(rx.buf) > limit {
		t.Fatalf("receiver retains %d samples against a continuous carrier, want at most the carrier itself (%d) — quiet before a pending burst is not released", len(rx.buf), limit)
	}
}

// The bench station that kept leaking after the quiet-channel release: it
// booted into a few chunks of interface silence, learned its floor from
// them, and the radio's open squelch then delivered steady hiss 40 dB above
// that floor — one eternal pending burst, whose retained quiet tail kept the
// floor pinned so the deaf-recovery path could never run. The pending-burst
// cap must release it, tail included, and the floor must then climb to the
// real channel and resume steady release.
func TestSquelchOpeningOntoHissDoesNotAccumulate(t *testing.T) {
	rx := newReceiver(AnyRadio)
	rng := rand.New(rand.NewSource(4))

	chunk := make([]int16, 4800)
	for i := 0; i < 20; i++ { // two seconds of interface boot silence
		for j := range chunk {
			chunk[j] = int16(rng.Intn(8) - 4)
		}
		rx.Process(chunk)
	}

	limit := pendingBurstMax + 16*symLen
	worst := 0
	for i := 0; i < 1700; i++ { // 170 s of -19 dBFS open-squelch hiss
		for j := range chunk {
			chunk[j] = int16(rng.Intn(12000) - 6000)
		}
		rx.Process(chunk)
		if len(rx.buf) > worst {
			worst = len(rx.buf)
		}
		if len(rx.buf) > limit {
			t.Fatalf("at %d s of hiss the receiver retains %d samples, want at most %d — the pending-burst cap is not releasing", 2+i/10, len(rx.buf), limit)
		}
	}
	// After the cap fires once and the floor climbs to the hiss, release
	// must be steady again — the buffer back at seconds, not another cycle.
	if steady := 16 * symLen; len(rx.buf) > steady {
		t.Fatalf("after the floor should have recovered the receiver still retains %d samples, want at most %d — deaf recovery never ran", len(rx.buf), steady)
	}
	if worst <= 16*symLen {
		t.Fatalf("the hiss never accumulated at all (worst %d) — this test is not exercising the pinned-floor path it exists for", worst)
	}
}

// Releasing quiet must not cost the frame that arrives after it: the trim
// keeps the leading margin the decoder takes and the quiet the floor tracker
// learns from.
func TestFrameAfterLongQuietStillDecodes(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0x5a}, 64)
	pcm, err := w.Modulate(payload)
	if err != nil {
		t.Fatal(err)
	}

	rx := w.NewRx()
	rng := rand.New(rand.NewSource(3))
	chunk := make([]int16, 4800)
	for i := 0; i < 300; i++ { // thirty seconds of quiet first
		for j := range chunk {
			chunk[j] = int16(rng.Intn(64) - 32)
		}
		rx.Process(chunk)
	}

	var got [][]byte
	for lo := 0; lo < len(pcm); lo += 4800 {
		hi := lo + 4800
		if hi > len(pcm) {
			hi = len(pcm)
		}
		got = append(got, rx.Process(pcm[lo:hi])...)
	}
	// The tail that proves the burst ended is noise, not exact zeros: a real
	// channel's bursts end into hiss, and a zero tail sits below any
	// threshold at all — including one derived from a collapsed floor — so
	// it would mask exactly the floor faults this file exists to catch.
	for i := 0; i < 10; i++ {
		for j := range chunk {
			chunk[j] = int16(rng.Intn(64) - 32)
		}
		got = append(got, rx.Process(chunk)...)
	}

	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("frame after long quiet: got %d frames, want the 64-byte payload back", len(got))
	}
}

// One 100 ms all-zero capture chunk — a routine USB underrun — must not
// deafen the receiver. It used to: the highpass rings a zeroed chunk down to
// tiny positive powers, the shrunken scan window put them at the floor
// tracker's percentile index, and the fall branch believed them — floor to
// 1e-187 in one call, the channel's own noise an eternal pending burst, and
// a valid frame five seconds later silently discarded. Found by adversarial
// review of the buffer-release change, reproduced empirically before fixing.
func TestDropoutDoesNotDeafenTheReceiver(t *testing.T) {
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0xa5}, 64)
	pcm, err := w.Modulate(payload)
	if err != nil {
		t.Fatal(err)
	}

	rx := w.NewRx()
	rng := rand.New(rand.NewSource(5))
	chunk := make([]int16, 4800)
	noise := func() {
		for j := range chunk {
			chunk[j] = int16(rng.Intn(64) - 32)
		}
	}
	var got [][]byte
	feed := func(n int) {
		for i := 0; i < n; i++ {
			noise()
			got = append(got, rx.Process(chunk)...)
		}
	}

	feed(300)                                             // thirty seconds to learn the real floor
	got = append(got, rx.Process(make([]int16, 4800))...) // the dropout
	// Two seconds later a frame arrives — inside the window every recovery
	// path is still digging out of, so only not collapsing in the first
	// place saves it.
	feed(20)
	for lo := 0; lo < len(pcm); lo += 4800 {
		hi := lo + 4800
		if hi > len(pcm) {
			hi = len(pcm)
		}
		got = append(got, rx.Process(pcm[lo:hi])...)
	}
	feed(10) // and ends into noise, as on a real channel

	if len(got) != 1 || !bytes.Equal(got[0], payload) {
		t.Fatalf("a frame five seconds after one dropped chunk: got %d frames, want 1 — the dropout deafened the receiver", len(got))
	}
	if limit := 16 * symLen; len(rx.buf) > limit {
		t.Fatalf("after the dropout the receiver retains %d samples, want at most %d — the floor never recovered", len(rx.buf), limit)
	}
}

// A gap-terminated region past the completed-side cap must be released
// unread, exactly like the still-arriving case: attempting to decode
// eighty-odd seconds of hiss builds region-sized analytic signals and
// correlations — a transient of hundreds of megabytes and seconds of stall
// on a Pi-class host. The region here is deliberately between the two caps:
// long enough that the completed bound must fire, short enough that the
// pending bound has not already eaten it — which is the only window in
// which a completed region can be giant at all.
func TestGiantCompletedRegionIsReleasedUnread(t *testing.T) {
	rx := newReceiver(AnyRadio)
	rng := rand.New(rand.NewSource(6))

	chunk := make([]int16, 4800)
	for i := 0; i < 20; i++ { // faint but plausible noise: the low floor
		for j := range chunk {
			chunk[j] = int16(rng.Intn(16) - 8)
		}
		rx.Process(chunk)
	}
	for i := 0; i < 860; i++ { // 86 s of loud hiss: past completed, under pending
		for j := range chunk {
			chunk[j] = int16(rng.Intn(12000) - 6000)
		}
		rx.Process(chunk)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for j := range chunk { // the gap that completes the region
		chunk[j] = int16(rng.Intn(16) - 8)
	}
	if frames := rx.Process(chunk); len(frames) != 0 {
		t.Fatalf("decoded %d frames out of ninety seconds of hiss", len(frames))
	}
	runtime.ReadMemStats(&after)

	if spent := after.TotalAlloc - before.TotalAlloc; spent > 50<<20 {
		t.Fatalf("completing the giant region allocated %d MB — it went through the decode path instead of being released unread", spent>>20)
	}
}
