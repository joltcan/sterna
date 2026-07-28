//go:build !linux && !darwin && !windows

package ptt

import "fmt"

// The remaining platforms (the BSDs, mostly) would take termios ioctls much
// like serial_unix.go, but none has been tested. Until one is, fail loudly
// rather than silently transmitting without PTT: point the operator at
// rigctld, which works everywhere today.
func openSerial(dev, line string) (Keyer, error) {
	return nil, fmt.Errorf("ptt: serial PTT is not implemented on this platform yet; use rigctld:host:port (hamlib) instead")
}
