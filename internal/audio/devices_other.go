//go:build !windows && !linux && !darwin

package audio

// ListDevices has nothing to enumerate here: the exec backends name devices
// in their tool's own syntax, and those tools already list themselves better
// than we could second-hand (arecord -l, aplay -l). The caller falls back to
// running them.
func ListDevices() (capture, playback []string, ok bool) {
	return nil, nil, false
}
