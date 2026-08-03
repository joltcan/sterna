//go:build linux

package bench

import (
	"runtime"
	"syscall"
)

// BuildNotes reports ways the running binary is a poor fit for the machine
// under it.
//
// These are deliberately not Health problems. A Health problem means the
// measurement is wrong and must not be cached; this means the measurement is
// perfectly accurate and the binary is the thing worth changing. Conflating
// them would either refuse to cache a legitimate figure or hide the advice.
//
// The case it exists for cost real time: a Raspberry Pi reimaged with 64-bit
// Raspberry Pi OS runs a 32-bit armv7 build without a murmur, and the only
// symptom is that the modem is about a third slower than the hardware can
// manage. Nothing errors, nothing warns, and the download that causes it is
// one character away from the right one.
func BuildNotes() []string {
	if runtime.GOARCH != "arm" {
		return nil
	}
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return nil
	}
	if machine(u.Machine[:]) != "aarch64" {
		return nil
	}
	return []string{
		"this is the 32-bit arm build running on a 64-bit kernel — it works, but the " +
			"arm64 build measured substantially faster on the same hardware. " +
			"Rebuild with GOARCH=arm64, or download sterna-linux-arm64 rather than -armv7",
	}
}

// machine turns the kernel's fixed-width, NUL-padded char array into a string.
// The element type is int8 on most Linux ports and uint8 on others, so the
// conversion is written to accept whichever this build got.
func machine[T int8 | uint8](raw []T) string {
	b := make([]byte, 0, len(raw))
	for _, c := range raw {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}
