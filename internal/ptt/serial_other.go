//go:build !linux && !darwin

package ptt

import "fmt"

// Windows keys RTS/DTR through EscapeCommFunction rather than termios ioctls.
// Until that is implemented, fail loudly rather than silently transmitting
// without PTT: point the operator at rigctld, which works everywhere today.
func openSerial(dev, line string) (Keyer, error) {
	return nil, fmt.Errorf("ptt: serial PTT is not implemented on this platform yet; use rigctld:host:port (hamlib) instead")
}
