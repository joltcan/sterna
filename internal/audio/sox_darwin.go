//go:build darwin

package audio

// checkSoxDeviceNames compares the names given for a sox device with the
// devices this machine has, and warns about one sox will not find or cannot
// tell apart.
//
// macOS only. Here the listing holds the names sox selects by (see
// devices_darwin.go); on Linux sox takes an ALSA device string, which the
// listing does not hold, and a check against it would warn about every
// correct name.
//
// A warning and never a refusal: the list comes from another tool than the
// one that opens the device, and a station that sox could have opened must
// not be stopped by a listing that was merely incomplete.
//
// It costs one device listing at startup, and only when a device is named.
// In a build without cgo that listing is one run of system_profiler, which
// can take a second or two on a busy machine and is cut off at ten.
func checkSoxDeviceNames(cfg Config) {
	if cfg.Capture == "" && cfg.Playback == "" {
		return
	}
	capture, playback, all, ok := soxDeviceLists()
	if !ok {
		return
	}
	warnSoxDeviceName(cfg.Logger, "capture", "-in", cfg.Capture, capture, all)
	warnSoxDeviceName(cfg.Logger, "playback", "-out", cfg.Playback, playback, all)
}
