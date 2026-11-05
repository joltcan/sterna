//go:build !linux && !(darwin && !cgo)

package bench

// BuildNotes has nothing to say here. The mismatches it looks for — a 32-bit
// ARM binary on a 64-bit kernel, a Mac build without CoreAudio — are ones this
// platform's builds do not put an operator in.
func BuildNotes() []string { return nil }
