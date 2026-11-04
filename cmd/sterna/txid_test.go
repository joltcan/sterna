package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"math/rand"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/wire"
)

// fakeAir stands in for the radio under txLoop: it records each keyup, moves
// a clock on by step for each one, and answers as result says.
type fakeAir struct {
	clock   time.Time
	step    time.Duration
	batches [][][]byte
	ctxErrs []error // each send's ctx.Err(), as it was when the send began
	// result answers the nth send, counted from 1; nil keys and succeeds.
	result func(n int) (keyed bool, err error)
}

func (a *fakeAir) send(ctx context.Context, frames [][]byte) (bool, error) {
	a.batches = append(a.batches, frames)
	a.ctxErrs = append(a.ctxErrs, ctx.Err())
	a.clock = a.clock.Add(a.step)
	if a.result != nil {
		return a.result(len(a.batches))
	}
	return true, nil
}

// shape renders each keyup as its frames in order: "ID" for the
// identification and the test frame's number otherwise.
func (a *fakeAir) shape(id []byte) []string {
	var out []string
	for _, b := range a.batches {
		var parts []string
		for _, f := range b {
			if bytes.Equal(f, id) {
				parts = append(parts, "ID")
				continue
			}
			s := string(f)
			parts = append(parts, s[strings.LastIndexByte(s, '#')+1:])
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

var errNotKeyed = errors.New("radio: channel busy for 30s, giving up on this transmission")

// txRun runs the loop over a fake air and returns the keyups and the log.
// cancelAt, when non-zero, cancels the run's context during that send, as an
// interrupt arriving mid-keyup does.
func txRun(t *testing.T, a *fakeAir, count, cancelAt int) (shape []string, log string) {
	t.Helper()
	id, err := encodeID("N0CALL")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inner := a.result
	a.result = func(n int) (bool, error) {
		if n == cancelAt {
			cancel()
		}
		if inner != nil {
			return inner(n)
		}
		return true, nil
	}
	var buf bytes.Buffer
	loop := txLoop{
		send: a.send, id: id, call: "N0CALL", idEvery: 9 * time.Minute,
		now: func() time.Time { return a.clock },
		log: slog.New(slog.NewTextHandler(&buf, nil)),
	}
	loop.run(ctx, "x", count, 0)
	// Whatever the schedule, a test frame keeps the front of its keyup: that
	// is where a short TXDelay or a slow squelch clips, and the loss
	// contrib/txdelay-sweep.sh measures. Only a lone closing identification,
	// which carries no test frame, starts with one.
	for k, b := range a.batches {
		if len(b) > 1 && bytes.Equal(b[0], id) {
			t.Errorf("keyup %d starts with the identification, ahead of its test frame", k+1)
		}
	}
	return a.shape(id), buf.String()
}

func sameShape(got, want []string) bool { return strings.Join(got, "|") == strings.Join(want, "|") }

// tx identifies in the same keyup as its first test frame and its last, and
// rx-side counts stay exactly what they were: one msg=sent per test frame.
func TestTXIdentifiesInItsFirstAndLastKeyup(t *testing.T) {
	for _, c := range []struct {
		count int
		want  []string
	}{
		{5, []string{"1 ID", "2", "3", "4", "5 ID"}},
		{2, []string{"1 ID", "2 ID"}},
		// One keyup is both first and last; one identification covers it.
		{1, []string{"1 ID"}},
		{0, nil},
	} {
		a := &fakeAir{step: time.Second}
		got, log := txRun(t, a, c.count, 0)
		if !sameShape(got, c.want) {
			t.Errorf("-count %d keyed %q, want %q", c.count, got, c.want)
		}
		if n := strings.Count(log, "msg=sent"); n != c.count {
			t.Errorf("-count %d logged %d msg=sent lines; the harnesses count them as test frames", c.count, n)
		}
	}
}

// A long run identifies again before the session's interval has passed since
// the last identification, so no stretch of it goes unidentified for longer
// than a licence allows.
func TestTXIdentifiesAgainOnALongRun(t *testing.T) {
	a := &fakeAir{step: 2 * time.Minute}
	got, _ := txRun(t, a, 12, 0)
	want := []string{"1 ID", "2", "3", "4", "5", "6 ID", "7", "8", "9", "10", "11 ID", "12 ID"}
	if !sameShape(got, want) {
		t.Fatalf("keyed %q, want %q", got, want)
	}
	// And the property itself, independent of the arithmetic above: every
	// keyup that starts idEvery or more after the last identified one
	// carries an identification of its own.
	var last time.Duration = -1
	for i, k := range got {
		start := time.Duration(i) * a.step
		carries := strings.Contains(k, "ID")
		if !carries && last >= 0 && start-last >= 9*time.Minute {
			t.Errorf("keyup %d starts %v after the last identification and carries none", i+1, start-last)
		}
		if carries {
			last = start
		}
	}
}

// What the loop counts as identified, and what it owes on the way out.
func TestTXIdentifiesOnTheWayOutWhenItOwesIt(t *testing.T) {
	for _, c := range []struct {
		name     string
		count    int
		cancelAt int
		result   func(n int) (bool, error)
		want     []string
	}{
		{
			name: "interrupted after unidentified keyups", count: 5, cancelAt: 3,
			want: []string{"1 ID", "2", "3", "ID"},
		},
		{
			// The only keyup carried an identification; nothing is owed.
			name: "interrupted during the first keyup", count: 5, cancelAt: 1,
			want: []string{"1 ID"},
		},
		{
			// Nothing went out, so nothing is owed.
			name: "interrupted before anything keyed", count: 5, cancelAt: 1,
			result: func(n int) (bool, error) { return false, context.Canceled },
			want:   []string{"1 ID"},
		},
		{
			// Carrier sense refused the first keyup: the identification it
			// would have carried rides on the next one instead.
			name: "the first keyup never went out", count: 3,
			result: func(n int) (bool, error) {
				if n == 1 {
					return false, errNotKeyed
				}
				return true, nil
			},
			want: []string{"1 ID", "2 ID", "3 ID"},
		},
		{
			// Keyed and cut short: its identification may not have made it.
			name: "the first keyup failed on the air", count: 3,
			result: func(n int) (bool, error) {
				if n == 1 {
					return true, errors.New("audio: playback underrun")
				}
				return true, nil
			},
			want: []string{"1 ID", "2 ID", "3 ID"},
		},
		{
			// The last keyup, the one that was to identify, never went out,
			// and keyup 2 went out unidentified.
			name: "the last keyup never went out", count: 3,
			result: func(n int) (bool, error) {
				if n == 3 {
					return false, errNotKeyed
				}
				return true, nil
			},
			want: []string{"1 ID", "2", "3 ID", "ID"},
		},
	} {
		a := &fakeAir{step: time.Second, result: c.result}
		got, log := txRun(t, a, c.count, c.cancelAt)
		if !sameShape(got, c.want) {
			t.Errorf("%s: keyed %q, want %q", c.name, got, c.want)
			continue
		}
		last := got[len(got)-1]
		if last == "ID" {
			// The closing identification must not inherit the interrupt, or
			// it would be refused before carrier sense had even been asked.
			if err := a.ctxErrs[len(a.ctxErrs)-1]; err != nil {
				t.Errorf("%s: the closing identification was sent on a context already done: %v", c.name, err)
			}
			if !strings.Contains(log, `msg=identified`) {
				t.Errorf("%s: the closing identification was not logged:\n%s", c.name, log)
			}
		}
		if strings.Count(log, "msg=sent") > c.count {
			t.Errorf("%s: an identification was logged as a sent test frame:\n%s", c.name, log)
		}
	}
}

// rx tells an identification from a test frame, so it can report one without
// counting it as the other.
func TestDecodedIDTellsAnIdentificationFromATestFrame(t *testing.T) {
	id, err := encodeID("N0CALL-7")
	if err != nil {
		t.Fatal(err)
	}
	if call, ok := decodedID(id); !ok || call != "N0CALL-7" {
		t.Errorf("decodedID(identification) = %q, %v", call, ok)
	}
	data, err := (&wire.Frame{Type: wire.TypeData, Session: 1, Payload: []byte("hello")}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range [][]byte{[]byte("sterna test frame #1"), data, nil} {
		if call, ok := decodedID(f); ok {
			t.Errorf("decodedID(%q) = %q: not an identification", f, call)
		}
	}
}

// tx will not transmit without a callsign, whatever -ptt says: -ptt none is
// also how a VOX station is configured. And a test frame its identification
// cannot share a keyup with is refused at startup, not as every send failing.
func TestTXRefusesToRunUnidentified(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-audio", "null", "-ptt", "none"}, "-mycall is required"},
		{[]string{"-mycall", "-v", "-audio", "null", "-ptt", "none"}, "took the next flag"},
		// A full frame at -blocks 4 is 378 ms, inside the cap on its own, but
		// not with an identification beside it.
		{[]string{"-mycall", "N0CALL", "-audio", "null", "-ptt", "none", "-blocks", "4",
			"-max-transmit", "400ms", "-text", strings.Repeat("x", 110)}, "shorten -text"},
	} {
		err := cmdTX(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("tx %q: got %v, want a refusal saying %q", c.args, err, c.want)
		}
	}
}

// End to end through the receiver: a keyup shaped as tx's first one, a test
// frame then the identification, replayed as bench-link.sh replays a
// capture. rx must name the station and count exactly one frame, because the
// harnesses count msg=frame lines as test frames delivered.
func TestRXReportsAnIdentificationApartFromFrames(t *testing.T) {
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
	// The waveform rx builds from its defaults, so the two agree.
	rf := defaultRadioFlags(t)
	m, err := rf.buildModem()
	if err != nil {
		t.Fatal(err)
	}
	id, err := encodeID("N0CALL")
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	hiss := func(n int) []int16 {
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(math.Round(rng.NormFloat64() * 30))
		}
		return out
	}
	samples := hiss(2 * audio.SampleRate)
	for i, f := range [][]byte{[]byte("sterna test frame #1"), id} {
		if i > 0 {
			samples = append(samples, hiss(audio.SampleRate/20)...) // the inter-frame gap
		}
		s, err := m.Modulate(f)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, s...)
	}
	samples = append(samples, hiss(2*audio.SampleRate)...)
	wav := filepath.Join(dir, "keyup.wav")
	if err := audio.WriteWAV(wav, samples); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "rx", "-audio", "wav", "-in", wav, "-ptt", "none").CombinedOutput()
	if err != nil {
		t.Fatalf("rx: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, `msg="station identified" call=N0CALL`) {
		t.Errorf("rx did not report the identification:\n%s", text)
	}
	if n := strings.Count(text, "msg=frame "); n != 1 {
		t.Errorf("rx logged %d msg=frame lines for one test frame and one identification:\n%s", n, text)
	}
	if !strings.Contains(text, "frames=1") {
		t.Errorf("rx's final count is not the one test frame:\n%s", text)
	}
}
