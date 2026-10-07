package main

import (
	"math"
	"math/rand"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
)

// The hum line reaches the operator: `sterna levels` reading a recording with
// a mains comb under the far carrier says so, and reading one without says
// nothing about hum. The meter itself is tested in internal/hum.
func TestLevelsNamesMainsHum(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// A second of open-squelch hiss, two seconds of quieted carrier with or
	// without a 50.01 Hz comb on it, and hiss again.
	keyUp := func(comb bool) []int16 {
		rng := rand.New(rand.NewSource(3))
		var out []int16
		for i := 0; i < 4*audio.SampleRate; i++ {
			v := rng.NormFloat64() * 2000
			if i >= audio.SampleRate && i < 3*audio.SampleRate {
				v = rng.NormFloat64() * 60
				if comb {
					tt := float64(i) / audio.SampleRate
					for k := 1; float64(k)*50.01 < 3000; k++ {
						v += 15 * math.Sin(2*math.Pi*50.01*float64(k)*tt+float64(k))
					}
				}
			}
			out = append(out, int16(math.Round(v)))
		}
		return out
	}
	for _, c := range []struct {
		name string
		comb bool
	}{{"hum", true}, {"clean", false}} {
		wav := filepath.Join(dir, c.name+".wav")
		if err := audio.WriteWAV(wav, keyUp(c.comb)); err != nil {
			t.Fatal(err)
		}
		out, _ := exec.Command(bin, "levels", "-audio", "wav", "-in", wav, "-plain").CombinedOutput()
		if got := strings.Contains(string(out), "hum: a 50."); got != c.comb {
			t.Errorf("%s recording: hum line present %v, want %v\n%s", c.name, got, c.comb, out)
		}
	}
}
