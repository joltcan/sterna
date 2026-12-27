package link

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/joltcan/sterna/internal/audio"
)

// SaveEvidence writes the four audio streams of the run so far into dir:
// a_tx.wav and b_tx.wav are the play timelines before the channel,
// a_capture.wav and b_capture.wav are what each end's card heard, assembled
// in that end's clock domain.
//
// The four files are exactly what xfer-link.sh's offline re-decode consumes
// to split a loss in two: a frame that decodes from the capture WAV but was
// not delivered live points at the capture path or its consumer, one that
// does not decode points at the waveform or the levels. Buffers are held in
// memory, about 22 MB per minute across the four streams — the recorder
// precedent, fine for the test runs this exists for.
//
// A recording already in dir is never replaced: the call fails and writes
// nothing. What is there is an earlier run's evidence, possibly the only copy
// of a failure that will not come back on request, and the cost of refusing
// is one more directory.
func (c *Cable) SaveEvidence(dir string) error {
	c.mu.Lock()
	streams := []struct {
		name    string
		samples []int16
	}{
		{"a_tx.wav", c.evTx[EndA]},
		{"b_tx.wav", c.evTx[EndB]},
		{"a_capture.wav", c.evCap[EndA]},
		{"b_capture.wav", c.evCap[EndB]},
	}
	c.mu.Unlock()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Checked for all four before any is written, so a refusal leaves the
	// directory as it was found and not with half of a second run in it.
	for _, s := range streams {
		path := filepath.Join(dir, s.name)
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("link: %s already exists and is not overwritten: "+
				"it is an earlier run's evidence", path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, s := range streams {
		if err := audio.WriteWAV(filepath.Join(dir, s.name), s.samples); err != nil {
			return err
		}
	}
	return nil
}
