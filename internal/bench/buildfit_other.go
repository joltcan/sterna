//go:build !linux

package bench

// BuildNotes has nothing to say off Linux. The mismatch it looks for — a
// 32-bit ARM binary on a 64-bit kernel — is a situation the other target
// platforms do not put an operator in.
func BuildNotes() []string { return nil }
