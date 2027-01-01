package radio

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The measurement behind busyReadingSlack. Not a test of anything: it feeds
// kept recordings to a receiver of every profile a 100 ms chunk at a time, as
// the capture loop does, and prints how long the receiver took over each
// chunk. Carrier sense is written only when that call returns, so its longest
// ordinary value is how late a reading can be on a station that is keeping
// up. It runs only when asked, and its figures are this machine's:
//
//	STERNA_PROCESS_TIMING=debug go test -run TestProcessCallTiming -v -timeout 0 ./internal/radio
func TestProcessCallTiming(t *testing.T) {
	root := os.Getenv("STERNA_PROCESS_TIMING")
	if root == "" {
		t.Skip("a measurement, not a test: set STERNA_PROCESS_TIMING to a directory of recordings")
	}
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".wav") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	const chunk = audio.SampleRate / 10
	var all []time.Duration
	var worst time.Duration
	var worstAt string
	for _, f := range files {
		pcm, err := audio.ReadWAV(f)
		if err != nil {
			t.Logf("SKIPPED %s: %v", f, err)
			continue
		}
		for _, prof := range ofdm.Profiles() {
			w, err := ofdm.NewWaveformProfile("QAM16-3/4", prof)
			if err != nil {
				t.Fatal(err)
			}
			rx := w.NewReceiver()
			var longest time.Duration
			for off := 0; off < len(pcm); off += chunk {
				end := min(off+chunk, len(pcm))
				began := time.Now()
				rx.Process(pcm[off:end])
				d := time.Since(began)
				all = append(all, d)
				longest = max(longest, d)
			}
			t.Logf("%-70s %-14s chunks=%-5d longest call %s", strings.TrimPrefix(f, root), prof.Name(),
				(len(pcm)+chunk-1)/chunk, longest.Round(time.Millisecond))
			if longest > worst {
				worst, worstAt = longest, f+" as "+prof.Name()
			}
		}
	}
	if len(all) == 0 {
		t.Fatal("no recordings read")
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	over := func(d time.Duration) int {
		return len(all) - sort.Search(len(all), func(i int) bool { return all[i] > d })
	}
	t.Logf("TOTAL calls=%d median=%s p99=%s p99.9=%s longest=%s (%s); over 100 ms: %d, over 200 ms: %d",
		len(all), all[len(all)/2].Round(time.Microsecond), all[len(all)*99/100].Round(time.Millisecond),
		all[len(all)*999/1000].Round(time.Millisecond), worst.Round(time.Millisecond), worstAt,
		over(100*time.Millisecond), over(200*time.Millisecond))
}
