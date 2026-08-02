//go:build !linux

package bench

// Health has nothing to check on platforms without cpufreq or the Raspberry Pi
// firmware interface. A desktop that throttles does so far less silently.
func Health() []string { return nil }
