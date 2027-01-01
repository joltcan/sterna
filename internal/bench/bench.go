// Package bench measures what a waveform costs on the machine it runs on.
//
// It exists because "fast enough for a Raspberry Pi" is an assumption until
// someone measures it, and because the protocol's receive-capability field needs
// a number rather than a guess. A station that cannot demodulate a mode in real
// time must not advertise it — otherwise it accepts traffic it will drop, which
// looks to the far end like a bad channel rather than a slow computer.
//
// The figure that matters is the real-time factor: how much faster than the
// audio's own duration the work completes. A factor of 1 means the CPU is
// exactly keeping up and any hiccup loses data; comfortable operation wants
// several times that, because a modem shares its machine with a client, a rig
// control daemon, and whatever else the operator is running.
package bench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"time"

	"github.com/joltcan/sterna/phy"
)

// MinRealTimeFactor is the demodulation headroom below which a mode is treated
// as unusable on this hardware. Three times real time leaves room for the rest
// of the system and for the sample-by-sample cost of hunting for a frame that
// may not be there — the receiver runs continuously, not just when a frame
// happens to arrive.
const MinRealTimeFactor = 3.0

// Result is one measurement.
type Result struct {
	Waveform     string        `json:"waveform"`
	PayloadBytes int           `json:"payload_bytes"`
	Airtime      time.Duration `json:"airtime_ns"`
	Modulate     time.Duration `json:"modulate_ns"`
	Demodulate   time.Duration `json:"demodulate_ns"`
	// RealTimeFactor is Airtime divided by Demodulate: how many times faster
	// than real time the receiver decoded this frame.
	RealTimeFactor float64 `json:"real_time_factor"`
	// Decoded records whether the frame actually came back. A measurement of a
	// failed decode is meaningless, so this must be checked before trusting the
	// numbers.
	Decoded bool `json:"decoded"`
}

// Sustainable reports whether this measurement leaves enough headroom.
func (r Result) Sustainable() bool {
	return r.Decoded && r.RealTimeFactor >= MinRealTimeFactor
}

// Capability is the cached conclusion for this machine.
type Capability struct {
	MeasuredAt time.Time `json:"measured_at"`
	Host       string    `json:"host"`
	GOARCH     string    `json:"goarch"`
	GOOS       string    `json:"goos"`
	CPUs       int       `json:"cpus"`
	// Waveforms maps a waveform name to its worst measured real-time factor,
	// which is the one that governs whether it can be sustained.
	Waveforms map[string]float64 `json:"waveforms"`
	// Sustainable lists the waveforms this machine can receive with headroom.
	Sustainable []string `json:"sustainable"`
}

// Measure benchmarks one waveform across a range of payload sizes.
//
// Each size is run repeatedly and the fastest run is kept. The fastest is the
// honest figure for a capability bound: it is the machine's actual capacity,
// with scheduler noise and competing work excluded. The operator's headroom
// margin, not an averaged-in accident, is what covers real-world contention.
//
// Whether the size decoded is not taken from the fastest run but from all of
// them: the same audio goes in each time, so repeats that disagree are a
// receiver that is not deterministic, and one that came back once and fast
// has not shown it can be received.
func Measure(m phy.Modem, payloadSizes []int, repeats int) []Result {
	if repeats < 1 {
		repeats = 3
	}
	var out []Result
	for _, n := range payloadSizes {
		if n > m.MaxPayload() {
			continue
		}
		payload := make([]byte, n)
		for i := range payload {
			// Pseudorandom rather than zeros: a run of identical bytes is
			// unrepresentatively cheap for some decoders and unrepresentatively
			// easy to synchronise on.
			payload[i] = byte(i*167 + 13)
		}

		best := Result{Waveform: m.Name(), PayloadBytes: n, Airtime: m.FrameDuration(n)}
		everyDecoded := true
		for attempt := 0; attempt < repeats; attempt++ {
			t0 := time.Now()
			samples, err := m.Modulate(payload)
			modDur := time.Since(t0)
			if err != nil {
				everyDecoded = false
				break
			}

			// Hand the receiver a burst *and the quiet around it*. The quiet
			// after is needed because a receiver that works on a stream cannot
			// decode a run of audio reaching the end of what has arrived — it
			// cannot know whether the transmission has ended or is merely
			// still coming — so measuring against the bare burst reports
			// DECODE FAILED for a waveform that is working, and reports it in
			// microseconds, which then looks like an implausibly good
			// real-time factor rather than an error.
			//
			// The quiet *before* is needed because the receiver's first noise
			// floor estimate is a percentile of its first buffer, and a buffer
			// that is nearly all burst puts that estimate inside the signal —
			// which gated off frames above 4.7 s of airtime and read as a
			// frame-size limit in the waveform. A real channel always has a
			// leading quiet (the squelch settle guarantees it); the harness
			// has to grant the same, sized to the burst so the percentile
			// lands in the quiet whatever the frame length is.
			lead := len(samples) / 10
			if least := m.SampleRate() / 2; lead < least {
				lead = least
			}
			padded := make([]int16, lead+len(samples)+m.SampleRate()/4)
			copy(padded[lead:], samples)

			rx := m.NewReceiver()
			t1 := time.Now()
			frames := rx.Process(padded)
			demodDur := time.Since(t1)

			// The frame that was sent, byte for byte. This compared lengths
			// only, so a receiver that returned the right number of wrong
			// bytes was timed and called decoded.
			decoded := false
			for _, f := range frames {
				if bytes.Equal(f, payload) {
					decoded = true
					break
				}
			}
			// True audio duration from the sample count, not the waveform's own
			// estimate: the estimate is what we would be checking against.
			airtime := time.Duration(float64(len(samples)) / float64(m.SampleRate()) * float64(time.Second))
			everyDecoded = everyDecoded && decoded
			if best.Demodulate == 0 || demodDur < best.Demodulate {
				best.Modulate, best.Demodulate = modDur, demodDur
				best.Airtime = airtime
			}
		}
		best.Decoded = everyDecoded
		if best.Demodulate > 0 {
			best.RealTimeFactor = float64(best.Airtime) / float64(best.Demodulate)
		}
		out = append(out, best)
	}
	return out
}

// Summarise turns measurements into a cacheable capability record.
func Summarise(results []Result) Capability {
	host, _ := os.Hostname()
	c := Capability{
		MeasuredAt: time.Now(),
		Host:       host,
		GOARCH:     runtime.GOARCH,
		GOOS:       runtime.GOOS,
		CPUs:       runtime.NumCPU(),
		Waveforms:  map[string]float64{},
	}
	// A waveform any of whose frames failed to decode. Its real-time factor
	// is the time a failure took, which is usually very little: judged on
	// the figure alone, as it was, the waveform this machine cannot receive
	// at all was the one listed as sustainable with the most headroom.
	failed := map[string]bool{}
	for _, r := range results {
		// The worst case governs: a waveform is only sustainable if its largest
		// frames decode in time, not just its smallest.
		if cur, seen := c.Waveforms[r.Waveform]; !seen || r.RealTimeFactor < cur {
			c.Waveforms[r.Waveform] = r.RealTimeFactor
		}
		if !r.Decoded {
			failed[r.Waveform] = true
		}
	}
	for name, rtf := range c.Waveforms {
		if rtf >= MinRealTimeFactor && !failed[name] {
			c.Sustainable = append(c.Sustainable, name)
		}
	}
	sort.Strings(c.Sustainable)
	return c
}

// Sustains reports whether the record shows this machine receiving the named
// waveform with headroom. This, and not the real-time factor in Waveforms, is
// what to judge a waveform on: a decode that fails usually fails fast, so
// the factor of a waveform this machine cannot receive at all is a large one.
func (c Capability) Sustains(name string) bool {
	return slices.Contains(c.Sustainable, name)
}

// Verdict is what the record says of one measured waveform, in the words
// bench prints.
func (c Capability) Verdict(name string) string {
	switch {
	case c.Sustains(name):
		return "sustainable"
	case c.Waveforms[name] < MinRealTimeFactor:
		return fmt.Sprintf("NOT sustainable (needs %.0fx)", MinRealTimeFactor)
	default:
		return "NOT sustainable (a frame failed to decode)"
	}
}

// Report is the record's conclusion, a line for each waveform measured.
// Sorted: with every OFDM mode measured this is nine lines, and a map's
// random order makes two runs on the same machine impossible to diff.
func (c Capability) Report() []string {
	names := make([]string, 0, len(c.Waveforms))
	for name := range c.Waveforms {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("%s: %.1fx real time in the worst case — %s",
			name, c.Waveforms[name], c.Verdict(name)))
	}
	return lines
}

// Path returns where the capability record is cached.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sterna", "capability.json"), nil
}

// Save writes the capability record to the cache.
func Save(c Capability) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	blob, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(blob, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// Load reads a previously measured capability record. A missing file is not an
// error — it simply means this machine has not been benchmarked yet.
func Load() (Capability, bool) {
	path, err := Path()
	if err != nil {
		return Capability{}, false
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return Capability{}, false
	}
	var c Capability
	if err := json.Unmarshal(blob, &c); err != nil {
		return Capability{}, false
	}
	return c, true
}

// rowFormat is shared by Describe and Header so the two cannot drift apart.
// The waveform column is wide enough for the longest waveform name
// ("sterna-ofdm-dataport-wide/QAM256-3/4", 36 characters); it used to be ten,
// which was fine when only fsk1200 was ever measured and pushed every OFDM row
// out of line, then twenty-two, which was fine until the OFDM waveform gained
// a second carrier profile and had to name it, and then twenty-seven, for
// that profile's old name, "wide". TestTheWaveformColumnHoldsEveryWaveformName
// asks every profile and mode for its name, so the next one cannot be missed.
const rowFormat = "%-36s %6s %8s %9s %11s %12s  %s"

// Describe renders a measurement as an aligned table row.
func Describe(r Result) string {
	status := "ok"
	switch {
	case !r.Decoded:
		status = "DECODE FAILED"
	case !r.Sustainable():
		status = "TOO SLOW"
	}
	return fmt.Sprintf(rowFormat,
		r.Waveform,
		fmt.Sprintf("%dB", r.PayloadBytes),
		r.Airtime.Round(time.Millisecond),
		r.Modulate.Round(100*time.Microsecond),
		r.Demodulate.Round(100*time.Microsecond),
		fmt.Sprintf("%.1fx", r.RealTimeFactor),
		status)
}

// Header matches Describe's columns, because it is built from the same format.
var Header = fmt.Sprintf(rowFormat,
	"waveform", "payload", "airtime", "modulate", "demodulate", "real-time", "status")
