package radio

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A station on the wrong profile that keys short frames was told nothing.
//
// On air 2026-10-07 birch (anyradio, squelch open) heard alder key six 247 ms
// dataport frames with a 500 ms TX delay, 4 s apart, and said nothing at all:
// carrier sense read each keyup as a busy spell of 0.9-1.0 s, under the 1.5 s
// the foreign-profile probe asked of one spell, and the only probe of the run
// was on birch's own start-up. The capture is
// debug/ofdm-foreign-dataport-short-keyups-20261007.wav.

// The spells carrier sense made of that capture, in 100 ms chunks: start-up
// while the squelch was unlearned, then each keyup and the one-chunk unmute
// click 0.7 s after it, then a last click. Measured by replaying the capture
// through a Radio with a chunk-counting device.
var shortKeyupSpells = []struct {
	chunks int
	what   string
}{
	{19, "start-up"},
	{10, "keyup 1"}, {1, "click"},
	{9, "keyup 2"}, {1, "click"},
	{10, "keyup 3"}, {1, "click"},
	{10, "keyup 4"}, {1, "click"},
	{10, "keyup 5"}, {1, "click"},
	{9, "keyup 6"}, {1, "click"},
	{1, "click"},
}

// Judged one spell at a time, against the same 1.5 s, only the start-up asked;
// added up, the station asks after every second keyup.
func TestSilentCarrierAddsUpShortKeyups(t *testing.T) {
	var s silentCarrier
	var asked []string
	for _, sp := range shortKeyupSpells {
		if sp.chunks*4800 >= probeAfterSilentBusy && sp.what != "start-up" {
			t.Fatalf("%s is %d chunks, long enough to ask on its own; this test is not the on-air case", sp.what, sp.chunks)
		}
		if _, ask := s.spellEnded(sp.chunks * 4800); ask {
			asked = append(asked, sp.what)
		}
	}
	want := "start-up, keyup 2, keyup 4, keyup 6"
	if got := strings.Join(asked, ", "); got != want {
		t.Errorf("asked after %q, want %q", got, want)
	}

	// Anything decoded in between means a compatible station is on the
	// channel: the count starts again rather than prompting a probe on the
	// back of a session that is working.
	s = silentCarrier{}
	for i := 0; i < 10; i++ {
		if _, ask := s.spellEnded(10 * 4800); ask {
			t.Fatalf("keyup %d asked, with a frame decoded after every one", i+1)
		}
		s.explained()
	}
}

// What the probe can read from that capture: the payload of a dataport frame
// dies on these two mic paths, so no receiver decodes one, but the dataport
// receiver reads the header of the fourth keyup's frame. That header, checked
// by its CRC, is what names the far station's profile.
func TestAForeignHeaderNamesTheProfile(t *testing.T) {
	const fixture = "../../debug/ofdm-foreign-dataport-short-keyups-20261007.wav"
	pcm, err := audio.ReadWAV(fixture)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", fixture, err)
	}
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r := New(DefaultConfig(), playbackDevice{}, &recordingKeyer{}, w, nil)
	// The buffer the probe is handed when the fourth keyup's spell ends, 34.6 s
	// into the capture.
	end := 346 * 4800
	name, headerOnly, ok := r.probeForeignProfiles(context.Background(), pcm[end-probeBufferMax:end])
	if !ok || name != "dataport" || !headerOnly {
		t.Errorf("probe of the fourth keyup read (%q, header only %v, %v), want the dataport header", name, headerOnly, ok)
	}
	// And the idle hiss before the first keyup is nobody's frame.
	if name, _, ok := r.probeForeignProfiles(context.Background(), pcm[3*48000:3*48000+probeBufferMax]); ok {
		t.Errorf("five seconds of open-squelch hiss were read as a %s frame", name)
	}
}

// A header read is new evidence for the probe, so it must not name a profile
// in recordings of our own: the on-air anyradio fixtures, every five-second
// window, probed as an anyradio station probes them.
func TestForeignHeadersDoNotAppearInOurOwnTraffic(t *testing.T) {
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r := New(DefaultConfig(), playbackDevice{}, &recordingKeyer{}, w, nil)
	for _, f := range []string{
		"carrier-sense-frames-at-hiss-level-20260928.wav",
		"ofdm-first-keyup-over-hiss-20260928.wav",
		"ofdm-first-keyup-over-hiss-2-20260928.wav",
		"ofdm-connack-after-first-keyup-20260926.wav",
		"ofdm-f4-after-failed-f3-20260925.wav",
	} {
		pcm, err := audio.ReadWAV("../../debug/" + f)
		if err != nil {
			t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", f, err)
		}
		for s := 0; s < len(pcm); s += probeBufferMax / 2 {
			if name, _, ok := r.probeForeignProfiles(context.Background(), pcm[s:min(s+probeBufferMax, len(pcm))]); ok {
				t.Errorf("%s at %.1f s: anyradio traffic named as %s", f, float64(s)/48000, name)
			}
		}
	}
}

// End to end, with keyups no receiver struggles with: three single dataport
// frames, each shorter than probeAfterSilentBusy, 2 s apart, heard by an
// anyradio station. Before the count was added up across spells, none of them
// prompted a probe and the station said nothing.
func TestShortForeignKeyupsAreNamed(t *testing.T) {
	sender, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.DataPort)
	if err != nil {
		t.Fatal(err)
	}
	var air []int16
	air = append(air, make([]int16, 4800)...)
	for i := 0; i < 3; i++ {
		pcm, err := sender.Modulate(bytes.Repeat([]byte{byte(i + 1)}, sender.MaxPayload()))
		if err != nil {
			t.Fatal(err)
		}
		if len(pcm) >= probeAfterSilentBusy {
			t.Fatalf("one frame is %d samples, long enough to ask on its own", len(pcm))
		}
		air = append(air, pcm...)
		air = append(air, make([]int16, 2*48000)...)
	}

	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	listener, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, playbackDevice{audio: air}, &recordingKeyer{}, listener, nil)
	r.SetLogger(log)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(buf.String(), "different profiles") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	_ = r.Close()

	out := buf.String()
	if !strings.Contains(out, "different profiles") || !strings.Contains(out, "dataport") {
		t.Fatalf("three short dataport keyups went unremarked by an anyradio receiver\nlog: %s", out)
	}
	if !strings.Contains(out, "read it:") {
		t.Errorf("these frames decode whole under dataport, so the warning should say the frames were read, not only a header\nlog: %s", out)
	}
}

// finiteDevice feeds a recording once and then ends, so the capture loop
// finishes and every count it keeps is final.
type finiteDevice struct{ audio []int16 }

func (d finiteDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		for off := 0; off+4800 <= len(d.audio); off += 4800 {
			select {
			case <-ctx.Done():
				return
			case ch <- d.audio[off : off+4800]:
			}
		}
	}()
	return ch, nil
}
func (finiteDevice) Play([]int16) error { return nil }
func (finiteDevice) Close() error       { return nil }
func (finiteDevice) String() string     { return "finite" }

// SilentSpells, on the capture where nothing else spoke: the six keyups, and
// neither the 2 s carrier sense reads as busy before it has measured anything
// nor any of the 0.1 s unmute clicks.
func TestSilentSpellsCountTheKeyupsNotTheClicks(t *testing.T) {
	const fixture = "../../debug/ofdm-foreign-dataport-short-keyups-20261007.wav"
	pcm, err := audio.ReadWAV(fixture)
	if err != nil {
		t.Skipf("%s: %v (the evidence files are gitignored; copy them from the private archive evidence/)", fixture, err)
	}
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	r := New(DefaultConfig(), finiteDevice{audio: pcm}, &recordingKeyer{}, w, nil)
	r.SetLogger(slog.New(slog.NewTextHandler(&syncBuffer{}, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The frames channel closes when the capture loop has finished the file.
	for range r.Frames() {
	}
	if spells := r.SilentSpells(); spells != 6 {
		t.Errorf("counted %d silent spells, want the 6 keyups", spells)
	}
}
