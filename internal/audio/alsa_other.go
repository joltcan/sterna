//go:build !linux

package audio

import "fmt"

// openALSA keeps the backend table identical on every platform, so naming a
// Linux-only backend elsewhere is answered with what to use instead rather
// than with "unknown backend", which reads like a typo.
//
// What to use instead is this binary's own default, not a fixed name: on a
// Mac built with cgo that is coreaudio, the only backend that can capture from
// an AIOC there (see the package comment), and sox only where coreaudio was
// not built in. Recommending sox to every Mac sent operators away from the one
// path that works.
func openALSA(_ Config) (Device, error) {
	alt := DefaultBackend()
	if alt == "sox" {
		alt = "sox here (brew install sox)"
	}
	return nil, fmt.Errorf("audio: the alsa backend is Linux-only; use -audio %s", alt)
}
