package link

import (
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
	for _, s := range streams {
		if err := audio.WriteWAV(filepath.Join(dir, s.name), s.samples); err != nil {
			return err
		}
	}
	return nil
}
