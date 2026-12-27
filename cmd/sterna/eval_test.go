package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joltcan/sterna/phy/ofdm"
)

// Each profile has a baseline of its own. There was one file, it held the
// default profile's grid, and -check refused any other profile as "not
// comparable": dataport could be measured and never held to anything.
func TestEachProfileHasItsOwnBaselineFile(t *testing.T) {
	seen := map[string]string{}
	for _, name := range ofdm.ProfileNames() {
		p := evalBaselinePath("eval", name)
		if other, dup := seen[p]; dup {
			t.Errorf("%s and %s share the baseline file %s", name, other, p)
		}
		seen[p] = name
	}
	// The default profile keeps the file every checkout, and TESTING.md,
	// already has.
	if got, want := evalBaselinePath("eval", defaultOFDMProfile.Name()), filepath.Join("eval", "baselines.json"); got != want {
		t.Errorf("the default profile's baseline is %s, want %s", got, want)
	}
	if got, want := evalBaselinePath("eval", "dataport"), filepath.Join("eval", "baselines-dataport.json"); got != want {
		t.Errorf("dataport's baseline is %s, want %s", got, want)
	}
}

// A baseline recorded for one profile is what a run of that profile is
// checked against, and recording one does not replace another's.
func TestAcceptingOneProfileLeavesAnothersBaselineAlone(t *testing.T) {
	dir := t.TempDir()
	point := func(d float64) []evalPoint { return []evalPoint{{Mode: "BPSK-1/2", SNR: 12, Delivered: d}} }
	def := &evalResult{Profile: defaultOFDMProfile.Name(), Points: point(1)}
	dp := &evalResult{Profile: "dataport", Points: point(0.5)}
	for _, r := range []*evalResult{def, dp} {
		if err := writeJSON(evalBaselinePath(dir, r.Profile), r); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []*evalResult{def, dp} {
		if err := r.checkAgainst(evalBaselinePath(dir, r.Profile)); err != nil {
			t.Errorf("%s against its own baseline: %v", r.Profile, err)
		}
	}
	// The ratchet still bites per profile: dataport falling is a regression
	// whatever the default profile's file says.
	worse := &evalResult{Profile: "dataport", Points: point(0)}
	if err := worse.checkAgainst(evalBaselinePath(dir, "dataport")); err == nil ||
		!strings.Contains(err.Error(), "regressed") {
		t.Errorf("a dataport point that fell from 0.50 to 0.00 passed: %v", err)
	}
	// And a file that holds another profile's grid is still refused, so a
	// copied or renamed baseline cannot stand in.
	if err := dp.checkAgainst(evalBaselinePath(dir, defaultOFDMProfile.Name())); err == nil ||
		!strings.Contains(err.Error(), "not comparable") {
		t.Errorf("dataport was checked against the default profile's baseline: %v", err)
	}
}

// The committed baselines are the ratchet, so each must be what its name
// says: the profile its file is chosen for, and the whole grid. A baseline
// with a point missing lets that point fall unnoticed, because checkAgainst
// skips what the baseline does not know.
func TestCommittedBaselinesCoverTheGridForTheirProfile(t *testing.T) {
	dir := filepath.Join("..", "..", "eval")
	found := 0
	for _, name := range ofdm.ProfileNames() {
		path := evalBaselinePath(dir, name)
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		found++
		var base evalResult
		if err := json.Unmarshal(b, &base); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if base.Profile != name {
			t.Errorf("%s holds profile %q", path, base.Profile)
		}
		have := map[string]bool{}
		for _, p := range base.Points {
			have[evalKey(p)] = true
		}
		for _, mode := range evalModes {
			for _, snr := range evalSNRs {
				if k := evalKey(evalPoint{Mode: mode, SNR: snr}); !have[k] {
					t.Errorf("%s has no point %s", path, k)
				}
			}
		}
	}
	// The two profiles with a table in the readiness document are the two
	// that must be held.
	for _, name := range []string{defaultOFDMProfile.Name(), "dataport"} {
		if _, err := os.Stat(evalBaselinePath(dir, name)); err != nil {
			t.Errorf("no committed baseline for %s: %v", name, err)
		}
	}
	if found == 0 {
		t.Error("no baseline found at all; is the eval directory where this test looks?")
	}
}
