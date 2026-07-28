//go:build !linux

package ptt

import "fmt"

// The hidraw interface this backend writes to is Linux-specific. Other
// platforms need hidapi, which would pull in cgo; until then, say so plainly.
func openCM108(rest string) (Keyer, error) {
	return nil, fmt.Errorf("ptt: cm108 HID PTT is only implemented on Linux; use serial:<dev>:rts or rigctld:host:port here")
}
