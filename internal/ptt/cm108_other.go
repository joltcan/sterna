//go:build !linux

package ptt

import "fmt"

// The hidraw interface this backend writes to is Linux-specific. Other
// platforms need hidapi, which would pull in cgo; until then, say so plainly.
func openCM108(_ string) (Keyer, error) {
	// Both serial line modes are named because they are not interchangeable:
	// plain RTS does not key an AIOC, and a Digirig's DTR is not connected.
	return nil, fmt.Errorf("ptt: cm108 HID PTT is only implemented on Linux; use " +
		"serial:<dev>:dtr-rts for an AIOC, serial:<dev>:rts for a Digirig, or rigctld:host:port here")
}
