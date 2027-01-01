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
// A recording already in dir is never replaced: the call fails and leaves
// the directory as it found it. What is there is an earlier run's evidence,
// possibly the only copy of a failure that will not come back on request, and
// the cost of refusing is one more directory.
//
// The refusal is the filesystem's and not a look followed by a write: each of
// the four names is first created exclusively, which fails on a name that
// exists, and only a name this call created is written to afterwards. Two
// processes saving into one directory at the same moment therefore cannot
// both write; the one that loses a name gets the refusal.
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
	// All four names are claimed before any is written, and a refusal gives
	// back the ones this call claimed, so it leaves no half of a second run
	// beside the first.
	var claimed []string
	for _, s := range streams {
		path := filepath.Join(dir, s.name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			for _, mine := range claimed {
				_ = os.Remove(mine)
			}
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("link: %s already exists and is not overwritten: "+
					"it is an earlier run's evidence", path)
			}
			return err
		}
		_ = f.Close()
		claimed = append(claimed, path)
	}
	for _, s := range streams {
		if err := audio.WriteWAV(filepath.Join(dir, s.name), s.samples); err != nil {
			return err
		}
	}
	return nil
}
