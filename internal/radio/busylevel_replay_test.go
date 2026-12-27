package radio

import (
	"bufio"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/phy/ofdm"
)

// The measurement behind carrier sense reading the sample peak and not the
// click-free one. Not a test of anything: it replays kept recordings through
// the squelch three ways and prints what each would have called busy, so the
// question "does a switching pop have to cost a busy reading" is answered from
// recordings rather than argued. It runs only when asked:
//
//	STERNA_BUSYLEVEL_REPLAY=/path/to/evidence go test -run TestBusyLevelReplay -v -timeout 0 ./internal/radio
//
// Three squelches hear the same audio, a 100 ms chunk at a time as the capture
// loop delivers it:
//
//	raw   observes and judges the receiver's Level, the sample peak (shipped)
//	judge observes the sample peak, judges the held peak
//	held  observes and judges the held peak
//
// A recording that has its station's modem log beside it (rx-capture*.wav
// with rx-modem.log, tx-capture*.wav with tx-modem.log) is replayed with that
// station's own keyups taken out, as the capture loop takes them out: from
// the log's "transmitting" lines, TXDelay before each to its airtime after.
// The alignment is good to a chunk or so, which is the size of the effect, so
// STERNA_BUSYLEVEL_PAD moves the end of every keyup by that many chunks and
// the figures are to be read at -1, 0 and 1.
func TestBusyLevelReplay(t *testing.T) {
	root := os.Getenv("STERNA_BUSYLEVEL_REPLAY")
	if root == "" {
		t.Skip("a measurement, not a test: set STERNA_BUSYLEVEL_REPLAY to a directory of recordings")
	}
	pad, _ := strconv.Atoi(os.Getenv("STERNA_BUSYLEVEL_PAD"))
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".wav") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	var total busyTally
	for _, f := range files {
		pcm, err := audio.ReadWAV(f)
		if err != nil {
			t.Logf("SKIPPED %s: %v", f, err)
			continue
		}
		prof, keyups, haveLog := stationLog(f)
		tally := replayBusy(t, strings.TrimPrefix(f, root), pcm, prof, keyups, pad)
		tally.files, tally.logged = 1, 0
		if haveLog {
			tally.logged = 1
		}
		t.Logf("%s %s", strings.TrimPrefix(f, root), tally)
		total.add(tally)
	}
	t.Logf("TOTAL pad=%d %s", pad, total)
}

type busyTally struct {
	files, logged int
	chunks        int // heard, that is not our own keyup, with carrier sense measured
	pops          int // of those, the held peak 6 dB or more under the sample peak
	busy          [3]int
	// against raw, for judge and for held: chunks raw called busy and this
	// did not, and the other way round.
	cleared, added [3]int
	// The cleared chunks by where they sit in raw's busy spells: a spell of
	// one or two readings is a click; a longer one is a transmission, and a
	// reading cleared at its start is carrier sense hearing it later.
	clearedClick, clearedStart, clearedInside, clearedEnd [3]int
	// Raw's busy spells of three readings or more, and how many this
	// variant heard start later, or not at all.
	spells           int
	late, missed     [3]int
	lateChunks       [3]int
	turnovers        int    // own keyups followed by at least five readings
	afterTurnover    [3]int // busy readings in the five after each
	afterTurnoverPop [3]int // of those, readings that are pops
}

func (a *busyTally) add(b busyTally) {
	a.files += b.files
	a.logged += b.logged
	a.chunks += b.chunks
	a.pops += b.pops
	a.spells += b.spells
	a.turnovers += b.turnovers
	for i := range a.busy {
		a.busy[i] += b.busy[i]
		a.cleared[i] += b.cleared[i]
		a.added[i] += b.added[i]
		a.clearedClick[i] += b.clearedClick[i]
		a.clearedStart[i] += b.clearedStart[i]
		a.clearedInside[i] += b.clearedInside[i]
		a.clearedEnd[i] += b.clearedEnd[i]
		a.late[i] += b.late[i]
		a.missed[i] += b.missed[i]
		a.lateChunks[i] += b.lateChunks[i]
		a.afterTurnover[i] += b.afterTurnover[i]
		a.afterTurnoverPop[i] += b.afterTurnoverPop[i]
	}
}

func (a busyTally) String() string {
	return fmt.Sprintf("files=%d logged=%d chunks=%d pops=%d busy raw/judge/held=%d/%d/%d | "+
		"cleared judge/held=%d/%d (click %d/%d start %d/%d inside %d/%d end %d/%d) added=%d/%d | "+
		"spells>=3: %d, late judge/held=%d/%d (chunks %d/%d), missed=%d/%d | "+
		"turnovers=%d busy in next 5 raw/judge/held=%d/%d/%d (pops %d/%d/%d)",
		a.files, a.logged, a.chunks, a.pops, a.busy[0], a.busy[1], a.busy[2],
		a.cleared[1], a.cleared[2], a.clearedClick[1], a.clearedClick[2], a.clearedStart[1], a.clearedStart[2],
		a.clearedInside[1], a.clearedInside[2], a.clearedEnd[1], a.clearedEnd[2], a.added[1], a.added[2],
		a.spells, a.late[1], a.late[2], a.lateChunks[1], a.lateChunks[2], a.missed[1], a.missed[2],
		a.turnovers, a.afterTurnover[0], a.afterTurnover[1], a.afterTurnover[2],
		a.afterTurnoverPop[0], a.afterTurnoverPop[1], a.afterTurnoverPop[2])
}

var (
	logTime    = regexp.MustCompile(`^time=(\S+)`)
	logAirtime = regexp.MustCompile(`airtime=(\S+)`)
	logProfile = regexp.MustCompile(`waveform=sterna-ofdm-([a-z-]+)/`)
)

// stationLog reads the modem log kept beside a capture: the profile the
// station ran, and its keyups as sample ranges of the capture.
func stationLog(wav string) (prof *ofdm.Profile, keyups [][2]int, ok bool) {
	prof = ofdm.AnyRadio
	side := strings.SplitN(filepath.Base(wav), "-", 2)[0]
	f, err := os.Open(filepath.Join(filepath.Dir(wav), side+"-modem.log"))
	if err != nil {
		return prof, nil, false
	}
	defer f.Close()
	var t0 time.Time
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		m := logTime.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			continue
		}
		switch {
		case strings.Contains(line, `msg="radio ready"`):
			if p := logProfile.FindStringSubmatch(line); p != nil {
				if named, found := ofdm.ProfileByName(p[1]); found {
					prof = named
				}
			}
		case strings.Contains(line, `msg="audio: capture running"`) && t0.IsZero():
			t0 = at
		case strings.Contains(line, "msg=transmitting") && !t0.IsZero():
			a := logAirtime.FindStringSubmatch(line)
			if a == nil {
				continue
			}
			air, err := time.ParseDuration(a[1])
			if err != nil {
				continue
			}
			// The line is written after the key-down and the TXDelay, as
			// Play starts; the flag the capture loop reads went up before
			// the key-down and comes down TXTail after Play returns.
			from := at.Sub(t0) - DefaultTXDelay
			to := at.Sub(t0) + air + DefaultConfig().TXTail
			keyups = append(keyups, [2]int{int(from.Seconds() * audio.SampleRate), int(to.Seconds() * audio.SampleRate)})
		}
	}
	return prof, keyups, !t0.IsZero()
}

func replayBusy(t *testing.T, name string, pcm []int16, prof *ofdm.Profile, keyups [][2]int, pad int) busyTally {
	const chunk = 4800
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", prof)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewReceiver()
	meter := newPeakMeter(rx)
	band := noiseBandFor(rx, audio.SampleRate)
	counter, _ := rx.(undecodedCounter)
	sq := [3]*squelch{newSquelch(), newSquelch(), newSquelch()}

	n := len(pcm) / chunk
	own := make([]bool, n)
	for _, k := range keyups {
		for c := max(0, k[0]/chunk); c <= k[1]/chunk+pad && c < n; c++ {
			own[c] = true
		}
	}
	const (
		raw = iota
		judge
		held
	)
	busy := make([][3]bool, n)
	measured := make([]bool, n) // heard, with every squelch past its learning
	pop := make([]bool, n)
	lvls := make([][2]float64, n)
	undecoded, wasOwn := 0, false
	for c := 0; c < n; c++ {
		if own[c] {
			wasOwn = true
			continue
		}
		if wasOwn {
			wasOwn = false
			rx.Reset()
			for _, s := range sq {
				s.ownKeyupEnded()
			}
		}
		audioChunk := pcm[c*chunk : (c+1)*chunk]
		frames := rx.Process(audioChunk)
		traffic := len(frames) > 0
		if counter != nil {
			if u := counter.Undecoded(); u != undecoded {
				undecoded, traffic = u, true
			}
		}
		lvl := rx.Level()
		h := lvl
		if meter != nil {
			h = meter.held(audioChunk)
		}
		b := band.power(audioChunk)
		observe := [3]float64{lvl, lvl, h}
		ask := [3]float64{lvl, h, h}
		ready := true
		for i, s := range sq {
			if traffic {
				s.heardTraffic()
			}
			s.observeBand(observe[i], b)
			busy[c][i] = s.busyBand(ask[i], b)
			if _, _, ok := s.state(); !ok {
				ready = false
			}
		}
		measured[c] = ready
		pop[c] = h < lvl/2
		lvls[c] = [2]float64{lvl, h}
	}

	var tally busyTally
	// Raw's busy spells, over the readings that were heard: a keyup of our
	// own ends a spell, as it ends one for the radio.
	type spell struct{ from, to int } // [from, to)
	var spells []spell
	for c := 0; c < n; c++ {
		if !measured[c] {
			continue
		}
		tally.chunks++
		if pop[c] {
			tally.pops++
		}
		for i := range sq {
			if busy[c][i] {
				tally.busy[i]++
			}
		}
		if busy[c][raw] {
			if len(spells) > 0 && spells[len(spells)-1].to == c {
				spells[len(spells)-1].to = c + 1
			} else {
				spells = append(spells, spell{c, c + 1})
			}
		}
	}
	detail := os.Getenv("STERNA_BUSYLEVEL_DETAIL") != ""
	for _, sp := range spells {
		long := sp.to-sp.from >= 3
		if long {
			tally.spells++
		}
		for i := judge; i <= held; i++ {
			first := -1
			for c := sp.from; c < sp.to; c++ {
				if busy[c][i] {
					if first < 0 {
						first = c
					}
					continue
				}
				tally.cleared[i]++
				switch {
				case !long:
					tally.clearedClick[i]++
				case first < 0:
					tally.clearedStart[i]++
				default:
					// Counted as inside for now; the trailing run is moved
					// to the end below.
					tally.clearedInside[i]++
				}
			}
			if !long {
				continue
			}
			for c := sp.to - 1; c >= sp.from && !busy[c][i] && first >= 0 && c > first; c-- {
				tally.clearedInside[i]--
				tally.clearedEnd[i]++
			}
			switch {
			case first < 0:
				tally.missed[i]++
			case first > sp.from:
				tally.late[i]++
				tally.lateChunks[i] += first - sp.from
			}
			if detail && first != sp.from {
				t.Logf("  %s variant %d: spell %.1f-%.1f s first busy %+d; start level %.1f dBFS held %.1f, next %.1f / %.1f",
					name, i, float64(sp.from)/10, float64(sp.to)/10, first-sp.from,
					dBFS(lvls[sp.from][0]), dBFS(lvls[sp.from][1]),
					dBFS(lvls[min(sp.from+1, n-1)][0]), dBFS(lvls[min(sp.from+1, n-1)][1]))
			}
		}
	}
	for c := 0; c < n; c++ {
		if measured[c] && !busy[c][raw] {
			for i := judge; i <= held; i++ {
				if busy[c][i] {
					tally.added[i]++
				}
			}
		}
	}
	for c := 1; c+5 <= n; c++ {
		if !own[c-1] || own[c] {
			continue
		}
		after := 0
		for k := c; k < c+5; k++ {
			if measured[k] {
				after++
			}
		}
		if after < 5 {
			continue
		}
		tally.turnovers++
		for k := c; k < c+5; k++ {
			for i := range sq {
				if busy[k][i] {
					tally.afterTurnover[i]++
					if pop[k] {
						tally.afterTurnoverPop[i]++
					}
				}
			}
		}
	}
	return tally
}

// Why carrier sense keeps the sample peak: a transmission that begins in the
// last millisecond of a chunk is, to the held peak, a click.
//
// The held peak asks for a millisecond of samples within 6 dB of a chunk's
// loudest before it believes them, which is what sets a switching pop aside.
// The first samples of a far station's keyup at the end of a chunk are fewer
// than that too, and nothing in the chunk tells them from a pop. Judged on
// the held peak, carrier sense hears that transmission one reading, 100 ms,
// later: in the replay above, 30 of the 1,718 busy spells of three readings or
// more in 316 kept recordings (3.5 hours), on the air and over the cable. The
// pops cost between 0.1 and 0.4 of a busy reading per turnover there. Carrier
// sense errs busy, so the sample peak stays.
func TestCarrierSenseHearsAKeyupThatStartsAtTheEndOfAChunk(t *testing.T) {
	const chunk = 4800
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rx := w.NewReceiver()
	meter := newPeakMeter(rx)
	sq := newSquelch()
	noise := func(i int) float64 { return 30 * math.Sin(float64(i)*1.7) * math.Cos(float64(i)*0.31) }
	audioChunk := make([]int16, chunk)
	var lvl, held float64
	next := func(c int, keyedFrom int) {
		for i := range audioChunk {
			v := noise(c*chunk + i)
			if i >= keyedFrom {
				v += 8000 * math.Sin(2*math.Pi*1500*float64(i-keyedFrom)/audio.SampleRate)
			}
			audioChunk[i] = int16(v)
		}
		rx.Process(audioChunk)
		lvl, held = rx.Level(), meter.held(audioChunk)
	}
	for c := 0; c < 2*squelchMinSamples; c++ {
		next(c, chunk)
		sq.observe(lvl)
		if _, _, ready := sq.state(); ready && sq.busy(lvl) {
			t.Fatalf("chunk %d of the idle channel read busy at %.1f dBFS", c, dBFS(lvl))
		}
	}
	// The far station keys half a millisecond before the chunk ends.
	next(2*squelchMinSamples, chunk-clickSamples/2)
	if !sq.busy(lvl) {
		t.Errorf("carrier sense read the chunk a keyup begins in as clear: level %.1f dBFS", dBFS(lvl))
	}
	if sq.busy(held) {
		t.Errorf("the held peak, %.1f dBFS, reads that chunk busy as well: this test no longer shows "+
			"what the two levels differ in, and the comment above is out of date", dBFS(held))
	}
	// One chunk on both hear it.
	next(2*squelchMinSamples+1, 0)
	if !sq.busy(lvl) || !sq.busy(held) {
		t.Errorf("a chunk that is all keyup: level %.1f dBFS busy=%v, held %.1f dBFS busy=%v",
			dBFS(lvl), sq.busy(lvl), dBFS(held), sq.busy(held))
	}
}
