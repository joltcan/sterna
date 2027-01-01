package link

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/audio"
)

// A failing session test's recordings are the only record of that failure,
// and a flake's are the only record of a flake. They used to go to one fixed
// directory per test, so the next failing run of the same test replaced them:
// on 2026-10-06 a loaded run reached the main checkout's debug/ through a
// symlink and overwrote recordings from August that had no other copy.
func TestEvidenceGoesToAFreshDirectoryEveryRun(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LINK_EVIDENCE_DIR", base)

	c := newTestCable(t, nil)
	c.Start(testCtx(t))
	time.Sleep(50 * time.Millisecond)

	first, err := newEvidenceDir("TestSomething/case")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SaveEvidence(first); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(filepath.Join(first, "a_capture.wav"))
	if err != nil {
		t.Fatal(err)
	}

	// The same test failing again, in the same process and the same second,
	// which is what -count=N does.
	time.Sleep(50 * time.Millisecond)
	second, err := newEvidenceDir("TestSomething/case")
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatalf("two runs of one test were both given %s: the second would "+
			"overwrite the first's recordings", first)
	}
	if err := c.SaveEvidence(second); err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(base, "TestSomething", "case") + string(filepath.Separator)
	for _, dir := range []string{first, second} {
		if !strings.HasPrefix(dir, want) {
			t.Errorf("evidence directory %s is not under %s: LINK_EVIDENCE_DIR "+
				"was not honoured, or the run is not filed under its test", dir, want)
		}
	}
	after, err := os.ReadFile(filepath.Join(first, "a_capture.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(kept, after) {
		t.Error("the first run's a_capture.wav changed when the second run was saved")
	}
}

// The directory is fresh by construction, and this is the second lock on the
// same door: whatever directory a caller names, a recording already there is
// somebody's evidence and is not replaced.
func TestSaveEvidenceRefusesToOverwrite(t *testing.T) {
	c := newTestCable(t, nil)
	c.Start(testCtx(t))
	time.Sleep(50 * time.Millisecond)

	dir := t.TempDir()
	const old = "an earlier run's recording"
	path := filepath.Join(dir, "b_capture.wav")
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveEvidence(dir); err == nil {
		t.Error("SaveEvidence wrote into a directory that already held a recording, and said nothing")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != old {
		t.Error("SaveEvidence replaced a recording that was already there")
	}
	// All or nothing: a refused save leaves no half-set beside the old file,
	// which would read as a run with three streams.
	for _, name := range []string{"a_tx.wav", "b_tx.wav", "a_capture.wav"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("a refused save still wrote %s", name)
		}
	}
}

// The refusal has to hold against a save that starts at the same moment, not
// only against a file that was already there when this one looked: of several
// saves into one directory exactly one may write, and the rest are refused.
func TestSaveEvidenceLetsOnlyOneOfSeveralWrite(t *testing.T) {
	c := newTestCable(t, nil)
	c.Start(testCtx(t))
	time.Sleep(50 * time.Millisecond)

	dir := t.TempDir()
	const savers = 8
	errs := make(chan error, savers)
	start := make(chan struct{})
	for i := 0; i < savers; i++ {
		go func() {
			<-start
			errs <- c.SaveEvidence(dir)
		}()
	}
	close(start)
	wrote := 0
	for i := 0; i < savers; i++ {
		if err := <-errs; err == nil {
			wrote++
		}
	}
	if wrote != 1 {
		t.Errorf("%d of %d saves into one directory wrote, want exactly 1", wrote, savers)
	}
	for _, name := range []string{"a_tx.wav", "b_tx.wav", "a_capture.wav", "b_capture.wav"} {
		if _, err := audio.ReadWAV(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s is not a whole recording after the contended save: %v", name, err)
		}
	}
}
