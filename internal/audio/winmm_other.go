//go:build !windows

package audio

import "fmt"

// The winmm backend talks to winmm.dll, which only Windows has. Everywhere
// else the answer is this binary's own default, as openALSA gives it and for
// the same reason: native alsa on Linux, coreaudio on a Mac built with cgo,
// and sox only where coreaudio was not built in.
func openWinMM(_ Config) (Device, error) {
	alt := DefaultBackend()
	if alt == "sox" {
		alt = "sox here (brew install sox)"
	}
	return nil, fmt.Errorf("audio: the winmm backend is Windows-only; use -audio %s", alt)
}
