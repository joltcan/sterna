package bench

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/phy"
)

// stubModem is a waveform whose receiver hands back whatever the test says,
// taking as long over each attempt as the test says, so that what Measure
// makes of a decode can be seen without a decoder.
type stubModem struct {
	// answer builds the receiver's output from the payload that was sent.
	answer func(sent []byte) [][]byte
	// slow is how long each successive Process takes; the last entry repeats.
	slow []time.Duration
	sent []byte
	runs int
	// refuseAt is the Modulate call, counted from one, that fails; zero for
	// none.
	refuseAt, mods int
}

func (m *stubModem) Name() string                      { return "stub" }
func (m *stubModem) SampleRate() int                   { return 8000 }
func (m *stubModem) MaxPayload() int                   { return 256 }
func (m *stubModem) FrameDuration(n int) time.Duration { return time.Second }
func (m *stubModem) NewReceiver() phy.Receiver         { return m }
func (m *stubModem) Level() float64                    { return 0 }
func (m *stubModem) Reset()                            {}

// One second of audio whatever the payload, so a real-time factor is a
// second over the time Process took.
func (m *stubModem) Modulate(payload []byte) ([]int16, error) {
	if m.mods++; m.mods == m.refuseAt {
		return nil, errors.New("stub: refused")
	}
	m.sent = append([]byte(nil), payload...)
	return make([]int16, m.SampleRate()), nil
}

func (m *stubModem) Process([]int16) [][]byte {
	if len(m.slow) > 0 {
		time.Sleep(m.slow[min(m.runs, len(m.slow)-1)])
	}
	m.runs++
	return m.answer(m.sent)
}

// A frame that did not come back is reported as not decoded, and so is one
// that came back as something else. Every decode the suite measured
// succeeded, so nothing saw the flag go false; and it was judged by length
// alone, so a receiver returning the right number of wrong bytes, which is
// the one thing a decoder must never do, was timed and called decoded.
func TestMeasureReportsADecodeThatFailed(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  func(sent []byte) [][]byte
		decoded bool
	}{
		{"the frame that was sent", func(sent []byte) [][]byte { return [][]byte{sent} }, true},
		{"the frame, after another", func(sent []byte) [][]byte { return [][]byte{{1, 2, 3}, sent} }, true},
		{"nothing", func([]byte) [][]byte { return nil }, false},
		{"a frame of another length", func(sent []byte) [][]byte { return [][]byte{sent[:len(sent)-1]} }, false},
		{"a frame of the right length and the wrong bytes", func(sent []byte) [][]byte {
			wrong := append([]byte(nil), sent...)
			wrong[len(wrong)/2] ^= 0x40
			return [][]byte{wrong}
		}, false},
	} {
		results := Measure(&stubModem{answer: c.answer}, []int{64}, 2)
		if len(results) != 1 || results[0].Decoded != c.decoded {
			t.Errorf("the receiver returned %s: Measure reports %+v, want decoded=%v", c.name, results, c.decoded)
		}
	}
}

// A size counts as decoded only when every repeat of it decoded. The flag
// was the fastest repeat's alone, and a decode that fails usually fails
// fast: but the case that got through was the other one, a frame that came
// back on the quickest run and on no other, reported as decoded. The same
// audio goes in every time, so repeats that disagree are a fault in the
// receiver, not noise to take the best of. The slow runs are slow by a wide
// margin, so which repeat was the fastest does not depend on this machine.
func TestMeasureCallsASizeDecodedOnlyWhenEveryRepeatDecoded(t *testing.T) {
	for _, c := range []struct {
		name string
		good []bool // whether each repeat in turn returns the frame
		slow []time.Duration
	}{
		{"decoded on the fastest repeat only",
			[]bool{false, true, false}, []time.Duration{time.Second, 20 * time.Millisecond, time.Second}},
		{"failed on the fastest repeat only",
			[]bool{true, false, true}, []time.Duration{time.Second, 20 * time.Millisecond, time.Second}},
		{"failed on the last repeat, a slow one",
			[]bool{true, true, false}, []time.Duration{20 * time.Millisecond, time.Second, time.Second}},
	} {
		m := &stubModem{slow: c.slow}
		m.answer = func(sent []byte) [][]byte {
			// Process has counted this run already.
			if c.good[m.runs-1] {
				return [][]byte{sent}
			}
			return nil
		}
		results := Measure(m, []int{64}, 3)
		if len(results) != 1 || m.runs != 3 {
			t.Fatalf("%s: %d results from %d runs, want 1 from 3", c.name, len(results), m.runs)
		}
		if results[0].Decoded {
			t.Errorf("%s: Measure reports the size as decoded", c.name)
		}
		// The time is still the fastest repeat's, whichever that was.
		if got := results[0].Demodulate; got < 20*time.Millisecond || got >= time.Second {
			t.Errorf("%s: Measure kept a repeat that took %s; the fastest took 20 ms", c.name, got)
		}
	}
}

// Nor is a size decoded when the waveform refused to modulate it, on the
// first repeat or on a later one that follows a good decode: the repeats
// stop there, and what was not sent was not received.
func TestMeasureDoesNotCallARefusedFrameDecoded(t *testing.T) {
	for _, at := range []int{1, 2} {
		m := &stubModem{answer: func(sent []byte) [][]byte { return [][]byte{sent} }, refuseAt: at}
		results := Measure(m, []int{64}, 3)
		if len(results) != 1 || results[0].Decoded {
			t.Errorf("the waveform refused the frame on repeat %d: Measure reports %+v", at, results)
		}
	}
}

// Summarise does not call a waveform sustainable when a frame of it failed
// to decode, however fast the failure was. Result.Sustainable says so for
// one measurement and has a test; the capability record, which is what is
// cached and read at startup, was built from the real-time factor alone.
func TestSummariseDropsAWaveformThatDidNotDecode(t *testing.T) {
	c := Summarise([]Result{
		{Waveform: "deaf", PayloadBytes: 128, RealTimeFactor: 50, Decoded: false},
		{Waveform: "partly", PayloadBytes: 32, RealTimeFactor: 50, Decoded: true},
		{Waveform: "partly", PayloadBytes: 1024, RealTimeFactor: 40, Decoded: false},
		{Waveform: "sound", PayloadBytes: 128, RealTimeFactor: 40, Decoded: true},
	})
	if len(c.Sustainable) != 1 || c.Sustainable[0] != "sound" {
		t.Errorf("sustainable = %v, want only the waveform whose every frame decoded", c.Sustainable)
	}
}

// And the line bench prints for it says so. The capability record was put
// right and the reader was not: bench printed its verdict from the real-time
// factor alone, so a run whose every row ended DECODE FAILED closed with
// "154.9x real time in the worst case — sustainable". A waveform that is
// merely slow is still told what it needs.
func TestTheVerdictLineDoesNotCallAFailedDecodeSustainable(t *testing.T) {
	c := Summarise([]Result{
		{Waveform: "deaf", PayloadBytes: 128, RealTimeFactor: 154.9, Decoded: false},
		{Waveform: "partly", PayloadBytes: 32, RealTimeFactor: 50, Decoded: true},
		{Waveform: "partly", PayloadBytes: 1024, RealTimeFactor: 40, Decoded: false},
		{Waveform: "slow", PayloadBytes: 128, RealTimeFactor: 1.5, Decoded: true},
		{Waveform: "sound", PayloadBytes: 128, RealTimeFactor: 40, Decoded: true},
	})
	want := []string{
		"deaf: 154.9x real time in the worst case — NOT sustainable (a frame failed to decode)",
		"partly: 40.0x real time in the worst case — NOT sustainable (a frame failed to decode)",
		"slow: 1.5x real time in the worst case — NOT sustainable (needs 3x)",
		"sound: 40.0x real time in the worst case — sustainable",
	}
	if got := c.Report(); !slices.Equal(got, want) {
		t.Errorf("the report reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for name, sustains := range map[string]bool{"deaf": false, "partly": false, "slow": false, "sound": true, "never measured": false} {
		if c.Sustains(name) != sustains {
			t.Errorf("Sustains(%q) = %v", name, !sustains)
		}
	}
}

// The fastest repeat is the one kept: the machine's capacity, with whatever
// else was running at the time left out. A Pi that browns out mid-run is why
// there are repeats at all. The slow runs here are slow by a wide margin, so
// which was kept does not depend on how busy this machine is; and the fast
// one takes a time any clock can measure, because Measure reads a repeat
// timed at zero as none yet, and a coarse clock times an instant one at zero.
func TestMeasureKeepsTheFastestRepeat(t *testing.T) {
	m := &stubModem{
		answer: func(sent []byte) [][]byte { return [][]byte{sent} },
		slow:   []time.Duration{time.Second, 20 * time.Millisecond, time.Second},
	}
	results := Measure(m, []int{64}, 3)
	if len(results) != 1 || m.runs != 3 {
		t.Fatalf("%d results from %d runs, want 1 from 3", len(results), m.runs)
	}
	if got := results[0].Demodulate; got < 20*time.Millisecond || got >= time.Second {
		t.Errorf("Measure kept a repeat that took %s; the three took 1 s, 20 ms and 1 s", got)
	}
}

// The capability record comes back as it was saved, from under the user's
// own configuration directory, and a machine never measured has none: that
// is not an error, and it is what run's headroom warning reads at every
// start. The directory is pointed at a temporary one in each form the
// platforms take it, so the developer's own record is neither read nor
// replaced.
func TestTheCapabilityRecordIsReadBackAsSaved(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(v, home)
	}
	// Checked before anything is written: on a platform that finds its
	// configuration directory some other way, this would replace a real
	// record.
	if where, err := Path(); err != nil || !strings.HasPrefix(where, home) {
		t.Skipf("the configuration directory here does not follow the environment: %s, %v", where, err)
	}
	if c, ok := Load(); ok {
		t.Fatalf("a machine with no record loaded one: %+v", c)
	}
	saved := Summarise([]Result{
		{Waveform: "slow", PayloadBytes: 128, RealTimeFactor: 1.5, Decoded: true},
		{Waveform: "fast", PayloadBytes: 128, RealTimeFactor: 40, Decoded: true},
	})
	path, err := Save(saved)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := Load()
	if !ok {
		t.Fatalf("the record just saved to %s was not found", path)
	}
	if !got.MeasuredAt.Equal(saved.MeasuredAt) || got.Host != saved.Host || got.CPUs != saved.CPUs ||
		got.Waveforms["slow"] != 1.5 || got.Waveforms["fast"] != 40 ||
		len(got.Sustainable) != 1 || got.Sustainable[0] != "fast" {
		t.Errorf("saved %+v\nloaded %+v", saved, got)
	}
	// Half a file, as a power cut leaves it, is no record rather than a
	// wrong one.
	if err := os.WriteFile(path, []byte(`{"waveforms": {"fast": 4`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, ok := Load(); ok {
		t.Errorf("a truncated record was loaded: %+v", c)
	}
}
