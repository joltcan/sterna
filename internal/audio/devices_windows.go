//go:build windows

package audio

// ListDevices reports the winmm capture and playback devices in the order
// pickDevice counts them, so what it prints is what -in and -out accept.
func ListDevices() (capture, playback []string, ok bool) {
	return waveInNames(), waveOutNames(), true
}
