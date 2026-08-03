//go:build !linux

package audio

import "fmt"

// openALSA keeps the backend table identical on every platform, so naming a
// Linux-only backend elsewhere is answered with what to use instead rather
// than with "unknown backend", which reads like a typo.
func openALSA(_ Config) (Device, error) {
	return nil, fmt.Errorf("audio: the alsa backend is Linux-only; use -audio sox here (macOS: brew install sox) or -audio winmm on Windows")
}
