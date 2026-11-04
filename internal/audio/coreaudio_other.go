//go:build !darwin || !cgo

package audio

import "fmt"

// coreAudioAvailable tells DefaultBackend whether the native macOS path
// compiled in. On a Mac this is false only for a CGO_ENABLED=0 build: a
// cross-build from another OS, or a source build with cgo switched off. The
// macOS release binaries are built natively on a Mac with cgo (see
// release.yml) and never take this path.
const coreAudioAvailable = false

func openCoreAudio(_ Config) (Device, error) {
	return nil, fmt.Errorf("audio: the coreaudio backend is macOS-only and needs cgo; " +
		"this binary was built without it — use -audio sox here (macOS: brew install sox), " +
		"or build on a Mac with CGO_ENABLED=1")
}

// DeviceVolumes has no per-device volume to report without CoreAudio.
func DeviceVolumes(_ string) (in, out float64, ok bool) { return 0, 0, false }
