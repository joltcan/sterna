package tnc

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/path"
)

// fakePath stands in for the radio's measurement side. age is how old the
// measurement claims to be at every query, which is what makes the staleness
// gate testable without sleeping through the window.
type fakePath struct {
	has bool
	age time.Duration
	rep path.Report
}

func (f *fakePath) LatestPath() (path.Report, bool) {
	if !f.has {
		return path.Report{}, false
	}
	r := f.rep
	at := time.Now().Add(-f.age)
	r.LastAt, r.SNRAt = at, at
	return r, true
}

func (f *fakePath) Bitrate() (string, int, bool) { return "QAM16-3/4", 3344, true }

// freshFakePath is the healthy default every stock test server carries: one
// narrow-profile measurement, just taken.
func freshFakePath() *fakePath {
	return &fakePath{
		has: true,
		rep: path.Report{
			ProfName: "dataport", CarLo: 8, CarHi: 57,
			Frames: 14, ModeName: "QAM16-3/4",
			SNRdB: 21.4, SNRValid: true,
			WidebandGapDB: path.WidebandGapDB(50),
			ConfHigh:      true,
		},
	}
}

// SN reports the WIDEBAND figure — in-band minus the profile's own gap — and
// refuses a measurement older than path.MaxAge. The receiver's scalar SNR is
// written only on success and survives its Reset, so without the age gate a
// five-minute-old reading would be reported as current, which is worse than
// none.
func TestSNIsWidebandAndRefusesStaleMeasurements(t *testing.T) {
	fresh := freshFakePath()
	port := startWithPath(t, newFakeSession(), false, "", fresh)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "SN")
	// 21.4 in-band minus the narrow profile's 10.10 dB gap.
	expect(t, r, "SN 11.3")

	stale := freshFakePath()
	stale.age = path.MaxAge + time.Second
	port2 := startWithPath(t, newFakeSession(), false, "", stale)
	c2, r2 := dialCmd(t, port2)
	defer c2.Close()

	send(t, c2, "SN")
	expect(t, r2, "WRONG")

	// Before the first measurement there is genuinely no value, and WRONG is
	// dialect-correct. Whether real clients tolerate it is to be tested
	// against Pat, VarAC and BPQ32 on hardware, not decided here.
	empty := &fakePath{}
	port3 := startWithPath(t, newFakeSession(), false, "", empty)
	c3, r3 := dialCmd(t, port3)
	defer c3.Close()

	send(t, c3, "SN")
	expect(t, r3, "WRONG")
}

func TestBitrateNamesTheModeAndTheRate(t *testing.T) {
	port := start(t, newFakeSession(), false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "BITRATE")
	expect(t, r, "BITRATE (QAM16-3/4) 3344 BPS")
}

// Zero frames is reported as zero frames: no VERDICT, no SUGGEST, no number
// derived from noise to fill a field.
func TestPathReportsZeroFramesAsZero(t *testing.T) {
	port := startWithPath(t, newFakeSession(), false, "", &fakePath{})
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PATH")
	expect(t, r, "PATH FRAMES 0 AGE -1")
	expect(t, r, "PATH END")
}

// Every PATH line is token-prefixed — a client that does not know the word
// drops the line instead of desynchronising — and every field is a number
// this station computed or a token from a closed set.
func TestPathLinesAreTokenPrefixedAndClosedSet(t *testing.T) {
	src := freshFakePath()
	src.rep.Verdict = path.VerdictGroupDelay
	src.rep.BandLoHz, src.rep.BandHiHz = 375, 703
	src.rep.Suggest = &path.Suggestion{
		Prof:      path.Profile{Name: "anyradio", CarLo: 22, CarHi: 57, Carriers: 36, DataCells: 30},
		CellsNow:  42,
		CellsKept: 30,
	}
	src.rep.Carriers = []path.Carrier{
		{Bin: 8, Hz: 375, Pilot: true, LevelDB: 9.8, MERdB: -14.2},
		{Bin: 9, Hz: 422, Pilot: false, LevelDB: 9.1, MERdB: -11.0},
	}
	port := startWithPath(t, newFakeSession(), false, "", src)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "PATH")
	var lines []string
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatal(err)
		}
		line = strings.TrimSuffix(line, "\r")
		lines = append(lines, line)
		if line == "PATH END" {
			break
		}
		if len(lines) > 64 {
			t.Fatal("no PATH END after 64 lines")
		}
	}
	joined := strings.Join(lines, "\n")
	for _, line := range lines {
		if !strings.HasPrefix(line, "PATH ") && line != "PATH END" {
			t.Errorf("unprefixed line on the command socket: %q", line)
		}
	}
	for _, want := range []string{
		"PATH PROFILE DATAPORT 375 2672 50",
		"PATH FRAMES 14 AGE 0",
		"PATH SNR 21.4 11.3",
		"PATH VERDICT GROUPDELAY 375 703 CONF HIGH",
		"PATH SUGGEST ANYRADIO 1031 2672 CELLS 30 42",
		"PATH CARRIER 375 +9.8 -14.2 P",
		"PATH CARRIER 422 +9.1 -11.0 D",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("PATH reply lacks %q:\n%s", want, joined)
		}
	}
}
