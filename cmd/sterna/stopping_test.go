package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/ptt"
)

// cutRecorder stands in for the radio: it notes what the station's context
// looked like at the moment it was told to cut.
type cutRecorder struct {
	mu          sync.Mutex
	cuts        int
	doneAtCut   bool
	ctx         context.Context
	lost        chan struct{}
	stalled     chan struct{}
	cutReturned chan struct{}
}

func (c *cutRecorder) CutTransmission() {
	c.mu.Lock()
	c.cuts++
	c.doneAtCut = c.ctx.Err() != nil
	c.mu.Unlock()
	close(c.cutReturned)
}

func (c *cutRecorder) TransmitterLost() <-chan struct{} { return c.lost }
func (c *cutRecorder) CaptureStalled() <-chan struct{}  { return c.stalled }

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A stop cuts the transmission in progress before the station's own context
// ends. The other order would let the shutdown begin its DISC and have that
// cut instead (security review 2026-12-28, L-23).
func TestAStopCutsTheTransmissionBeforeTheStationHearsOfIt(t *testing.T) {
	stop, stopNow := context.WithCancel(context.Background())
	defer stopNow()
	r := &cutRecorder{lost: make(chan struct{}), cutReturned: make(chan struct{})}
	ctx, cancel := stationContext(stop, r, quietLogger())
	defer cancel(nil)
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()

	if ctx.Err() != nil {
		t.Fatal("the station's context was ended before anything stopped it")
	}
	stopNow()
	<-ctx.Done()
	<-r.cutReturned
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cuts != 1 || r.doneAtCut {
		t.Fatalf("cuts=%d, and the station's context was already done at the cut: %v; "+
			"want one cut, made first", r.cuts, r.doneAtCut)
	}
	if err := stopReason(ctx, r, nil); err != nil {
		t.Fatalf("an ordinary stop is reported as %v", err)
	}
}

// A capture the radio has given up stops the station too, as an ordinary
// failure: the status a supervisor restarts on, not the one kept for a
// transmitter that may still be keyed.
func TestACaptureGivenUpStopsTheStation(t *testing.T) {
	r := &cutRecorder{lost: make(chan struct{}), stalled: make(chan struct{}), cutReturned: make(chan struct{})}
	ctx, cancel := stationContext(context.Background(), r, quietLogger())
	defer cancel(nil)
	close(r.stalled)
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the station was still running 10 s after its capture was given up")
	}
	err := stopReason(ctx, r, nil)
	if !errors.Is(err, errCaptureStalled) {
		t.Fatalf("the stop is reported as %v; want the stalled capture", err)
	}
	if errors.Is(err, ptt.ErrTransmitterLost) {
		t.Fatalf("a stalled capture is reported as a lost transmitter, which exits with status %d: %v",
			exitTransmitterLost, err)
	}
}

// A latched PTT guard stops the station, and the stop carries its reason out
// to the exit status. The process used to stay up, refusing every key, with
// nothing told to its host or to whatever supervises it (L-16).
func TestALostTransmitterStopsTheStationAndSaysWhy(t *testing.T) {
	r := &cutRecorder{lost: make(chan struct{}), cutReturned: make(chan struct{})}
	var logged bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(lockedWriter{&logMu, &logged}, nil))
	ctx, cancel := stationContext(context.Background(), r, logger)
	defer cancel(nil)
	r.ctx = ctx

	close(r.lost)
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the station was still running 10 s after its transmitter was lost")
	}
	// Whatever the station's last operation returned, the reason it stopped
	// is the one reported.
	for _, last := range []error{nil, errors.New("arq: something else on the way down")} {
		err := stopReason(ctx, r, last)
		if !errors.Is(err, ptt.ErrTransmitterLost) {
			t.Fatalf("with a last error of %v the stop is reported as %v; want the lost transmitter", last, err)
		}
	}
	logMu.Lock()
	said := logged.String()
	logMu.Unlock()
	if !strings.Contains(said, "CHECK THE RADIO") || !strings.Contains(said, "could not be released") {
		t.Errorf("the log does not tell the operator what happened and what to do:\n%s", said)
	}
	if r.cuts != 0 {
		t.Errorf("a lost transmitter was cut %d times; there is nothing to cut", r.cuts)
	}
}

// A release that fails after the station has begun to stop is a lost
// transmitter all the same, whatever stopped it. The cut a Ctrl-C makes can be
// the release that fails, and an interface carrying both audio and PTT ends
// the capture as it drops; both used to exit as an ordinary stop.
func TestATransmitterLostOnTheWayDownIsStillReported(t *testing.T) {
	for _, last := range []error{nil, errors.New("the audio capture ended")} {
		stop, stopNow := context.WithCancel(context.Background())
		r := &cutRecorder{lost: make(chan struct{}), ctx: context.Background(), cutReturned: make(chan struct{})}
		ctx, cancel := stationContext(stop, r, quietLogger())
		stopNow()
		<-ctx.Done()
		if err := stopReason(ctx, r, last); !errors.Is(err, last) {
			t.Errorf("before anything was lost the stop is reported as %v, want %v", err, last)
		}
		close(r.lost)
		if err := stopReason(ctx, r, last); !errors.Is(err, ptt.ErrTransmitterLost) {
			t.Errorf("with a last error of %v the stop is reported as %v; want the lost transmitter", last, err)
		}
		cancel(nil)
	}
}

// A stop that arrives after the station has begun to stop for another reason
// still unkeys. run ends the context itself when its host interface fails,
// and a lost transmitter or a stalled capture ends it too; a transmission may
// be on the air then, or a farewell, and the operator's Ctrl-C used to be
// watched for by nobody.
func TestAStopAfterAnotherReasonStillCuts(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*cutRecorder, context.CancelCauseFunc)
	}{
		{"the host interface failed", func(_ *cutRecorder, cancel context.CancelCauseFunc) { cancel(nil) }},
		{"the transmitter was lost", func(r *cutRecorder, _ context.CancelCauseFunc) { close(r.lost) }},
		{"the capture stalled", func(r *cutRecorder, _ context.CancelCauseFunc) { close(r.stalled) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop, stopNow := context.WithCancel(context.Background())
			defer stopNow()
			r := &cutRecorder{lost: make(chan struct{}), stalled: make(chan struct{}),
				ctx: context.Background(), cutReturned: make(chan struct{})}
			ctx, cancel := stationContext(stop, r, quietLogger())
			defer cancel(nil)
			tc.end(r, cancel)
			<-ctx.Done()
			stopNow()
			select {
			case <-r.cutReturned:
			case <-time.After(10 * time.Second):
				t.Fatal("the stop cut nothing: a transmission still on the air would run to its end")
			}
		})
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// slowReleaseKeyer is an interface that has dropped off USB while keyed and
// is back two attempts later.
type slowReleaseKeyer struct {
	up       bool
	unkeys   int
	failures int
}

func (k *slowReleaseKeyer) Key() error { k.up = true; return nil }
func (k *slowReleaseKeyer) Unkey() error {
	k.unkeys++
	if k.unkeys <= k.failures {
		return errors.New("the port cannot be reopened yet")
	}
	k.up = false
	return nil
}
func (k *slowReleaseKeyer) Close() error   { return nil }
func (k *slowReleaseKeyer) String() string { return "slow release" }

// ptt-test keys through the guard, so its release is tried four times half a
// second apart, as SECURITY.md says of it. It used to key the bare keyer: one
// attempt, at the moment a device that has just dropped is least likely to
// be back (security review 2026-12-28, L-12).
//
// The bare half is here to show the difference and is not what ptt-test does.
func TestPTTTestReleasesThroughTheGuard(t *testing.T) {
	var out bytes.Buffer
	bare := &slowReleaseKeyer{failures: 2}
	err := pttCycles(context.Background(), &out, bare, time.Millisecond, time.Millisecond, 1)
	if err == nil || !strings.Contains(err.Error(), "CHECK YOUR RADIO") || !bare.up {
		t.Fatalf("a bare keyer whose first release fails: err=%v keyed=%v; this is the case the guard is for",
			err, bare.up)
	}

	inner := &slowReleaseKeyer{failures: 2}
	key := pttTestKeyer(inner, time.Millisecond, &out)
	if !strings.Contains(key.String(), "guard") {
		t.Fatalf("ptt-test's keyer is %q, which is not a guarded one", key)
	}
	if err := pttCycles(context.Background(), &out, key, time.Millisecond, time.Millisecond, 1); err != nil {
		t.Fatalf("through the guard a release that succeeds at the third attempt returned %v", err)
	}
	if inner.up || inner.unkeys != 3 {
		t.Fatalf("keyed=%v after %d release attempts; want released at the third", inner.up, inner.unkeys)
	}

	// One that never comes back: four attempts, then the refusal, said with
	// the radio named.
	inner = &slowReleaseKeyer{failures: 1000}
	key = pttTestKeyer(inner, time.Millisecond, &out)
	err = pttCycles(context.Background(), &out, key, time.Millisecond, time.Millisecond, 3)
	if !errors.Is(err, ptt.ErrTransmitterLost) || !strings.Contains(err.Error(), "CHECK YOUR RADIO") ||
		!strings.Contains(err.Error(), "cycle 1 of 3") {
		t.Fatalf("a release that never goes through returned %v", err)
	}
	if inner.unkeys != 4 {
		t.Fatalf("%d release attempts, want the guard's four", inner.unkeys)
	}
}

// The guard's timer stands over the hold, not at it or under it: a hold that
// runs its course must never be cut by the guard.
func TestPTTTestGuardStandsOverTheHold(t *testing.T) {
	for _, hold := range []time.Duration{time.Millisecond, 2 * time.Second, defaultMaxTransmit} {
		got := pttTestKeyer(&slowReleaseKeyer{}, hold, io.Discard).String()
		want := "[guard " + (hold + pttTestGuardMargin).String() + "]"
		if !strings.Contains(got, want) {
			t.Errorf("-hold %s: keyer %q, want %s", hold, got, want)
		}
	}
}
