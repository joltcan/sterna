//go:build !darwin

package audio

// checkSoxDeviceNames does nothing off macOS: there sox takes a device string
// in another system's syntax (an ALSA device on Linux), which no listing this
// package makes holds, so there is nothing true to compare a name with. See
// sox_darwin.go.
func checkSoxDeviceNames(Config) {}
