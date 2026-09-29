package radio

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/ofdm"
)

// syncBuffer is a log sink a test may read while the radio is still writing to
// it. The capture goroutine logs from its own goroutine, so polling a bare
// bytes.Buffer for a line to appear is a data race — found by -race, and it is
// the harness rather than the modem.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// playbackDevice feeds a fixed recording and then silence, so a capture loop
// sees one busy period with a definite end.
type playbackDevice struct{ audio []int16 }

func (d playbackDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	ch := make(chan []int16)
	go func() {
		defer close(ch)
		send := func(b []int16) bool {
			select {
			case <-ctx.Done():
				return false
			case ch <- b:
				return true
			}
		}
		for off := 0; off < len(d.audio); off += 4800 {
			end := off + 4800
			if end > len(d.audio) {
				end = len(d.audio)
			}
			if !send(d.audio[off:end]) {
				return
			}
		}
		for {
			if !send(make([]int16, 4800)) {
				return
			}
		}
	}()
	return ch, nil
}
func (playbackDevice) Play([]int16) error { return nil }
func (playbackDevice) Close() error       { return nil }
func (playbackDevice) String() string     { return "playback" }

// A station on the wrong profile hears carrier and decodes nothing, and until
// now was told nothing — the profile is not negotiated, and a foreign frame's
// header cannot even be reached, so no bit the sender might set would help.
// What can be done is asking whether some *other* profile's receiver can read
// what this one could not.
func TestAProfileMismatchIsNamedRatherThanSilent(t *testing.T) {
	// Two frames on the dataport profile, so the busy period comfortably
	// exceeds the length at which the question becomes worth asking.
	sender, err := ofdm.NewWaveformProfile("QPSK-1/2", ofdm.DataPort)
	if err != nil {
		t.Fatal(err)
	}
	var air []int16
	air = append(air, make([]int16, 4800)...)
	for i := 0; i < 2; i++ {
		pcm, err := sender.Modulate(bytes.Repeat([]byte{byte(i + 1)}, sender.MaxPayload()))
		if err != nil {
			t.Fatal(err)
		}
		air = append(air, pcm...)
	}
	if len(air) < probeAfterSilentBusy {
		t.Fatalf("test signal is %d samples, under the %d the probe needs",
			len(air), probeAfterSilentBusy)
	}

	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// ...heard by a station on the default profile, which cannot read it.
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
	if !strings.Contains(out, "different profiles") {
		t.Fatalf("a dataport station went unremarked by an anyradio receiver; "+
			"a mismatch is a dead link and the operator gets no other clue\nlog: %s", out)
	}
	if !strings.Contains(out, "dataport") {
		t.Errorf("the warning does not name the profile actually heard, which is "+
			"the whole point of probing rather than guessing\nlog: %s", out)
	}
}

// handDevice delivers exactly the chunks a test hands it, through an
// unbuffered channel: a send completes only when the capture loop takes the
// chunk, so a loop held up by anything else shows as a send that cannot
// complete.
type handDevice struct{ ch chan []int16 }

func (d *handDevice) Capture(context.Context) (<-chan []int16, error) { return d.ch, nil }
func (*handDevice) Play([]int16) error                                { return nil }
func (*handDevice) Close() error                                      { return nil }
func (*handDevice) String() string                                    { return "hand" }

// probeModem is levelModem with a foreign-profile probe the test holds: each
// probe says when it has started, waits to be told whether it read anything,
// then reads the rest of its spell and reports the loudest sample in it.
type probeModem struct {
	levelModem
	built   atomic.Int32
	started chan struct{}
	verdict chan bool
	seen    chan int16
	done    chan struct{}
}

func (m *probeModem) ForeignProfileProbes() map[string]phy.Receiver {
	m.built.Add(1)
	return map[string]phy.Receiver{"elsewhere": &heldProbe{m: m}}
}

type heldProbe struct {
	m          *probeModem
	began, fed bool
	read       bool
	loud       int16
}

func (p *heldProbe) Process(chunk []int16) [][]byte {
	if !p.began {
		// Held on its first chunk, before it has read the rest of the spell:
		// anything the capture loop does meanwhile to the audio it was handed
		// is then visible in what it reports.
		p.began = true
		select {
		case p.m.started <- struct{}{}:
		case <-p.m.done:
			return nil
		}
		select {
		case p.read = <-p.m.verdict:
		case <-p.m.done:
		}
	}
	flush := true
	for _, s := range chunk {
		p.loud = max(p.loud, s)
		flush = flush && s == 0
	}
	if !flush || p.fed {
		return nil
	}
	p.fed = true
	select {
	case p.m.seen <- p.loud:
	case <-p.m.done:
	}
	if p.read {
		return [][]byte{{1}}
	}
	return nil
}
func (*heldProbe) Level() float64 { return 0 }
func (*heldProbe) Reset()         {}

// A spell is 2 s of one steady level, loud enough to hold the channel busy and
// long enough to be worth probing; each spell's level names it.
const quietSample = 33 // ~ -60 dBFS

func spellSample(n int) int16 { return int16(16000 + n) }

type probeHarness struct {
	t     *testing.T
	m     *probeModem
	dev   *handDevice
	edges chan bool
	log   *syncBuffer
}

func startProbeHarness(t *testing.T) *probeHarness {
	t.Helper()
	h := &probeHarness{
		t: t,
		m: &probeModem{levelModem: levelModem{rx: &levelRx{}},
			started: make(chan struct{}), verdict: make(chan bool),
			seen: make(chan int16), done: make(chan struct{})},
		dev:   &handDevice{ch: make(chan []int16)},
		edges: make(chan bool, 64),
		log:   &syncBuffer{},
	}
	cfg := DefaultConfig()
	cfg.BusyThreshold = 0.01
	r := New(cfg, h.dev, &recordingKeyer{}, h.m, nil)
	r.SetLogger(slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	r.SetBusyHandler(func(b bool) { h.edges <- b })
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		close(h.m.done)
		close(h.dev.ch)
		_ = r.Close()
	})
	// A floor to measure against, for a squelch that learns one rather than
	// keeping the configured threshold.
	h.feed(quietSample, 40)
	return h
}

func (h *probeHarness) feed(sample int16, chunks int) {
	h.t.Helper()
	for i := 0; i < chunks; i++ {
		c := make([]int16, 4800)
		for j := range c {
			c[j] = sample
		}
		select {
		case h.dev.ch <- c:
		case <-time.After(5 * time.Second):
			h.t.Fatalf("the capture loop stopped taking audio for 5 s, chunk %d of %d; "+
				"a real capture would have overrun after ~1.7 s", i+1, chunks)
		}
	}
}

// spell is one unexplained busy period and the quiet after it. Two quiet
// chunks: the first is the clear edge, and the loop takes the second only
// once it has finished with the first.
func (h *probeHarness) spell(n int) {
	h.t.Helper()
	h.feed(spellSample(n), 20)
	h.feed(quietSample, 2)
}

func (h *probeHarness) wantEdges(what string, want ...bool) {
	h.t.Helper()
	for _, w := range want {
		select {
		case got := <-h.edges:
			if got != w {
				h.t.Fatalf("%s: busy edge %v, want %v", what, got, w)
			}
		case <-time.After(5 * time.Second):
			h.t.Fatalf("%s: no busy=%v edge within 5 s", what, w)
		}
	}
}

func (h *probeHarness) probeStarts(what string) {
	h.t.Helper()
	select {
	case <-h.m.started:
	case <-time.After(5 * time.Second):
		h.t.Fatalf("%s: no probe started within 5 s", what)
	}
}

func (h *probeHarness) probeSaw(what string, n int) {
	h.t.Helper()
	select {
	case got := <-h.m.seen:
		if got != spellSample(n) {
			h.t.Fatalf("%s: the probe read a spell of level %d, want spell %d (%d)",
				what, got, n, spellSample(n))
		}
	case <-time.After(5 * time.Second):
		h.t.Fatalf("%s: the probe never finished reading", what)
	}
}

// The probe costs up to 1.4 s of CPU on an M4 Pro (replayed over the 5 s
// windows of 42 open-squelch captures, dearest on plain hiss), and it ran in
// the capture loop. Fed real audio at the live pace into a buffer the size of
// ALSA's, one probe backed it up 1.5 s of the ~1.7 s it holds before
// overrunning, and overflowed it on an i5-6360U — and meanwhile carrier sense
// read old audio at the moment the channel had just gone clear: the host was
// told "clear" only after the probe, and a station keying up during it went
// unseen. None of that may wait on the probe.
func TestTheCaptureLoopRunsWhileTheProbeWorks(t *testing.T) {
	h := startProbeHarness(t)
	h.spell(1)
	h.probeStarts("after an unexplained busy spell")
	// The probe is holding. Carrier sense has to have gone on without it.
	h.wantEdges("while the probe works", true, false)
	// Three seconds more audio, over any backend's slack...
	h.feed(quietSample, 30)
	// ...and a station keys up: it must read busy now, not after the probe.
	h.feed(spellSample(2), 3)
	h.wantEdges("a keyup while the probe works", true)
	h.m.verdict <- false
	// What the probe read is the spell it was handed, whatever the capture
	// loop did to its own buffer meanwhile.
	h.probeSaw("after the capture loop moved on", 1)
}

// Moving the probe off the capture loop does not make it free, so it rests
// between spells in proportion to its own cost — and still names a station on
// the wrong profile, which goes on calling: the spell probed after a rest is
// the newest one, and the first find is the last probe of the session.
func TestTheProbeRestsAndTakesTheNewestSpell(t *testing.T) {
	h := startProbeHarness(t)
	h.spell(1)
	h.probeStarts("the first spell")
	began := time.Now()
	// Two more spells while it works. Only the newest may wait.
	h.spell(2)
	h.spell(3)
	// Hold it long enough that its cost, and so its rest, is measurable.
	time.Sleep(100 * time.Millisecond)
	held := time.Since(began)
	h.m.verdict <- false
	h.probeSaw("the first probe", 1)

	h.probeStarts("the spell waiting after the rest")
	// took >= held, and the rest is probeRest times took.
	if gap := time.Since(began); gap < (probeRest+1)*held {
		t.Errorf("the next probe began %v after the first, which took at least %v; "+
			"it must rest %dx its own cost, so not before %v",
			gap.Round(time.Millisecond), held.Round(time.Millisecond), probeRest,
			((probeRest + 1) * held).Round(time.Millisecond))
	}
	h.m.verdict <- true
	h.probeSaw("the spell probed after the rest", 3)

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.log.String(), "different profiles") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	out := h.log.String()
	if !strings.Contains(out, "heard_profile=elsewhere") || !strings.Contains(out, "seconds=2") {
		t.Fatalf("a probe that read the spell must name the profile and the spell's "+
			"length\nlog: %s", out)
	}

	// Named once; the question is not asked again this session.
	h.spell(4)
	select {
	case <-h.m.started:
		t.Errorf("probed again after naming the profile")
		h.m.verdict <- false
	case <-time.After(300 * time.Millisecond):
	}
	if n := strings.Count(h.log.String(), "different profiles"); n != 1 {
		t.Errorf("warned %d times, want once\nlog: %s", n, h.log.String())
	}
	if n := h.m.built.Load(); n != 2 {
		t.Errorf("%d probes built, want 2: spell 2 should have been replaced by 3, "+
			"and nothing probed after the find", n)
	}
}
