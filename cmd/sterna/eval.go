package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/phy/ofdm"
)

// A ratchet, not a target.
//
// The waveform is expected to change and there is no fixed performance figure
// to hit, so the rule that can be enforced is the weaker and more useful one:
// nothing may get worse without somebody saying out loud that it should.
//
// This exists because of how a day of tuning actually went. Changes were made
// on one measurement each, against a path whose run-to-run spread turned out
// to cover the entire range of results, and several conclusions had to be
// retracted the same evening. Every one of those mistakes is impossible here:
// the channel is deterministic given a seed, every point is run across several
// seeds, and the comparison is against a recorded baseline rather than against
// a memory of what yesterday looked like.
//
// Deliberately offline. No sound card, no radio, no transmitter — this is the
// measurement an autonomous run may take, and the on-air ones are the
// maintainer's.
func cmdEval(args []string) error {
	fs := newFlagSet("eval")
	accept := fs.Bool("accept", false, "record the current results as the baseline")
	check := fs.Bool("check", false, "compare against the baseline and fail on a regression")
	note := fs.String("note", "", "what was being tried, recorded alongside the results")
	dir := fs.String("dir", "eval", "where baselines and results live: baselines.json for the default "+
		"profile, baselines-PROFILE.json for any other")
	seeds := fs.Int("seeds", 5, "runs per point; the median is compared, so seed noise does not trip the ratchet")
	profile := fs.String("profile", defaultOFDMProfile.Name(), "carrier profile to measure")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	prof, ok := ofdm.ProfileByName(*profile)
	if !ok {
		return fmt.Errorf("unknown profile %q (have: %v)", *profile, ofdm.ProfileNames())
	}
	run, err := evalRun(prof, *seeds, *note)
	if err != nil {
		return err
	}
	run.print(os.Stdout)

	if err := os.MkdirAll(filepath.Join(*dir, "results"), 0o755); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	if err := writeJSON(filepath.Join(*dir, "results", stamp+".json"), run); err != nil {
		return err
	}

	base := evalBaselinePath(*dir, prof.Name())
	if *accept {
		if err := writeJSON(base, run); err != nil {
			return err
		}
		fmt.Printf("\nbaseline recorded: %s\n", base)
		return nil
	}
	if *check {
		return run.checkAgainst(base)
	}
	fmt.Printf("\nnothing compared. -check judges against %s, -accept records a new one.\n", base)
	return nil
}

// evalBaselinePath is the baseline a profile is held to: one file per
// profile, because a grid measured over one set of carriers says nothing
// about another, which is why checkAgainst refuses to compare them.
//
// With one file for everything, only the default profile could be held at
// all: dataport's table was measured and had nothing to be compared with.
// The default profile keeps the unsuffixed name, the one every checkout and
// the documents already have. If the default profile ever changes, that file
// then holds another profile's grid and -check refuses it by name rather
// than comparing the wrong numbers.
func evalBaselinePath(dir, profile string) string {
	if profile == defaultOFDMProfile.Name() {
		return filepath.Join(dir, "baselines.json")
	}
	return filepath.Join(dir, "baselines-"+profile+".json")
}

// evalKey names a grid point, for matching a run against a baseline.
func evalKey(p evalPoint) string { return fmt.Sprintf("%s@%.0f", p.Mode, p.SNR) }

// evalPoint is one mode at one signal-to-noise ratio.
type evalPoint struct {
	Mode string  `json:"mode"`
	SNR  float64 `json:"snr_db"`
	// Delivered is the fraction of frames that arrived byte-exact, median
	// across seeds. Median rather than mean because a single seed that fails
	// to acquire at all would otherwise drag a healthy point down and read as
	// a regression.
	Delivered float64 `json:"delivered"`
}

// evalResult is one run of the whole sweep.
type evalResult struct {
	When    string      `json:"when"`
	Profile string      `json:"profile"`
	Seeds   int         `json:"seeds"`
	Note    string      `json:"note,omitempty"`
	Points  []evalPoint `json:"points"`
}

// evalModes and evalSNRs are the grid. Kept small enough to run in seconds,
// because a check that is slow is a check that gets skipped.
var (
	evalModes = []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4", "QAM64-3/4"}
	// No zero in this list, and that is not an oversight. channel.Config
	// documents SNRdB: 0 as "no noise is added" — the zero value cannot be
	// told from an unset field — so a 0 dB point silently measures a perfect
	// channel. The first run of this harness put 1.00 between two 0.00s and
	// that is what it was.
	evalSNRs = []float64{-6, -3, 3, 6, 9, 12, 15, 18}
)

// evalTolerance is how far a point may fall before it counts as a regression.
//
// Not chosen: measured. Running the same grid repeatedly with the same seeds
// is exactly reproducible, so the only spread is across seeds, and the median
// of five absorbs it. This allows one frame in twenty to move — enough that a
// boundary point flipping does not fail the build, small enough that a real
// loss of half a dB cannot hide under it.
const evalTolerance = 0.05

// One caveat to read the grid with: the payload is the same size at every
// mode, so a lower mode makes a *longer* frame, and a longer frame accumulates
// more of the 120 ppm clock error. That is why BPSK-1/2 needs more signal here
// than QAM16-3/4 does, which is backwards for the most robust modulation on
// the ladder and is an artefact of this grid rather than of the waveform.
//
// Left alone deliberately. The job here is to notice when a number moves, and
// for that it only has to be repeatable; holding frame duration constant
// instead would make the columns comparable to each other but would change
// what each one measures. Worth doing when the grid is used to compare modes
// rather than to compare commits.
func evalRun(prof *ofdm.Profile, seeds int, note string) (*evalResult, error) {
	const framesPerSeed = 4
	out := &evalResult{
		When:    time.Now().UTC().Format(time.RFC3339),
		Profile: prof.Name(),
		Seeds:   seeds,
		Note:    note,
	}
	for _, mode := range evalModes {
		w, err := ofdm.NewWaveformProfile(mode, prof)
		if err != nil {
			return nil, err
		}
		for _, snr := range evalSNRs {
			rates := make([]float64, 0, seeds)
			for s := 1; s <= seeds; s++ {
				ok := 0
				for f := 0; f < framesPerSeed; f++ {
					seed := int64(s*1000 + f)
					sent := evalPayload(64, seed)
					pcm, err := w.Modulate(sent)
					if err != nil {
						return nil, err
					}
					cfg := channel.Config{SNRdB: snr, ClockPPM: 120, EVMFloorDB: 28, Seed: seed}
					dirty := channel.New(cfg, 48000).Apply(evalPad(pcm))
					rx := w.NewRx()
					for off := 0; off < len(dirty); off += 4800 {
						end := min(off+4800, len(dirty))
						for _, got := range rx.Process(dirty[off:end]) {
							if bytes.Equal(got, sent) {
								ok++
							}
						}
					}
				}
				rates = append(rates, float64(ok)/float64(framesPerSeed))
			}
			sort.Float64s(rates)
			out.Points = append(out.Points, evalPoint{
				Mode: mode, SNR: snr, Delivered: rates[len(rates)/2],
			})
		}
	}
	return out, nil
}

// print shows the grid as a table, because the JSON is for the ratchet and
// this is for whoever is watching it run.
func (r *evalResult) print(w *os.File) {
	fmt.Fprintf(w, "profile %s, %d seeds, %d frames per point\n\n", r.Profile, r.Seeds, 4)
	fmt.Fprintf(w, "%-11s", "mode")
	for _, s := range evalSNRs {
		fmt.Fprintf(w, "%6.0f", s)
	}
	fmt.Fprintf(w, "   dB SNR\n")
	for _, mode := range evalModes {
		fmt.Fprintf(w, "%-11s", mode)
		for _, s := range evalSNRs {
			for _, p := range r.Points {
				if p.Mode == mode && p.SNR == s {
					fmt.Fprintf(w, "%6.2f", p.Delivered)
				}
			}
		}
		fmt.Fprintln(w)
	}
}

// checkAgainst is the ratchet. Any point that has fallen by more than the
// tolerance fails, and the exit status is what the hook reads.
func (r *evalResult) checkAgainst(path string) error {
	var base evalResult
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("no baseline at %s: run 'sterna eval -profile %s -accept' once to "+
			"record what the code does today (%w)", path, r.Profile, err)
	}
	if err := json.Unmarshal(b, &base); err != nil {
		return err
	}
	if base.Profile != r.Profile {
		return fmt.Errorf("baseline is for profile %s and this run is %s; they are not "+
			"comparable", base.Profile, r.Profile)
	}

	was := map[string]float64{}
	for _, p := range base.Points {
		was[evalKey(p)] = p.Delivered
	}
	var lost []string
	var gained int
	for _, p := range r.Points {
		before, known := was[evalKey(p)]
		if !known {
			continue
		}
		switch {
		case p.Delivered < before-evalTolerance:
			lost = append(lost, fmt.Sprintf("  %-11s %3.0f dB: %.2f -> %.2f",
				p.Mode, p.SNR, before, p.Delivered))
		case p.Delivered > before+evalTolerance:
			gained++
		}
	}
	if gained > 0 {
		fmt.Printf("\n%d points improved. 'sterna eval -profile %s -accept' to ratchet them in.\n",
			gained, r.Profile)
	}
	if len(lost) > 0 {
		return fmt.Errorf("%d points regressed against %s:\n%s\n\nIf this is a deliberate "+
			"trade, say so in the commit body and re-accept. Do not widen the tolerance",
			len(lost), path, joinLines(lost))
	}
	fmt.Printf("\nno regression against %s\n", path)
	return nil
}

func joinLines(s []string) string {
	out := ""
	for i, l := range s {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644) //nolint:gosec // a baseline is committed and read by everyone
}

// evalPayload and evalPad mirror what the offline waveform tests do: a
// repeatable payload, and enough silence after the burst for the receiver to
// see past the end of it. A recording that stops at the last symbol yields
// nothing, even to a receiver of exactly the right profile.
func evalPayload(n int, seed int64) []byte {
	b := make([]byte, n)
	x := uint32(seed*2654435761 + 1)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

func evalPad(pcm []int16) []int16 {
	out := make([]int16, 0, len(pcm)+9600)
	out = append(out, make([]int16, 2400)...)
	out = append(out, pcm...)
	return append(out, make([]int16, 7200)...)
}
