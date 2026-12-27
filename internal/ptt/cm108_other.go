//go:build !linux

package ptt

import "fmt"

// The hidraw interface this backend writes to is Linux-specific, and nothing
// has been written for any other system yet; until then, say so plainly.
//
// It is not blocked on a dependency, which an earlier version of this comment
// claimed (hidapi, and cgo with it). macOS has IOHIDManager in IOKit, a system
// framework, and the darwin build already uses cgo for CoreAudio. Windows has
// its own HID calls in hid.dll and setupapi.dll, which syscall can reach the
// way winmm_windows.go reaches winmm.dll. Neither has been built or tried.
// What is not known for macOS is whether opening the device needs the Input
// Monitoring permission; that takes an AIOC plugged into a Mac to find out.
func openCM108(_ string) (Keyer, error) {
	// Both serial line modes are named because they are not interchangeable:
	// plain RTS does not key an AIOC, and a Digirig's DTR is not connected.
	return nil, fmt.Errorf("ptt: cm108 HID PTT is only implemented on Linux; use " +
		"serial:<dev>:dtr-rts for an AIOC, serial:<dev>:rts for a Digirig, or rigctld:host:port here")
}
