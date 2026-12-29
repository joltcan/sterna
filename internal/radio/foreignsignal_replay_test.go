package radio

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The measurement behind what SECURITY.md says about carrier sense and a
// signal this modem cannot decode. Not a test of anything: it replays
// recordings through the receiver and the squelch a 100 ms chunk at a time,
// as the capture loop does, and prints when the squelch took what it was
// hearing for its new floor, and how many readings then read clear that a
// squelch which never adopts would have read busy. It runs only when asked:
//
//	STERNA_FOREIGN_REPLAY=/path/to/recordings go test -run TestForeignSignalReplay -v -timeout 0 ./internal/radio
//
// The path is a directory, walked, or one file. STERNA_FOREIGN_PROFILE names
// the receiver's profile (anyradio if unset): a recording of one profile
// heard by a receiver of another is a signal it cannot decode, which is how
// the kept sterna recordings stand in for another mode. STERNA_FOREIGN_GAIN
// is "seconds:dB": from that many seconds in, the recording is made that
// much louder, which is the receive volume being turned up, the case the
// upward rule exists for.
//
// For each time the floor was started again it prints which rule did it and,
// over the readings that led to it, how far they stood over the floor, how
// much they varied (the spread, loudest over quietest), and where the noise
// band stood against its own floor: the figures a narrower rule would have
// to tell a turned-up volume from a signal by.
func TestForeignSignalReplay(t *testing.T) {
	root := os.Getenv("STERNA_FOREIGN_REPLAY")
	if root == "" {
		t.Skip("a measurement, not a test: set STERNA_FOREIGN_REPLAY to a recording or a directory of them")
	}
	prof := ofdm.AnyRadio
	if name := os.Getenv("STERNA_FOREIGN_PROFILE"); name != "" {
		p, ok := ofdm.ProfileByName(name)
		if !ok {
			t.Fatalf("no profile %q", name)
		}
		prof = p
	}
	gainAt, gainDB := -1.0, 0.0
	if g := os.Getenv("STERNA_FOREIGN_GAIN"); g != "" {
		at, db, ok := strings.Cut(g, ":")
		var err1, err2 error
		gainAt, err1 = strconv.ParseFloat(at, 64)
		gainDB, err2 = strconv.ParseFloat(db, 64)
		if !ok || err1 != nil || err2 != nil {
			t.Fatalf("STERNA_FOREIGN_GAIN=%q is not seconds:dB", g)
		}
	}
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".wav") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	var total foreignTally
	for _, f := range files {
		pcm, err := audio.ReadWAV(f)
		if err != nil {
			t.Logf("SKIPPED %s: %v", f, err)
			continue
		}
		if gainAt >= 0 {
			g := math.Pow(10, gainDB/20)
			for i := int(gainAt * audio.SampleRate); i < len(pcm); i++ {
				pcm[i] = int16(math.Max(-32768, math.Min(32767, float64(pcm[i])*g)))
			}
		}
		name := strings.TrimPrefix(strings.TrimPrefix(f, root), "/")
		if name == "" {
			name = filepath.Base(f)
		}
		tally := replayForeign(t, name, pcm, prof)
		t.Logf("%-58s %s", name, tally)
		total.add(tally)
	}
	t.Logf("TOTAL profile=%s gain=%q %s", prof.Name(), os.Getenv("STERNA_FOREIGN_GAIN"), total)
}

type foreignTally struct {
	files, readings      int
	busy, busyNoAdopt    int // shipped; the same squelch with no rule that starts the floor again
	clearedByAdopt       int // readings the second calls busy and the shipped one clear
	frames, undecoded    int
	up, silent, departed int // times the floor was started again, by rule
}

func (a *foreignTally) add(b foreignTally) {
	a.files += max(b.files, 1)
	a.readings += b.readings
	a.busy += b.busy
	a.busyNoAdopt += b.busyNoAdopt
	a.clearedByAdopt += b.clearedByAdopt
	a.frames += b.frames
	a.undecoded += b.undecoded
	a.up += b.up
	a.silent += b.silent
	a.departed += b.departed
}

func (a foreignTally) String() string {
	return fmt.Sprintf("readings=%d frames=%d undecodable=%d busy=%d busy-with-no-adoption=%d "+
		"read-clear-only-because-adopted=%d | floor restarted: upward %d, silence %d, departure %d",
		a.readings, a.frames, a.undecoded, a.busy, a.busyNoAdopt, a.clearedByAdopt, a.up, a.silent, a.departed)
}

func replayForeign(t *testing.T, name string, pcm []int16, prof *ofdm.Profile) foreignTally {
	const chunk = audio.SampleRate / 10
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", prof)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewReceiver()
	band := noiseBandFor(rx, audio.SampleRate)
	counter, _ := rx.(undecodedCounter)
	shipped, never := newSquelch(), newSquelch()
	var tally foreignTally
	dB := func(x float64) float64 { return 20 * math.Log10(x) }
	// STERNA_FOREIGN_DETAIL prints every reading.
	detail := os.Getenv("STERNA_FOREIGN_DETAIL") != ""
	type reading struct{ lvl, band float64 }
	var recent []reading
	for c := 0; c+chunk <= len(pcm); c += chunk {
		a := pcm[c : c+chunk]
		frames := rx.Process(a)
		tally.frames += len(frames)
		traffic := len(frames) > 0
		if counter != nil {
			if u := counter.Undecoded(); u != tally.undecoded {
				tally.undecoded, traffic = u, true
			}
		}
		lvl, b := rx.Level(), band.power(a)
		recent = append(recent, reading{lvl, b})
		if len(recent) > squelchRebaseline {
			recent = recent[1:]
		}

		shipped.mu.Lock()
		held, up, silent, floor, bandFloor := len(shipped.samples), shipped.upRun, shipped.silentRun, shipped.floor, shipped.band
		shipped.mu.Unlock()
		if traffic {
			shipped.heardTraffic()
			never.heardTraffic()
		}
		shipped.observeBand(lvl, b)
		never.observeBand(lvl, b)
		// The second squelch is the shipped one with its three counts held
		// at zero, so nothing ever starts its floor again and the reservoir
		// alone moves it.
		never.mu.Lock()
		never.upRun, never.departRun, never.silentRun = 0, 0, 0
		never.mu.Unlock()

		shipped.mu.Lock()
		restarted := len(shipped.samples) < held
		shipped.mu.Unlock()
		if restarted {
			rule := "departure"
			switch {
			case up+1 >= squelchRebaseline:
				rule = "upward"
				tally.up++
			case silent+1 >= squelchRebaseline:
				rule = "silence"
				tally.silent++
			default:
				tally.departed++
			}
			lo, hi := math.Inf(1), 0.0
			var lv, bd []float64
			for _, r := range recent {
				lo, hi = math.Min(lo, r.lvl), math.Max(hi, r.lvl)
				lv = append(lv, r.lvl)
				if r.band > 0 {
					bd = append(bd, r.band)
				}
			}
			sort.Float64s(lv)
			sort.Float64s(bd)
			bandNote := "no noise band"
			if len(bd) > 0 && bandFloor > 0 {
				bandNote = fmt.Sprintf("noise band %+.1f dB against its floor", 10*math.Log10(bd[len(bd)/2]/bandFloor))
			}
			t.Logf("  %s at %.1f s: floor restarted by the %s rule; the %d readings before it a median "+
				"%+.1f dB against the floor, spread %.1f dB, %s",
				name, float64(c)/audio.SampleRate, rule, len(recent), dB(lv[len(lv)/2]/floor), dB(hi/lo), bandNote)
		}

		if detail {
			shipped.mu.Lock()
			run, floor := shipped.upRun, shipped.floor
			shipped.mu.Unlock()
			t.Logf("  %s %6.1f s level %6.1f dBFS, %+5.1f dB against the floor, run over the threshold %2d, "+
				"frame found=%v, busy=%v", name, float64(c)/audio.SampleRate, dB(lvl), dB(lvl/floor), run,
				traffic, shipped.busyBand(lvl, b))
		}
		if _, _, ok := shipped.state(); !ok {
			continue
		}
		if _, _, ok := never.state(); !ok {
			continue
		}
		tally.readings++
		bs, bn := shipped.busyBand(lvl, b), never.busyBand(lvl, b)
		if bs {
			tally.busy++
		}
		if bn {
			tally.busyNoAdopt++
		}
		if bn && !bs {
			tally.clearedByAdopt++
		}
	}
	return tally
}
