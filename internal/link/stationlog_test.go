package link

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// stationLog keeps what both stations of one test said, at debug level, so a
// failing run can be saved with its own account of itself.
//
// The four WAVs say what was on the cable and when. They cannot say when a
// station finished decoding a frame, when its acknowledgement timer ran out
// or why it retransmitted, and those are the questions a timing failure
// asks: a recording in which every frame decodes offline and the link was
// lost anyway is what a failure of this harness under load looks like, and
// without the stations' own lines there is nothing in it to tell a slow
// machine from a protocol fault.
//
// Held in memory and written only with the evidence, so a passing run costs
// a few kilobytes and no file.
type stationLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
	// keep asks for the run's evidence to be saved although the test did not
	// fail; see keepEvidence.
	keep atomic.Bool
}

// keepEvidence has this run's recordings and log saved even if it passes.
// For the thing a test reports and does not fail on: a datum that is logged
// and then thrown away with the audio it came from cannot be looked into
// afterwards, and the rare ones do not come back when asked.
func keepEvidence(t *testing.T) {
	stationLogFor(t).keep.Store(true)
}

func (l *stationLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *stationLog) logger(call string) *slog.Logger {
	h := slog.NewTextHandler(l, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		// Microseconds of wall time. The cable's own start is written at the
		// head of the file, so a line's place on the recordings' timeline is
		// one subtraction.
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.String(slog.TimeKey, a.Value.Time().Format("15:04:05.000000"))
			}
			return a
		},
	})
	return slog.New(h).With("station", call)
}

// save writes the log beside a run's recordings, headed by what places it on
// their timeline and by the cable's own health counters.
func (l *stationLog) save(path string, c *Cable) error {
	c.mu.Lock()
	t0, started := c.t0, c.started
	c.mu.Unlock()
	st := c.Stats()

	l.mu.Lock()
	defer l.mu.Unlock()
	var out bytes.Buffer
	if started {
		fmt.Fprintf(&out, "cable started %s: sample 0 of the four WAVs\n", t0.Format("15:04:05.000000"))
	} else {
		fmt.Fprintf(&out, "cable never started\n")
	}
	fmt.Fprintf(&out, "saved %s, cable at %v; overruns A=%d B=%d, late ticks %d, plays A=%d B=%d\n",
		time.Now().Format("15:04:05.000000"), c.Elapsed().Round(time.Millisecond),
		st.Overruns[EndA], st.Overruns[EndB], st.LateTicks, st.Plays[EndA], st.Plays[EndB])
	out.Write(l.buf.Bytes())
	// O_EXCL for the reason SaveEvidence refuses: never over an earlier run.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(out.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// receivedLine is a frame the link layer took, as it logs one.
var receivedLine = regexp.MustCompile(`msg="frame received" station=(\S+) type=(\S+) .*\bseq=(\d+)`)

// repeats reads from the log what a station was sent more than once: how
// many times a call was repeated, the longest run of repeats of one data
// frame, and every call and data frame it took, in order.
func (l *stationLog) repeats(station string) (calls, data int, heard []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	run := 0
	for _, m := range receivedLine.FindAllStringSubmatch(l.buf.String(), -1) {
		if m[1] != station || m[2] != "CONNECT" && m[2] != "DATA" {
			continue
		}
		frame := m[2] + " " + m[3]
		switch again := len(heard) > 0 && heard[len(heard)-1] == frame; {
		case !again:
			run = 0
		case m[2] == "CONNECT":
			calls++
		default:
			run++
			data = max(data, run)
		}
		heard = append(heard, frame)
	}
	return calls, data, heard
}

// That arq still writes the line this reads is held by the deaf caller's
// test, which needs the repeats to be there when its answerer has learned.
func TestRepeatsAreReadFromTheStationsLog(t *testing.T) {
	log := stationLogFor(t).logger("TESTB")
	for _, f := range []struct {
		typ wire.Type
		seq int
	}{{wire.TypeID, 0}, {wire.TypeConnect, 0}, {wire.TypeConnect, 0}, {wire.TypeData, 1}, {wire.TypeData, 1}, {wire.TypeData, 1}, {wire.TypeData, 2}, {wire.TypeData, 2}} {
		log.Debug("frame received", "type", f.typ, "src", "", "dst", "", "seq", f.seq, "bytes", 0)
	}
	calls, data, heard := stationLogFor(t).repeats("TESTB")
	if calls != 1 || data != 2 || len(heard) != 7 {
		t.Errorf("read %d repeated calls, %d repeats running and %v; want 1, 2 and seven frames", calls, data, heard)
	}
}

var stationLogs sync.Map // *testing.T -> *stationLog

// stationLogFor returns the one log both stations of a test write to.
func stationLogFor(t *testing.T) *stationLog {
	if l, ok := stationLogs.Load(t); ok {
		return l.(*stationLog)
	}
	l, loaded := stationLogs.LoadOrStore(t, &stationLog{})
	if !loaded {
		// Only so the map does not hold every finished test. Whoever needs
		// the log at cleanup time holds the pointer, as evidenceOnFailure
		// does, and does not look it up again.
		t.Cleanup(func() { stationLogs.Delete(t) })
	}
	return l.(*stationLog)
}
