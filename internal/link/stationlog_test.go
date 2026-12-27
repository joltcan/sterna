package link

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
