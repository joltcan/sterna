package audio

import (
	"fmt"
	"strconv"
	"strings"
)

// waveMapper is winmm's WAVE_MAPPER: let Windows pick the default device.
const waveMapper = 0xFFFFFFFF

// pickDevice resolves an operator-supplied device name to a winmm device ID.
// Empty selects the system default. A bare number selects by index — the
// unambiguous form when two devices share a name, which USB sound fobs make
// common. Anything else matches a case-insensitive substring of the device
// name, because nobody should have to type "Microphone (3- USB Audio Device)"
// exactly. This is kept free of build tags so the logic is tested on every
// platform, not just the one it matters on.
func pickDevice(names []string, want string) (uint32, error) {
	if want == "" {
		return waveMapper, nil
	}
	if n, err := strconv.Atoi(want); err == nil {
		if n < 0 || n >= len(names) {
			return 0, fmt.Errorf("device index %d out of range: %s", n, deviceList(names))
		}
		return uint32(n), nil //nolint:gosec // WAV header field, bounded by the format
	}
	for i, name := range names {
		if strings.Contains(strings.ToLower(name), strings.ToLower(want)) {
			return uint32(i), nil //nolint:gosec // WAV header field, bounded by the format
		}
	}
	return 0, fmt.Errorf("no device matches %q: %s", want, deviceList(names))
}

// deviceList renders the devices for an error message, numbered the way
// pickDevice counts them, so the fix can be copied straight from the error.
func deviceList(names []string) string {
	if len(names) == 0 {
		return "no devices found"
	}
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = fmt.Sprintf("%d=%q", i, n)
	}
	return "have " + strings.Join(parts, ", ")
}
