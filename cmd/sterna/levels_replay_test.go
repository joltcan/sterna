package main

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// A measurement, not a test: what the meter makes of every recording under a
// directory, as recorded and again with its volume set where the meter asks
// for it, the idle hiss on hissTarget. It is the question behind the meter's
// absolute bar (signalFloorDBFS): an operator who centres the hiss moves the
// far station's frames with it, and a frame that lands under the bar is no
// signal to the meter. It runs only when asked:
//
//	STERNA_LEVELS_REPLAY=/path/to/recordings go test -run TestLevelsReplay -v ./cmd/sterna
//
// For each recording: the hiss reading and the idle floor (the medians over
// the readings that say hiss), how many readings judge a signal and the
// lowest signal peak, as recorded and centred. Then the recordings whose
// every signal reading is gone once centred, and how many signal readings
// fall in the first six seconds, which in nearly every kept recording is
// idle channel.
func TestLevelsReplay(t *testing.T) {
	root := os.Getenv("STERNA_LEVELS_REPLAY")
	if root == "" {
		t.Skip("a measurement, not a test: set STERNA_LEVELS_REPLAY to a directory of recordings")
	}
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".wav") {
			files = append(files, p)
		}
		return nil
	})
	slices.Sort(files)
	var asRecorded, centred, early, n int
	var lost []string
	for _, f := range files {
		pcm, err := audio.ReadWAV(f)
		if err != nil {
			t.Logf("SKIPPED %s: %v", f, err)
			continue
		}
		n++
		name := strings.TrimPrefix(f, root)
		base := replayLevels(pcm, 0)
		line := name + ": as recorded " + base.String()
		asRecorded += base.signals
		early += base.early
		if !math.IsNaN(base.hiss) {
			c := replayLevels(pcm, hissTarget-base.hiss)
			centred += c.signals
			line += "; centred " + c.String()
			if base.signals > 0 && c.signals == 0 {
				lost = append(lost, name)
			}
		} else {
			centred += base.signals
		}
		t.Log(line)
	}
	t.Logf("%d recordings: %d readings judge a signal as recorded, %d with the hiss centred on %.0f dBFS; "+
		"%d of them in a recording's first six seconds; every signal reading gone once centred in %d: %v",
		n, asRecorded, centred, hissTarget, early, len(lost), lost)
}

type levelsReplay struct {
	readings, signals, early int
	hiss, floor              float64 // dBFS; NaN where no reading said hiss
	lowest                   float64 // the lowest signal peak, dBFS; NaN with none
}

func (r levelsReplay) String() string {
	return fmt.Sprintf("hiss %.1f, floor %.1f, signal in %d of %d, lowest %.1f", r.hiss, r.floor, r.signals, r.readings, r.lowest)
}

// replayLevels reads pcm with the meter, at gainDB, saturating as a converter
// does.
func replayLevels(pcm []int16, gainDB float64) levelsReplay {
	if gainDB != 0 {
		g := math.Pow(10, gainDB/20)
		scaled := make([]int16, len(pcm))
		for i, s := range pcm {
			scaled[i] = int16(math.Max(-32768, math.Min(32767, math.Round(float64(s)*g))))
		}
		pcm = scaled
	}
	r := levelsReplay{hiss: math.NaN(), floor: math.NaN(), lowest: math.NaN()}
	var hiss, floor []float64
	for _, rd := range readAll(pcm, 250*time.Millisecond) {
		r.readings++
		v := rd.verdict()
		switch {
		case strings.HasPrefix(v, "hiss —"):
			hiss, floor = append(hiss, dbfsOf(rd.mark)), append(floor, dbfsOf(rd.floor))
		case strings.HasPrefix(v, "good"), strings.HasPrefix(v, "signal"), strings.Contains(v, "turn up"), strings.Contains(v, "turn down"):
			r.signals++
			if r.readings <= 24 {
				r.early++
			}
		}
		if rd.signal > 0 && !(dbfsOf(rd.signal) >= r.lowest) {
			r.lowest = dbfsOf(rd.signal)
		}
	}
	if len(hiss) > 0 {
		r.hiss, r.floor = smoothed(hiss), smoothed(floor)
	}
	return r
}

// The known limit the replay above measures, on the recording it was first
// seen on: the Digirig station on 2026-09-28, the far station driving so
// lightly that its ID and CONNECT peak at -40 to -43 dBFS under hiss that
// reads -20. As recorded the meter judges them. Turned down the 4.8 dB that
// puts the hiss on hissTarget they peak under signalFloorDBFS, and the meter
// names their carrier and judges nothing.
//
// This pins what the meter does, not what it should: it fails when the
// centred frames are made out. Then the limit is gone, and README.md and the
// release notes' known issues say something that is no longer true. See the
// comment at the bar in idleChannel.observe for what was tried.
func TestAFrameUnderTheBarWithItsHissCentredIsNotMadeOut(t *testing.T) {
	for _, fixture := range []string{"ofdm-first-keyup-over-hiss-20260928.wav", "ofdm-first-keyup-over-hiss-2-20260928.wav"} {
		pcm, err := audio.ReadWAV("../../debug/" + fixture)
		if err != nil {
			t.Skipf("%s: %v (recording not in this checkout; see docs/TESTING.md, Recordings)", fixture, err)
		}
		asRecorded := replayLevels(pcm, 0)
		if asRecorded.signals == 0 {
			t.Fatalf("%s as recorded: no reading judges the frames: %s", fixture, asRecorded)
		}
		centred := replayLevels(pcm, hissTarget-asRecorded.hiss)
		if math.Abs(centred.hiss-hissTarget) > 0.5 {
			t.Errorf("%s: the hiss reads %.1f dBFS after centring, want %.0f", fixture, centred.hiss, hissTarget)
		}
		if centred.signals != 0 {
			t.Errorf("%s with its hiss centred: %d readings judge a frame, lowest %.1f dBFS. The limit this "+
				"pins is gone: update the comment at signalFloorDBFS and the known issue in the docs",
				fixture, centred.signals, centred.lowest)
		}
		t.Logf("%s: as recorded %s; centred %s", fixture, asRecorded, centred)
	}
}
