//go:build !windows

package audio

import "fmt"

// The winmm backend talks to winmm.dll, which only Windows has. Everywhere
// else the answer is one of the exec backends, so say which.
func openWinMM(cfg Config) (Device, error) {
	return nil, fmt.Errorf("audio: the winmm backend is Windows-only; use alsa (Linux) or sox here")
}
