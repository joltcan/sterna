//go:build darwin && !cgo

package bench

// BuildNotes says that this Mac build has no CoreAudio. The native backend
// needs cgo, so a binary cross-built for darwin, or built on a Mac with
// CGO_ENABLED=0, falls back to sox. It starts and runs, and the only sign is
// a backend name: sox has to be installed, and it cannot capture from an AIOC
// at all, because the AIOC's input and output share one CoreAudio name and sox
// always opens the output (see internal/audio).
func BuildNotes() []string {
	return []string{
		"built without CoreAudio (no cgo): audio goes through sox, which must be " +
			"installed (brew install sox) and cannot capture from an AIOC. Use a " +
			"release's darwin build, or build on a Mac with CGO_ENABLED=1",
	}
}
