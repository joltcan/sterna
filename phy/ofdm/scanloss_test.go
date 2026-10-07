package ofdm

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// Two ways the streaming scan lost a frame that its own recording holds, both
// caught on 2026-09-25 by an open-squelch receiver (birch, Digirig, alder->birch
// at TXDelay 900 ms, QPSK-3/4 retry of a four-frame window). Both fixtures are
// cut on the capture's own 4800-sample chunk grid, so the chunks below are the
// chunks the live receiver was handed.
//
// Frames are identified by the SHA-256 of their payload. The four data frames
// were decoded independently from the NEXT retransmission of the same window,
// at QPSK-1/2 25 s later, and are byte-identical: so a delivered frame is
// checked against what was actually sent, not against what this receiver
// happens to produce.
var scanLossSent = map[string]string{
	"3088da52f733af5476d0cd9a3c9f0e1668aabbd856f6b13636b50b5f37407e0a": "DATA seq 1",
	"75598c9971f0b7452b9c85c72d23c08e8bb573326e91d100cdc980642288c6e6": "DATA seq 2",
	"dbce2cc9323ee68075b94852e01604312bcbd415bd702068c7bdb512b443a6e1": "DATA seq 3",
	"160e923fae7c63ba828f6ef63b578f875a5a5f8d576cf9d46e4d247bb2582a1a": "DATA seq 4 (poll)",
	"ebd88451c16c449f28f966da7a0d94b1b4111139bc48d92722db103c326a01fd": "DISC",
}

// scanLossFeed hands pcm to rx in capture-sized chunks and reports, for each
// delivered frame, what it was and the stream time at which it came out.
func scanLossFeed(t *testing.T, rx *Rx, pcm []int16, t0 float64, got map[string]float64) {
	t.Helper()
	const chunk = 4800
	for i := 0; i+chunk <= len(pcm); i += chunk {
		for _, f := range rx.Process(pcm[i : i+chunk]) {
			sum := sha256.Sum256(f)
			h := hex.EncodeToString(sum[:])
			name, ok := scanLossSent[h]
			if !ok {
				t.Fatalf("delivered a %d-byte frame that was never sent (sha256 %s)", len(f), h)
			}
			if _, dup := got[name]; dup {
				t.Fatalf("delivered %s twice", name)
			}
			got[name] = t0 + float64(i+chunk)/sampleRate
		}
	}
}

// A frame that fails must not take the next frame of the same key-up with it.
//
// 8.9 s of the capture (59.5-68.4 s): the tail of the far station's carrier
// lead, then four frames 50 ms apart. The third fails at 13/14 blocks -- the
// path was that marginal -- and the fourth, the poll frame, is clean: it
// decodes 14/14 on its own. The live receiver read the poll frame's header,
// scheduled its retry, and never delivered it, and the sender timed out.
//
// What happened in between: five seconds into the key-up the floor tracker's
// deaf-recovery step saw a buffer with no quiet in it (the radio mute the floor
// was learned from had just been trimmed away) and lifted the floor from -90
// to -72 dBFS in one call. That put the 50 ms gap between frames three and
// four -- quieted carrier, -63 dBFS at its lowest -- under the new threshold,
// splitting the key-up into a settled region that ended in the gap. The
// settled pass tried frame three, failed, and consumed the region with its
// four-symbol margin: 87 ms, 37 ms into frame four, sync symbol included.
//
// That jump no longer happens. Since 2026-10-06 the deaf-recovery count stands
// still while a frame whose header has been read is arriving and after a frame
// decodes (see floorDeafAfter), so this capture stays one region: frame three
// fails in the streaming scan, and frame four's decode moves the scan past it.
// What this test pins is what the receiver must still do with the real audio:
// deliver the poll frame on time after the failed frame, and count the failed
// one, which that path used to leave uncounted (see noteAttempt). The
// settled-region consumption it was written for is pinned by its synthetic
// twin in scanguard_test.go, because no stand-in floor brings it back here:
// with the silence replaced by noise, the key-up stays whole from -90 to
// -80 dBFS, frame three decodes from -78, and by -70 the poll is lost
// whether the consumption stops at the next energy or not.
//
// The half second of digital silence stands in for the radio mute the live
// floor was learned from.
//
// The hum retry recovers frame three (see the test after this one), so it is
// off here: what this test pins is the scan's handling of a frame that stays
// dead, and the retry does not save every frame.
func TestAFrameAfterAFailedFrameIsNotConsumedWithIt(t *testing.T) {
	const path = "../../debug/ofdm-f4-after-failed-f3-20260925.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	rx.hum.off = true
	got := map[string]float64{}
	const lead = 0.5
	scanLossFeed(t, rx, make([]int16, int(lead*sampleRate)), 0, got)
	scanLossFeed(t, rx, pcm, lead, got)

	if _, ok := got["DATA seq 3"]; ok {
		t.Fatalf("frame three decoded: this test is not exercising the failed-frame path it exists for")
	}
	if u := rx.Undecoded(); u != 1 {
		t.Errorf("Undecoded() = %d, want 1: frame three's header decodes and its payload does not", u)
	}
	// Frame four's sync is at 6.40 s into the cut and it ends at 8.38 s; it
	// must come out with the chunk that completes it, not seconds later.
	at, ok := got["DATA seq 4 (poll)"]
	if !ok {
		t.Fatalf("the poll frame was never delivered (got %v): the failed frame before it "+
			"consumed its sync symbol", got)
	}
	if end := lead + 8.38; at > end+0.2 {
		t.Errorf("poll frame delivered at %.2f s, %.2f s after it ended", at, at-end)
	}
	for _, want := range []string{"DATA seq 1", "DATA seq 2"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s not delivered (got %v)", want, got)
		}
	}
}

// The same key-up with the hum retry on: frame three, which died at 13 of 14
// blocks, is the frame that was sent — its SHA-256 is the one decoded from
// the next retransmission — and the poll frame after it still comes out with
// the chunk that completes it.
func TestTheHumRetryRecoversFrameThreeOfTheKeyup(t *testing.T) {
	const path = "../../debug/ofdm-f4-after-failed-f3-20260925.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	w, err := NewWaveformProfile("QPSK-3/4", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	got := map[string]float64{}
	const lead = 0.5
	scanLossFeed(t, rx, make([]int16, int(lead*sampleRate)), 0, got)
	scanLossFeed(t, rx, pcm, lead, got)

	for _, want := range []string{"DATA seq 1", "DATA seq 2", "DATA seq 3", "DATA seq 4 (poll)"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s not delivered (got %v)", want, got)
		}
	}
	if at, ok := got["DATA seq 4 (poll)"]; ok && at > lead+8.38+0.2 {
		t.Errorf("poll frame delivered at %.2f s, %.2f s after it ended", at, at-lead-8.38)
	}
	if u := rx.Undecoded(); u != 0 {
		t.Errorf("Undecoded() = %d, want 0: every frame whose header decoded was delivered", u)
	}
}

// A frame that is one symbol short of complete when a pending scan reaches it
// must be waited for, not written off.
//
// 3.2 s of the capture (104.0-107.2 s), starting where this station's receiver
// was reset after its own acknowledgement: open-squelch hiss, the far station's
// carrier quietening it, and a DISC. With the reset at this chunk the scan
// cadence put a pending scan 962 samples before the DISC's end. Its header
// decoded; the frame was let through the "not yet arrived" check (which allows
// a symbol of slack), ran off the end of the audio in the data pass, and came
// back as nothing -- so the scan marker moved eight symbols short of the
// region's end, past the DISC's sync. The settled pass later could not find it
// either: that region began in the hiss, 25 dB louder than the carrier-quieted
// DISC, and sync candidates must carry a quarter of the region's peak energy.
// Live, the far end never saw its DISC acknowledged. Reset one chunk earlier
// or later and it decodes, which is why the whole-file decode always found it.
func TestAFrameShortOfCompleteAtAPendingScanIsRetried(t *testing.T) {
	const path = "../../debug/ofdm-disc-after-reset-20260925.wav"
	pcm, err := readWAVForTest(path)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", path, err)
	}
	w, err := NewWaveformProfile("QPSK-1/2", AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewRx()
	got := map[string]float64{}
	// The live floor was learned from the radio's mute; silence stands in.
	scanLossFeed(t, rx, make([]int16, sampleRate/2), 0, got)
	rx.Reset() // our own acknowledgement has just ended
	scanLossFeed(t, rx, pcm, 0, got)

	// The DISC's sync is at 2.32 s into the cut and it ends at 2.62 s.
	at, ok := got["DISC"]
	if !ok {
		t.Fatalf("the DISC was never delivered (got %v): a pending scan wrote it off "+
			"one symbol short of complete", got)
	}
	if end := 2.62; at > end+0.2 {
		t.Errorf("DISC delivered at %.2f s, %.2f s after it ended", at, at-end)
	}
}
