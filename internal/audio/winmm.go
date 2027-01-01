package audio

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// waveInBuffers is how many capture buffers circulate. Each holds
// ChunkSamples (100 ms by default), so this is 800 ms of slack before
// audio is lost to a stalled reader — far more than the frame channel
// needs, and still under a tenth of a megabyte. Running out of it is
// logged: see ringRanDry.
const waveInBuffers = 8

// winmmCaptureBacklog is the most captured audio the winmm path can hold: the
// ring of buffers, all of which can be full and waiting, and the tail every
// backend shares. A ring that is full records nothing more until a buffer
// goes back, so audio older than this cannot arrive.
//
// What Windows holds below the wave API is not counted; nothing here can
// read it. Kept free of build tags so the arithmetic is tested on every
// platform.
func winmmCaptureBacklog(chunkSamples int) time.Duration {
	return samplesAsDuration((waveInBuffers + queuedChunks) * chunkSamples)
}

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

// ringRanDry reports whether the driver has handed back every buffer in the
// capture ring. winmm records only into buffers it has been given, so a ring
// with none left in the driver's hands is one where arriving audio had
// nowhere to go: the reader fell behind by the whole ring and samples were
// dropped. winmm never says so itself, which is why the capture loop asks.
//
// done reports whether buffer i is back from the driver. Kept free of build
// tags, like pickDevice, so it is tested on every platform.
func ringRanDry(n int, done func(i int) bool) bool {
	if n == 0 {
		return false
	}
	for i := 0; i < n; i++ {
		if !done(i) {
			return false
		}
	}
	return true
}
